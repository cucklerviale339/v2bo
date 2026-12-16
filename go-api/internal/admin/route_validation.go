package admin

import (
	"context"
	"fmt"
	u "forest/go-api/internal/user"
	"strconv"
	"strings"
)

func routeServingPorts(raw string) []int64 {
	set := map[int64]bool{}
	for _, piece := range strings.Split(raw, ",") {
		if left, right, ok := strings.Cut(strings.ReplaceAll(piece, ":", "-"), "-"); ok {
			a, firstErr := strconv.ParseUint(strings.TrimSpace(left), 10, 16)
			b, lastErr := strconv.ParseUint(strings.TrimSpace(right), 10, 16)
			if firstErr != nil || lastErr != nil || a == 0 || b == 0 {
				set[0] = true
				continue
			}
			lo, hi := int64(min(a, b)), int64(max(a, b))
			// Monitors support one primary and at most 64 additional ports.
			// Do not infer full health from the edges of a wider range.
			if hi-lo > 64 {
				set[0], set[lo], set[hi] = true, true, true
			} else {
				for port := lo; port <= hi; port++ {
					set[port] = true
				}
			}
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(piece), 10, 64)
		if err != nil || n <= 0 || n > 65535 {
			n = 0
		}
		set[n] = true
	}
	return sortedRouteKeys(set)
}
func (e *routeEdit) block(s string) {
	for _, m := range e.result.Blocked {
		if m == s {
			return
		}
	}
	e.result.Blocked = append(e.result.Blocked, s)
}

// An address, irrespective of case, spelling or repeated conditions, is
// reserved once by each configured node. Visibility and permissions affect
// which checks run, but do not turn a configured address into a free address.
func routeDefaultBranches(raw string) map[string]bool {
	branches := map[string]bool{}
	for _, branch := range strings.Split(raw, ",") {
		host, _, _ := strings.Cut(branch, "(")
		if host = routeHealthHost(host); host != "" {
			branches[host] = true
		}
	}
	return branches
}

func (e *routeEdit) validateDefaultReservations(ctx context.Context, next *routeSnapshot) error {
	added, removed := map[string]int{}, map[string]bool{}
	for key := range e.affectedNodes {
		var old, current string
		if n := e.pre.nodes[key]; n != nil {
			old = n.Host
		}
		if n := next.nodes[key]; n != nil {
			current = n.Host
		}
		if old == current {
			continue
		}
		before, after := routeDefaultBranches(old), routeDefaultBranches(current)
		for host := range after {
			if !before[host] {
				added[host]++
			}
		}
		for host := range before {
			if !after[host] {
				removed[host] = true
			}
		}
	}
	if len(added) == 0 && len(removed) == 0 {
		return nil
	}
	refs, err := routeResourceInventory(ctx, e.tx, e.pre.state.At, e.pre.nodes)
	if err != nil {
		return err
	}
	e.resources = refs
	for _, host := range sortedRouteKeys(added) {
		e.checkReservation(host, 0, added[host] > 1)
	}
	if len(e.result.Blocked) > 0 || len(removed) == 0 {
		return nil
	}
	// Never cool a branch still used by a different node, group or rule.
	for _, n := range next.nodes {
		for host := range routeDefaultBranches(n.Host) {
			delete(removed, host)
		}
	}
	for host := range removed {
		for _, r := range refs[host] {
			if r.Node == "" && !r.Cooling {
				delete(removed, host)
				break
			}
		}
	}
	if len(removed) == 0 {
		return nil
	}
	_, err = e.tx.ExecContext(ctx, `INSERT INTO v2_entry_cooldown(host,released_at,until_at)
 SELECT h,$2::bigint,$2::bigint+1800 FROM unnest($1::text[]) AS x(h)
 ON CONFLICT(host) DO UPDATE SET released_at=EXCLUDED.released_at,
 until_at=greatest(v2_entry_cooldown.until_at,EXCLUDED.until_at)`, sortedRouteKeys(removed), e.pre.state.At)
	return err
}

// Resolve health against the *result* of a change. This covers a release,
// restore, merge, global-rule deactivation and unbinding, even when the target
// is conditional or comes from an existing group rather than a host input.
// Existing unrelated endpoints never block an administrative edit.
func (e *routeEdit) validateDestinations(ctx context.Context, next *routeSnapshot) error {
	if err := e.validateDefaultReservations(ctx, next); err != nil {
		return err
	}
	wanted := map[string]map[int64]bool{}
	unknown := false
	need := func(host string, ports []int64) {
		host = routeHealthHost(host)
		if host == "" {
			unknown = true
			return
		}
		if wanted[host] == nil {
			wanted[host] = map[int64]bool{}
		}
		for _, port := range ports {
			wanted[host][port] = true
		}
	}
	// A user whose subscription is expired, hidden or globally overridden can
	// still be assigned to an existing group. Validate that destination once.
	// Moving members creates no new host reference and needs no sharing consent.
	movedTo := map[int64]bool{}
	for uid, id := range e.moves {
		g := next.groups[id]
		if id == 0 || g == nil || movedTo[id] || e.pre.groups[id] == nil {
			continue
		}
		visible := false
		for _, line := range next.results[uid] {
			if (line.Source == "group" || line.Source == "feedback") && line.Group == id && !line.Unknown {
				visible = true
				break
			}
		}
		// For live assignments the projection below checks only permitted nodes.
		if visible {
			continue
		}
		old := e.pre.groups[e.pre.links[routeKey{g.Address, uid}].group]
		if old != nil && routeHealthHost(old.Host) == routeHealthHost(g.Host) {
			continue
		}
		movedTo[id] = true
		if ports := next.ports(g.Address); len(ports) > 0 {
			need(g.Host, ports)
		}
	}
	portCache := map[string][]int64{}
	portsFor := func(n *RouteNode) []int64 {
		if v, ok := portCache[n.Port]; ok {
			return v
		}
		ports := routeServingPorts(n.Port)
		portCache[n.Port] = ports
		return ports
	}
	checkedViews := map[routeViewPair]bool{}
	for uid := range e.selected {
		pair := routeViewKey(e.pre.results[uid], next.results[uid], true)
		if checkedViews[pair] {
			continue
		}
		before := routeProjection(e.pre.results[uid])
		var candidates map[string][]string
		for _, line := range next.results[uid] {
			if line.Source == "extra" {
				continue
			}
			old, ok := before[line.Node]
			a, b := e.pre.nodes[line.Node], next.nodes[line.Node]
			// Removing an override exposes every reachable client branch, even
			// when the last sampled client still sees exactly its old address.
			if b != nil && line.Source == "default" && (!ok || old.Source != "default") && strings.ContainsAny(b.Host, "(,") {
				if candidates == nil {
					candidates = map[string][]string{}
				}
				hosts, known := candidates[b.Host]
				if !known {
					account := next.users[uid]
					hosts = u.PossibleRouteDefaultHostsAt(b.Host, uid, account.planID, account.createdAt, e.pre.state.At)
					candidates[b.Host] = hosts
				}
				for _, host := range hosts {
					if ok && !old.Unknown && old.Host == host && a != nil && a.Port == b.Port {
						continue
					}
					need(host, portsFor(b))
				}
			}
			if ok && line.Host == old.Host && line.Port == old.Port && line.Unknown == old.Unknown && (a == nil || b == nil || a.Port == b.Port) {
				continue
			}
			ports := []int64{line.Port}
			if b != nil {
				ports = portsFor(b)
			}
			if line.Unknown {
				unknown = true
				continue
			}
			need(line.Host, ports)
		}
		// Condition-dependent defaults may be different for a different ID,
		// plan or registration date even with the same visible projection.
		if candidates == nil && len(checkedViews) < 1024 {
			checkedViews[pair] = true
		}
	}
	// A newly edited default is also used by future or currently overridden
	// members. Verify each branch of a changed expression, not only today's UA.
	for key := range e.affectedNodes {
		n := next.nodes[key]
		old := e.pre.nodes[key]
		if n == nil || !n.Visible || (old != nil && old.Visible && old.Host == n.Host && old.Port == n.Port) {
			continue
		}
		for h := range routeDefaultBranches(n.Host) {
			need(h, portsFor(n))
		}
	}
	e.visitAlternativeClients(next, need)
	if len(wanted) > 0 {
		check, err := e.svc.routeHealthLookup(ctx, e.tx, e.pre.state.At)
		if err != nil {
			return err
		}
		failures := 0
		missing := 0
		for _, host := range sortedRouteKeys(wanted) {
			ports := sortedRouteKeys(wanted[host])
			switch check(host, ports) {
			case "unhealthy":
				if failures < 4 {
					e.block(fmt.Sprintf("目标 %s 存在近期失败的服务端口，请先排查", host))
				}
				failures++
			case "healthy":
			default:
				unknown = true
				if missing < 8 {
					e.warn(fmt.Sprintf("目标 %s 的服务端口 %v 缺少完整健康证据", host, ports))
				}
				missing++
			}
		}
		if failures > 4 {
			e.block(fmt.Sprintf("共有 %d 个目标检测失败", failures))
		}
		if missing > 8 {
			e.warn(fmt.Sprintf("共有 %d 个目标缺少完整健康证据", missing))
		}
	}
	if unknown {
		e.warn("目标入口未覆盖全部端口或近期证据不足。请核实后明确确认并填写原因")
		if e.actor == 0 || !e.command.AcceptUnknown || e.command.Note == "" {
			e.block("入口健康未知，需要人工核实并填写原因")
		}
	}
	return nil
}
