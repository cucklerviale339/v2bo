package user

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"forest/go-api/internal/platform/addrutil"
	"forest/go-api/internal/subscribelink"
)

// RouteDecision is the private explanation of one candidate. It contains no
// credentials, URLs or server configuration. Only the rendered server itself
// goes to a subscriber. Unknown is only possible in an estimate without a UA.
type RouteDecision struct {
	User, Address, Group, RelationVersion, Generation, BindingVersion, Rule int64
	Epoch, InsiderVersion, NodeVersion                                      int64
	Node, Name, Host, Source, Reason                                        string
	Port                                                                    int64
	Unknown, Replacement                                                    bool
}

type routeVersions struct {
	epoch, insider, node int64
}

type routeNode struct {
	key, name, host, kind      string
	id, port, address, binding int64
	independent, brokenBinding bool
	permissions                []int64
}

type routeAccount struct {
	serverFetchUser
	ua                  string
	uaKnown, restricted bool
}

type routeMember struct {
	group, version, generation int64
	host                       string
	defaults                   string
}

type routeMemberKey struct {
	account, address int64
}

type routeDataset struct {
	now      int64
	versions routeVersions
	nodes    []routeNode
	accounts []routeAccount
	insiders *insiderSelector
	members  map[routeMemberKey]routeMember
	// Audit-only view. Never delete entries from a shared migration snapshot.
	ignoreFeedback bool
	// Snapshot-local caches only. No data can survive a request, publication
	// or permission change.
	hosts      map[string]string
	extras     map[routeExtraKey][]routeNode
	conditions map[string]routeCondition
	// These are only populated for the pre-migration comparison.
	oldAddresses   *nodeAddressSelector
	oldAssignments map[int64][]InvestigationAssignment
}

type routeExtraKey struct {
	source string
	rule   int64
}

type routeCondition struct {
	user, group, plan, created                 int64
	ua, host                                   string
	known, present, unknown, visibilityUnknown bool
}

// Many nodes reuse the same host expression. Compute the result once per
// subscriber and expression, including visibility when an address is masked.
func (d *routeDataset) resolveCondition(expr string, a routeAccount) routeCondition {
	if c, ok := d.conditions[expr]; ok && c.user == a.ID && c.group == a.GroupID && c.plan == a.PlanID && c.created == a.CreatedAt && c.known == a.uaKnown && c.ua == a.ua {
		return c
	}
	c := routeCondition{user: a.ID, group: a.GroupID, plan: a.PlanID, created: a.CreatedAt, ua: a.ua, known: a.uaKnown}
	c.host, c.present = parseServerHostByCondition(expr, a.serverFetchUser, a.ua, d.now)
	if !a.uaKnown {
		c.unknown = unknownRouteClient(expr, a, d.now, false)
		c.visibilityUnknown = c.unknown && unknownRouteClient(expr, a, d.now, true)
	}
	if d.conditions == nil {
		d.conditions = map[string]routeCondition{}
	}
	d.conditions[expr] = c
	return c
}

func (d *routeDataset) validHost(host string) string {
	if cached, ok := d.hosts[host]; ok {
		return cached
	}
	value := NormalizeDispatchHost(host)
	if !addrutil.IsIPOrHostname(value) {
		return ""
	}
	if d.hosts == nil {
		d.hosts = map[string]string{}
	}
	d.hosts[host] = value
	return value
}

func routePort(value any) int64 {
	port, _ := routePortSpec(value)
	return port
}

// Validate every branch when saving new configuration. The renderer is more
// tolerant so it can still serve an older partially usable list.
func ValidRoutePorts(raw string) bool {
	for _, part := range strings.Split(raw, ",") {
		if routePort(strings.TrimSpace(part)) == 0 {
			return false
		}
	}
	return true
}

// Ordinary adapters require a single concrete port. Hysteria can also use
// the validated list of individual ports and ranges for port hopping.
func routePortSpec(value any) (int64, string) {
	if port, ok := serverPortInt(value); ok {
		if port >= 1 && port <= 65535 {
			return port, ""
		}
		return 0, ""
	}
	var first int64
	var parts []string
	for _, part := range strings.Split(fmt.Sprint(value), ",") {
		part = strings.TrimSpace(part)
		start, end, ranged := strings.Cut(part, "-")
		if !ranged {
			start, end, ranged = strings.Cut(part, ":")
		}
		port, err := strconv.ParseUint(strings.TrimSpace(start), 10, 16)
		if err != nil || port == 0 {
			continue
		}
		clean := strconv.FormatUint(port, 10)
		if ranged {
			last, err := strconv.ParseUint(strings.TrimSpace(end), 10, 16)
			if err != nil || last == 0 {
				continue
			}
			clean += "-" + strconv.FormatUint(last, 10)
		}
		if first == 0 {
			first = int64(port)
		}
		parts = append(parts, clean)
	}
	if len(parts) == 0 || len(parts) == 1 && !strings.Contains(parts[0], "-") {
		return first, ""
	}
	return first, strings.Join(parts, ",")
}

// NormalizeRoutePort updates a private rendering copy and returns its actual
// first port. Zero means that the node has no usable endpoint and is omitted.
func NormalizeRoutePort(server map[string]any) int64 {
	kind := strings.ToLower(strings.TrimSpace(fmt.Sprint(server["type"])))
	inferred := false
	if kind == "v2node" {
		kind = strings.ToLower(strings.TrimSpace(fmt.Sprint(server["protocol"])))
		inferred = kind == "" || kind == "<nil>" || kind == "null"
	}
	primary, ports := routePortSpec(server["port"])
	switch kind {
	case "hysteria", "hysteria2", "hy", "hy1", "hy2":
		if raw := server["mport"]; raw != nil {
			if p, list := routePortSpec(raw); p != 0 {
				primary, ports = p, list
			}
		}
		if ports != "" {
			server["port"], server["mport"] = ports, ports
			return primary
		}
		delete(server, "mport")
	}
	if primary != 0 {
		server["port"] = primary
		// A legacy v2node may only be recognized as Hysteria by the HTTP
		// adapter, after it inspects the protocol-specific settings.
		if inferred && ports != "" {
			server["mport"] = ports
		}
	}
	return primary
}

func (d *routeDataset) baseDecision(a routeAccount, n routeNode) RouteDecision {
	return RouteDecision{User: a.ID, Address: n.address, BindingVersion: n.binding,
		Node: n.key, Name: n.name, Port: n.port, Epoch: d.versions.epoch, InsiderVersion: d.versions.insider, NodeVersion: d.versions.node}
}

// With no sample, distinguish an unknown client from a real request with
// an empty UA. Conditions always match in their original order. An earlier
// unconditional match for this subscriber makes later UA branches irrelevant.
func unknownRouteClient(expression string, a routeAccount, at int64, overridden bool) bool {
	if a.uaKnown || !strings.Contains(expression, "(U") {
		return false
	}
	var candidate, fallback string
	different := false
	for _, raw := range strings.Split(expression, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		var host string
		if m := serverFetchUAWithRangePattern.FindStringSubmatch(raw); len(m) == 5 {
			lo, _ := strconv.ParseInt(m[3], 10, 64)
			hi, _ := strconv.ParseInt(m[4], 10, 64)
			if a.ID < lo || a.ID > hi {
				continue
			}
			host = m[1]
		} else if m := serverFetchUAPattern.FindStringSubmatch(raw); len(m) == 3 {
			host = m[1]
		}
		if host != "" {
			host = NormalizeDispatchHost(host)
			if candidate != "" && candidate != host {
				different = true
			}
			candidate = host
			continue
		}
		if !strings.Contains(raw, "(") {
			fallback = raw
			continue
		}
		if selected, ok := parseServerHostByCondition(raw, a.serverFetchUser, "", at); ok {
			fallback = selected
			break
		}
	}
	// A usable fallback makes UA selection irrelevant when a group or
	// global address overrides the selected host, but not visibility.
	if candidate == "" || fallback != "" && (overridden || !different && NormalizeDispatchHost(fallback) == candidate) {
		return false
	}
	return variableRouteClient(expression, a, at, overridden)
}

// A positive keyword and its negation can exhaust all possible clients,
// including a missing UA, without a fallback. Probe the finite combinations
// of substring predicates only, never a live subscriber or network endpoint.
// For large expressions keep a conservative unknown instead of exponential work.
func variableRouteClient(expr string, a routeAccount, at int64, masked bool) bool {
	var keywords []string
	for _, raw := range strings.Split(expr, ",") {
		raw = strings.TrimSpace(raw)
		var rules string
		if m := serverFetchUAWithRangePattern.FindStringSubmatch(raw); len(m) == 5 {
			lo, _ := strconv.ParseInt(m[3], 10, 64)
			hi, _ := strconv.ParseInt(m[4], 10, 64)
			if a.ID < lo || a.ID > hi {
				continue
			}
			rules = m[2]
		} else if m := serverFetchUAPattern.FindStringSubmatch(raw); len(m) == 3 {
			rules = m[2]
		} else {
			continue
		}
		for _, keyword := range strings.Split(rules, "|") {
			keyword = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(keyword), "U"), "u")
			if negative, ok := serverFetchNegatedUAKeyword(keyword); ok {
				keyword = negative
			} else if serverFetchMissingUAKeyword(keyword) {
				continue
			}
			keyword = strings.ToLower(keyword)
			if keyword == "" || slices.Contains(keywords, keyword) {
				continue
			}
			if len(keywords) == 5 || strings.ContainsRune(keyword, 0) {
				return true
			}
			keywords = append(keywords, keyword)
		}
	}
	base, visible := parseServerHostByCondition(expr, a.serverFetchUser, "", at)
	base = NormalizeDispatchHost(base)
	for mask := 0; mask < 1<<len(keywords); mask++ {
		var ua strings.Builder
		ua.WriteByte(0)
		for i, word := range keywords {
			if mask&(1<<i) != 0 {
				ua.WriteString(word)
				ua.WriteByte(0)
			}
		}
		host, shown := parseServerHostByCondition(expr, a.serverFetchUser, ua.String(), at)
		if shown != visible || !masked && shown && NormalizeDispatchHost(host) != base {
			return true
		}
	}
	return false
}

// Match only normalized hosts selected by the node's current expression.
// The migration records complete hosts separated by commas, never a pattern.
func RouteAssignmentApplies(defaults, host string) bool {
	return defaults == "" || host != "" && !strings.Contains(host, ",") && strings.Contains(","+defaults+",", ","+NormalizeDispatchHost(host)+",")
}

func (d *routeDataset) decide(a routeAccount, out []RouteDecision) ([]RouteDecision, error) {
	if d.oldAddresses != nil {
		return d.decideLegacy(a, out)
	}
	rule, matched := d.insiders.Resolve(a.ID)
	replace := matched && len(rule.ExtraNodes) > 0 && rule.ExtraNodesPosition == subscribelink.PositionReplace
	specified := matched && rule.Host != ""
	feedback, hasFeedback := d.members[routeMemberKey{a.ID, feedbackScope}]
	applyFeedback := hasFeedback && !d.ignoreFeedback && !replace && !specified
	if matched && !specified && len(rule.ExtraNodes) == 0 {
		return nil, fmt.Errorf("全局规则 #%d 没有可用的内容", rule.ID)
	}
	visible, possible := false, false
	// All branch decisions for a request share a single global action.
	// Neither an unbound node nor an independent node can skip that action.
	for _, n := range d.nodes {
		if n.independent {
			if a.restricted || matched && rule.ExcludeIndependent {
				continue
			}
		} else if !serverGroupAllowed(n.permissions, a.GroupID) {
			continue
		}
		covered := applyFeedback && !n.independent
		var member routeMember
		if !replace && !specified && !covered && !n.independent && n.address > 0 {
			member = d.members[routeMemberKey{a.ID, n.address}]
		}
		overridden := replace || specified || covered || (member.group > 0 && member.defaults == "")
		base := n.host
		present := base != ""
		unknown := false
		visibilityUnknown := false
		if strings.ContainsAny(n.host, "(,") {
			c := d.resolveCondition(n.host, a)
			base, present, unknown, visibilityUnknown = c.host, c.present, c.unknown, c.visibilityUnknown
			if overridden {
				unknown = visibilityUnknown
			}
		}
		if !present && !unknown {
			continue
		}
		possible = true
		// Even a variable default host guarantees the right to an extra
		// node when all possible clients would have a visible base node.
		if present && !visibilityUnknown {
			visible = true
		}
		if replace {
			continue
		}
		r := d.baseDecision(a, n)
		r.Unknown = unknown
		switch {
		case specified:
			r.Host, r.Source, r.Rule, r.Reason = rule.Host, "insider", rule.ID, "内鬼管理指定全局地址"
		case covered:
			if feedback.group <= 0 || feedback.version <= 0 || feedback.generation <= 0 || feedback.host == "" {
				return nil, fmt.Errorf("反馈组 #%d 的成员分配目标无效", feedback.group)
			}
			r.Host, r.Source, r.Group = feedback.host, "feedback", feedback.group
			r.RelationVersion, r.Generation, r.Reason = feedback.version, feedback.generation, "反馈组覆盖普通节点"
		case n.brokenBinding:
			return nil, fmt.Errorf("节点 %s 的地址组绑定无效", n.key)
		case member.group > 0:
			if member.version <= 0 || member.generation <= 0 || member.host == "" {
				return nil, fmt.Errorf("地址组 #%d 的成员分配目标无效", n.address)
			}
			r.Host, r.Source, r.Group, r.RelationVersion, r.Generation, r.Reason = member.host, "group", member.group, member.version, member.generation, "成员分组"
			if member.defaults != "" {
				r.Reason = "节点条件匹配，按范围内分组下发"
				if !RouteAssignmentApplies(member.defaults, base) {
					r.Host, r.Source, r.Group, r.Generation, r.Reason = base, "default", 0, 0, "当前客户端或节点条件未命中分组，沿用节点默认"
				}
			}
		default:
			r.Host, r.Source, r.Reason = base, "default", "节点默认"
			if n.independent {
				r.Reason = "独立节点默认"
			} else if n.address == 0 {
				r.Reason = "未绑定节点默认"
			} else if member.version > 0 {
				r.Reason = "已解除分配，使用节点默认"
				r.RelationVersion = member.version
			}
		}
		if unknown {
			r.Reason = "缺少订阅客户端记录，暂时无法确定"
			r.Host = ""
		} else {
			r.Host = d.validHost(r.Host)
			if r.Host == "" {
				return nil, fmt.Errorf("节点 %s 的下发地址无效", n.key)
			}
		}
		out = append(out, r)
	}
	if matched && possible && len(rule.ExtraNodes) > 0 {
		return d.addExtras(a, rule, replace, !visible, out)
	}
	return out, nil
}

func (d *routeDataset) addExtras(a routeAccount, rule nodeAddressRule, replace, unknown bool, out []RouteDecision) ([]RouteDecision, error) {
	source := "address"
	if rule.ExtraNodeSource == "insider" {
		source = "insider"
	}
	key := routeExtraKey{source, rule.ID}
	nodes, ok := d.extras[key]
	if !ok {
		nodes = make([]routeNode, 0, len(rule.ExtraNodes))
		for i, raw := range rule.ExtraNodes {
			x, err := subscribelink.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("规则 #%d 的第 %d 个额外节点无效", rule.ID, i+1)
			}
			n := routeNode{key: fmt.Sprintf("extra/%s/%d/%d", source, rule.ID, i+1), name: strings.TrimSpace(fmt.Sprint(x["name"])), port: routePort(x["port"]), host: d.validHost(fmt.Sprint(x["host"]))}
			if n.host == "" || n.port <= 0 || n.port > 65535 {
				return nil, fmt.Errorf("规则 #%d 的第 %d 个额外节点地址或端口无效", rule.ID, i+1)
			}
			nodes = append(nodes, n)
		}
		if d.extras == nil {
			d.extras = map[routeExtraKey][]routeNode{}
		}
		d.extras[key] = nodes
	}
	for _, n := range nodes {
		r := d.baseDecision(a, n)
		r.Source, r.Rule, r.Replacement, r.Unknown = "extra", rule.ID, replace, unknown
		r.Host = n.host
		r.Reason = "仅追加节点"
		if replace {
			r.Reason = "替换整份订阅"
		}
		if unknown {
			r.Reason = "无法确定是否存在可见原始节点"
			r.Host = ""
		}
		out = append(out, r)
	}
	return out, nil
}

// Use the actual old selector order, including independent exclusions, global
// groups, fixed hosts and conditional origins. This function is never used by
// an activated subscription to make a routing decision.
func (d *routeDataset) decideLegacy(a routeAccount, out []RouteDecision) ([]RouteDecision, error) {
	rule, inside := d.insiders.Resolve(a.ID)
	var seen map[string]bool
	for _, n := range d.nodes {
		if n.independent {
			if inside || a.restricted {
				continue
			}
		} else if !serverGroupAllowed(n.permissions, a.GroupID) {
			continue
		}
		item := map[string]any{"type": n.kind, "id": n.id, "independent_entry": n.independent, "host": n.host}
		extra, keep, winner := resolveSubscriptionNodeMatch(item, d.oldAddresses, d.insiders, d.oldAssignments[a.ID], a.serverFetchUser, a.ua, d.now)
		// Missing UA data is not an actual empty-UA request. Only the old
		// branches that reached the conditional selector can be uncertain.
		if !inside && !a.uaKnown && strings.Contains(n.host, "(U") {
			_, matched := d.oldAddresses.ResolveRule(n.kind, n.id, a.serverFetchUser)
			bypassed := matched
			if !n.independent && !bypassed {
				for _, assignment := range d.oldAssignments[a.ID] {
					if assignment.isBound(n.address) && (d.oldAddresses.fixedHosts[n.address] != "" || assignment.hostForAddressGroup(n.address) != "") {
						bypassed = true
						break
					}
				}
			}
			// A global legacy assignment did not depend on which default
			// host won. It did still require a visible node.
			overridden := !n.independent && (d.oldAddresses.fixedHostForNode(n.kind, n.id) != "" || (winner != nil && winner.OriginHost == "*"))
			if (n.independent || !bypassed) && unknownRouteClient(n.host, a, d.now, overridden) {
				r := d.baseDecision(a, n)
				r.Unknown, r.Reason, r.Source = true, "缺少订阅客户端记录，旧下发暂时无法确定", "unknown"
				out = append(out, r)
				continue
			}
		}
		if extra != nil {
			if seen == nil {
				seen = make(map[string]bool)
			}
			key := fmt.Sprintf("%s/%d", extra.ExtraNodeSource, extra.ID)
			if !seen[key] {
				seen[key] = true
				var err error
				out, err = d.addExtras(a, *extra, extra.ExtraNodesPosition == subscribelink.PositionReplace, false, out)
				if err != nil {
					return nil, err
				}
			}
		}
		if !keep {
			continue
		}
		r := d.baseDecision(a, n)
		r.Host = NormalizeDispatchHost(fmt.Sprint(item["host"]))
		r.Source, r.Reason = "default", "节点默认"
		if winner != nil {
			r.Source, r.Group, r.RelationVersion, r.Generation, r.Reason = "group", winner.GroupID, winner.RelationVersion, winner.Generation, "旧业务分组"
			if winner.OriginHost == "*" {
				r.Reason = "旧全站分组"
			}
		} else if !inside && !n.independent && d.oldAddresses.fixedHostForNode(n.kind, n.id) != "" {
			r.Source, r.Reason = "fixed", "旧统一入口"
		} else if inside && rule.Host != "" {
			r.Source, r.Rule, r.Reason = "insider", rule.ID, "内鬼管理"
		} else if _, direct := item["host"].(AddressGroupHost); direct {
			legacy, _ := d.oldAddresses.ResolveRule(n.kind, n.id, a.serverFetchUser)
			r.Source, r.Rule, r.Reason = "rule", legacy.ID, "旧规则直发"
		}
		out = append(out, r)
	}
	return out, nil
}

func (d *routeDataset) decisions(ctx context.Context) ([]RouteDecision, error) {
	// Avoid repeated reallocations for full-site comparisons. Cap the initial
	// allocation where the permission intersection is likely to be sparse.
	count := len(d.accounts) * len(d.nodes)
	if count > 100000 {
		count = 0
		byPermission := map[int64]int{}
		independent := 0
		for _, n := range d.nodes {
			if n.independent {
				independent++
				continue
			}
			for _, group := range n.permissions {
				byPermission[group]++
			}
		}
		for _, a := range d.accounts {
			n := byPermission[a.GroupID]
			if !a.restricted {
				n += independent
			}
			if rule, ok := d.insiders.Resolve(a.ID); ok && n > 0 && len(rule.ExtraNodes) > 0 {
				if rule.ExtraNodesPosition == subscribelink.PositionReplace {
					n = 0
				}
				n += len(rule.ExtraNodes)
			}
			count += n
		}
	}
	out := make([]RouteDecision, 0, min(count, 1_000_000))
	for _, a := range d.accounts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var err error
		out, err = d.decide(a, out)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
