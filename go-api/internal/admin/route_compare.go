package admin

import (
	"errors"
	"fmt"
	u "forest/go-api/internal/user"
	"sort"
	"strings"
)

type comparedRoute struct {
	Host, Source             string
	Group, Scope, Rule, Port int64
	Unknown                  bool
}

func routeProjection(lines []u.RouteDecision) map[string]comparedRoute {
	result := make(map[string]comparedRoute, len(lines))
	for _, d := range lines {
		result[d.Node] = comparedRoute{d.Host, d.Source, d.Group, d.Address, d.Rule, d.Port, d.Unknown}
	}
	return result
}
func routeLabel(v comparedRoute) string {
	if v.Unknown {
		return "客户端未知"
	}
	if v.Host == "" {
		return "不下发"
	}
	s := map[string]string{"extra": "额外节点", "insider": "全局指定", "default": "节点默认", "group": "分组", "feedback": "手动反馈"}[v.Source]
	if v.Group != 0 {
		if v.Source == "feedback" {
			s = fmt.Sprintf("手动反馈 #%d", v.Group)
		} else {
			s = fmt.Sprintf("分组 #%d", v.Group)
		}
	} else if v.Rule != 0 {
		s += fmt.Sprintf(" #%d", v.Rule)
	}
	if v.Port > 0 {
		return fmt.Sprintf("%s %s · 端口 %d", s, v.Host, v.Port)
	}
	return s + " " + v.Host
}
func (e *routeEdit) selectedGroups(ids ...int64) {
	set := map[int64]bool{}
	for _, id := range ids {
		if id > 0 {
			set[id] = true
			e.touched[id] = true
		}
	}
	for k, v := range e.pre.links {
		if set[v.group] {
			e.selected[k.user] = true
		}
	}
}
func (e *routeEdit) warn(s string) {
	for _, existing := range e.result.Warnings {
		if existing == s {
			return
		}
	}
	e.result.Warnings = append(e.result.Warnings, s)
}
func (e *routeEdit) compare(next *routeSnapshot) error {
	p := e.pre
	c := e.command
	// Every member relation is checked independently of current membership visibility.
	for key, old := range p.links {
		after, ok := next.links[key]
		target, moving := e.moves[key.user]
		if !ok && c.Action == "feedbackRemove" && moving && key.scope == 0 && target == 0 && old.group == c.Group {
			continue
		}
		if !ok || ((!moving || key.scope != c.Address) && old != after) || (moving && key.scope == c.Address && (after.group != target || old.version == after.version)) {
			return errors.New("变更超出确认的成员范围，操作已撤回")
		}
	}
	for k, a := range next.links {
		if _, exists := p.links[k]; !exists {
			if dest, ok := e.moves[k.user]; !ok || k.scope != c.Address || a.group != dest {
				return errors.New("出现未确认的成员分配")
			}
		}
	}
	for uid, target := range e.moves {
		if a, exists := next.links[routeKey{c.Address, uid}]; (!exists && c.Action != "feedbackRemove") || a.group != target {
			return errors.New("成员未按预期交接")
		}
	}
	// Member and address operations are confined to the declared scope. Node edits
	// may only affect the explicit node set. A global rule change cannot alter either.
	global := c.Action == "insider" || c.Action == "insiderDelete"
	changes := map[int64]RouteImpact{}
	// Many accounts have the same immutable view. Cache by the two shared
	// projection pointers, never by host alone (the rule IDs must also match).
	type delta struct {
		old, now map[string]comparedRoute
		keys     []string
	}
	cache := map[routeViewPair]delta{}
	rendered := map[routeViewPair]RouteImpact{}
	profileChanges := map[string]bool{}
	portChanges := map[string]bool{}
	for key := range e.affectedNodes {
		a, b := p.nodes[key], next.nodes[key]
		if a != nil && b != nil {
			profileChanges[key] = a.profile != b.profile || a.Name != b.Name
			portChanges[key] = a.Port != b.Port
		}
	}
	for uid := range p.users {
		pair := routeViewKey(p.results[uid], next.results[uid], e.selected[uid])
		// These immutable projections include every node, permission outcome,
		// source, port and group. Keep selection in the key so an unselected
		// account cannot reuse a successful scope check made for another.
		if saved, ok := rendered[pair]; ok {
			saved.User = uid
			changes[uid] = saved
			e.selected[uid] = true
			continue
		}
		d, cached := cache[pair]
		if !cached {
			old, now := routeProjection(p.results[uid]), routeProjection(next.results[uid])
			keys := map[string]bool{}
			for key, v := range old {
				if after, ok := now[key]; !ok || after != v {
					keys[key] = true
				}
			}
			for key, r := range now {
				if _, ok := old[key]; !ok || profileChanges[key] || portChanges[key] || e.extraChanged && r.Source == "extra" && r.Rule == e.result.Group {
					keys[key] = true
				}
			}
			d = delta{old, now, sortedRouteKeys(keys)}
			if len(cache) < 256 {
				cache[pair] = d
			}
		}
		old, now, keys := d.old, d.now, d.keys
		_, moved := e.moves[uid]
		if len(keys) == 0 && !moved && !e.selected[uid] {
			continue
		}
		item := RouteImpact{User: uid, Nodes: []string{}}
		before, after := map[string]bool{}, map[string]bool{}
		visibleChange, contentChange, portsChanged := false, false, false
		for _, key := range keys {
			a, existed := old[key]
			b, exists := now[key]
			if !global && !e.affectedNodes[key] {
				scopeOk := a.Scope == c.Address && b.Scope == c.Address
				if e.feedbackEdit() {
					n := p.nodes[key]
					scopeOk = n != nil && !n.Independent && a.Scope == b.Scope && (a.Source == "feedback" || b.Source == "feedback")
				}
				if !e.selected[uid] || !existed || !exists || !scopeOk || a.Source == "insider" || b.Source == "insider" || a.Source == "extra" || b.Source == "extra" {
					return fmt.Errorf("用户 #%d 节点 %s 的结果超出本次选择，操作已撤回", uid, key)
				}
			}
			if (exists && b.Unknown) || (existed && a.Unknown) {
				e.warn("部分用户缺少近期客户端信息，客户端相关的差异仅为估计")
			}
			if a.Host != b.Host || a.Port != b.Port || existed != exists || a.Unknown != b.Unknown {
				visibleChange = true
			}
			if profileChanges[key] || e.extraChanged && b.Source == "extra" && b.Rule == e.result.Group {
				contentChange = true
			}
			if n := next.nodes[key]; n != nil && n.implicitName && existed && a.Host != b.Host {
				e.warn(fmt.Sprintf("节点 %s 没有单独指定握手域名。更换地址前请核对协议的默认握手名和证书", n.Name))
			}
			left, right := routeLabel(a), routeLabel(b)
			if portChanges[key] {
				left += " · 全部端口 " + p.nodes[key].Port
				right += " · 全部端口 " + next.nodes[key].Port
				portsChanged = true
			}
			before[left] = true
			after[right] = true
			name := key
			if n := p.nodes[key]; n != nil {
				name = n.Name + " (" + key + ")"
			} else if n := next.nodes[key]; n != nil {
				name = n.Name + " (" + key + ")"
			}
			item.Nodes = append(item.Nodes, name)
		}
		item.Before = strings.Join(sortedRouteKeys(before), "、")
		item.After = strings.Join(sortedRouteKeys(after), "、")
		switch {
		case portsChanged:
			item.Bucket = "changed"
			item.Reason = "连接端口变化"
		case visibleChange:
			item.Bucket = "changed"
			item.Reason = "当前返回内容改变"
		case contentChange:
			item.Bucket = "changed"
			item.Reason = "节点名称或协议配置变化"
		case len(keys) > 0:
			item.Bucket = "same"
			item.Reason = "来源改变，地址不变"
		default:
			item.Bucket = "later"
			_, item.Reason = p.status(c.Address, uid)
			if moved {
				item.Before = assignmentLabel(p.links[routeKey{c.Address, uid}].group)
				item.After = assignmentLabel(e.moves[uid])
				if e.feedbackEdit() {
					item.Before = e.from
					item.After = e.to
				}
			} else {
				item.Before = e.from
				item.After = e.to
			}
		}
		// No visible difference can still mean a user-specific disposition.
		// Build those records independently, even when both views are empty.
		if len(keys) > 0 && len(rendered) < 512 {
			rendered[pair] = item
		}
		changes[uid] = item
		e.selected[uid] = true
	}
	for uid, item := range e.notes {
		if _, willChange := changes[uid]; !willChange {
			changes[uid] = item
		}
	}
	downloadOnly := 0
	for _, uid := range sortedRouteKeys(changes) {
		it := changes[uid]
		if a := p.users[uid]; !a.valid && a.downloadable && (it.Bucket == "changed" || it.Bucket == "same") {
			downloadOnly++
			it.Reason = a.reason + "，仍可获取配置 · " + it.Reason
		}
		switch it.Bucket {
		case "changed":
			e.result.Changed++
		case "same":
			e.result.Same++
		case "later":
			e.result.Later++
		case "skipped":
			e.result.Skipped++
		case "conflict":
			e.result.Conflicts++
		}
		e.result.Items = append(e.result.Items, it)
	}
	if downloadOnly != 0 {
		e.warn(fmt.Sprintf("其中 %d 人不计入有效订阅，但仍可获取配置，已按实际可下载的内容核对", downloadOnly))
	}
	e.result.compactNodes()
	e.result.Total = e.result.Changed + e.result.Same + e.result.Later
	if e.result.Conflicts > 0 {
		e.result.Blocked = append(e.result.Blocked, "存在后续变更或无法核实的关系，请另选可处理的成员")
	}
	if len(e.moves) == 0 && e.result.Skipped > 0 && e.result.Total == 0 {
		e.result.Blocked = append(e.result.Blocked, "没有需要变更的成员")
	}
	sort.Strings(e.result.Warnings)
	sort.Strings(e.result.Blocked)
	return nil
}
func assignmentLabel(id int64) string {
	if id == 0 {
		return "节点默认"
	}
	return fmt.Sprintf("分组 #%d", id)
}
