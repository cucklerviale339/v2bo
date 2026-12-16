package admin

import (
	u "forest/go-api/internal/user"
	"strings"
)

// A node that is absent from the last sampled client may reappear on the
// next request. Verify only branches an entitled user can actually reach.
// The same shared permissions and condition parser serve real downloads.
func (p *routeSnapshot) possibleAddresses(id int64, n *RouteNode, override u.RouteOverride) []string {
	a, ok := p.users[id]
	if !ok || n == nil || !n.Visible || override.Replacement || n.Independent && (a.restricted || override.ExcludeIndependent) || !n.Independent && !n.permissions.Allows(a.groupID) {
		return nil
	}
	candidates := u.PossibleRouteDefaultHostsAt(n.Host, id, a.planID, a.createdAt, p.state.At)
	if len(candidates) == 0 {
		return nil
	}
	if override.Host != "" {
		return []string{override.Host}
	}
	if !n.Independent {
		if g := p.groups[p.links[routeKey{0, id}].group]; g != nil {
			return []string{g.Host}
		}
	}
	if !n.Independent && n.Address != 0 {
		member := p.links[routeKey{n.Address, id}]
		if g := p.groups[member.group]; g != nil {
			if member.defaults == "" {
				return []string{g.Host}
			}
			out := make([]string, 0, len(candidates))
			seen := map[string]bool{}
			for _, host := range candidates {
				if u.RouteAssignmentApplies(member.defaults, host) {
					host = g.Host
				}
				if !seen[host] {
					seen[host] = true
					out = append(out, host)
				}
			}
			return out
		}
	}
	return candidates
}

func (e *routeEdit) visitAlternativeClients(next *routeSnapshot, need func(string, []int64)) {
	global := e.command.Action == "insider" || e.command.Action == "insiderDelete"
	feedback := e.feedbackEdit()
	if !global && !feedback && len(e.moves) == 0 && len(e.affectedNodes) == 0 {
		return
	}
	prior := e.pre
	// For an unconditional, unchanged node, the regular projection already
	// covers every eligible account. Also check a move hidden by expiration
	// or a release whose current global override masks the default.
	var deferred []int64
	for id, target := range e.moves {
		if !next.users[id].valid || target == 0 && (next.override(id).Rule != 0 || next.links[routeKey{0, id}].group != 0) {
			deferred = append(deferred, id)
		}
	}
	for key, n := range next.nodes {
		if !n.Visible {
			continue
		}
		prev := prior.nodes[key]
		edited := e.affectedNodes[key]
		if feedback && n.Independent || !feedback && !edited && !global && n.Address != e.command.Address {
			continue
		}
		knownClient := !strings.Contains(n.Host, "(U") && !edited
		if knownClient && !(len(deferred) > 0 && (feedback || n.Address == e.command.Address)) {
			continue
		}
		if edited && prev != nil && n.Address == prev.Address && n.Port == prev.Port && n.Host == prev.Host && n.Visible == prev.Visible && n.profile == prev.profile && e.command.Action == "bind" {
			continue
		}
		ports := routeServingPorts(n.Port)
		checked := map[string]bool{}
		visit := func(uid int64) {
			a := next.users[uid]
			dest, moving := e.moves[uid]
			if !a.valid && !a.downloadable && !moving {
				return
			}
			currentOverride := next.override(uid)
			// A member released while covered should also be able to use the
			// resulting default once the global override expires.
			if moving && dest == 0 {
				currentOverride = u.RouteOverride{}
			}
			to := next.possibleAddresses(uid, n, currentOverride)
			if moving && dest == 0 && !feedback && !n.Independent && next.links[routeKey{0, uid}].group > 0 && n.permissions.Allows(a.groupID) {
				// A lower-layer release is still real when masked by feedback.
				to = u.PossibleRouteDefaultHostsAt(n.Host, uid, a.planID, a.createdAt, next.state.At)
			}
			if len(to) == 0 {
				return
			}
			old := prior.possibleAddresses(uid, prev, prior.override(uid))
			for _, host := range to {
				if checked[host] {
					continue
				}
				unchanged := false
				if prev != nil && prev.Port == n.Port {
					for _, v := range old {
						if v == host {
							unchanged = true
							break
						}
					}
				}
				if !unchanged {
					need(host, ports)
					checked[host] = true
				}
			}
		}
		if knownClient {
			for _, uid := range deferred {
				visit(uid)
			}
		} else if edited {
			for id := range next.users {
				visit(id)
			}
		} else {
			for id := range e.selected {
				visit(id)
			}
		}
	}
}
