package admin

import (
	"fmt"
	"sort"
	"strings"

	u "forest/go-api/internal/user"
)

// PostgreSQL does not roll back identity sequences. The result of preview and
// apply must still be identical for every existing entity and real endpoint.
// Only identities born in this transaction may be replaced with placeholders.
func (e *routeEdit) projectedDigest(next *routeSnapshot, lines []u.RouteDecision) string {
	if len(lines) == 0 {
		return ""
	}
	c := e.command
	newRule := c.Action == "insider" && c.Insider != nil && (c.Insider.ID == nil || *c.Insider.ID == 0)
	type projected struct {
		Key, Name, Host, Source  string
		Scope, Group, Rule, Port int64
		Unknown, Replacement     bool
	}
	out := make([]projected, 0, len(lines))
	for _, d := range lines {
		line := projected{d.Node, d.Name, d.Host, d.Source, d.Address, d.Group, d.Rule, d.Port, d.Unknown, d.Replacement}
		if e.generated && d.Group == e.result.Group {
			line.Group = -1
		}
		if newRule && d.Rule == e.result.Group {
			line.Rule = -1
			prefix := fmt.Sprintf("extra/insider/%d/", d.Rule)
			if strings.HasPrefix(d.Node, prefix) {
				line.Key = "extra/insider/new/" + strings.TrimPrefix(d.Node, prefix)
			}
		}
		if next.nodes[d.Node] != nil && e.pre.nodes[d.Node] == nil {
			line.Key = "new-server"
		}
		out = append(out, line)
	}
	return entryDigest(out)
}

func (e *routeEdit) accountDigests(next *routeSnapshot) []any {
	p := e.pre
	before, after := map[*u.RouteDecision]string{}, map[*u.RouteDecision]string{}
	accounts := make([]any, 0, len(e.selected))
	// Include even hidden and currently ineligible destinations in a feedback
	// preview. They are the routes that become effective on withdrawal.
	type relation struct{ Scope, Group, Version int64 }
	var covered map[int64][]relation
	if e.feedbackEdit() {
		covered = map[int64][]relation{}
		for k, v := range p.links {
			if k.scope != 0 && e.selected[k.user] {
				covered[k.user] = append(covered[k.user], relation{k.scope, v.group, v.version})
			}
		}
	}
	for _, id := range sortedRouteKeys(e.selected) {
		a := p.users[id]
		v := p.links[routeKey{e.command.Address, id}]
		prev, post := "", ""
		if lines := p.results[id]; len(lines) > 0 {
			ptr := &lines[0]
			prev = before[ptr]
			if prev == "" {
				prev = entryDigest(lines)
				before[ptr] = prev
			}
		}
		if lines := next.results[id]; len(lines) > 0 {
			ptr := &lines[0]
			post = after[ptr]
			if post == "" {
				post = e.projectedDigest(next, lines)
				after[ptr] = post
			}
		}
		links := covered[id]
		sort.Slice(links, func(i, j int) bool { return links[i].Scope < links[j].Scope })
		accounts = append(accounts, []any{id, links, a.valid, a.downloadable, a.reason, a.planID, a.createdAt, a.groupID, a.restricted, v.group, v.version, prev, post})
	}
	return accounts
}

func (e *routeEdit) describePendingEntities() {
	c := e.command
	if c.Action == "scope" && c.Address == 0 {
		e.result.Address = 0
	}
	if e.result.Group <= 0 {
		return
	}
	var from, to string
	switch {
	case e.generated:
		from = assignmentLabel(e.result.Group)
		to = "待建组"
	case c.Action == "insider" && c.Insider != nil && (c.Insider.ID == nil || *c.Insider.ID == 0):
		from = fmt.Sprintf("#%d ", e.result.Group)
		to = "待建规则 "
	default:
		return
	}
	for i := range e.result.Items {
		impact := &e.result.Items[i]
		impact.After = strings.ReplaceAll(impact.After, from, to)
	}
	e.result.Group = 0
}
