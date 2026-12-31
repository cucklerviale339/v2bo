package admin

import (
	"context"
	"database/sql"
	usersvc "forest/go-api/internal/user"
	"sort"
)

// A selector may have changed even if all current users still see the same
// destination. Include disabled rules and bindings, and only the allocation
// versions/rosters referenced by this operation.
func (p *entryPlan) reviewRevision(ctx context.Context, tx *sql.Tx) (string, error) {
	cmd := p.cmd
	cmd.Mode, cmd.Request, cmd.Revision = "", "", ""
	var selectors string
	refs := map[int64]bool{cmd.Group: true}
	if p.Destination > 0 {
		refs[p.Destination] = true
	}
	for _, g := range p.original.Destinations {
		refs[g.ID] = true
	}
	for _, id := range p.touched {
		refs[id] = true
	}
	for _, m := range p.incident.Restored {
		refs[m.Group] = true
	}
	ids := make([]int64, 0, len(refs))
	for id := range refs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	groups, err := entryGroups(ctx, tx, ids)
	if err != nil {
		return "", err
	}
	var roster []entryRelation
	accounts := map[int64]bool{}
	for _, m := range p.state.Relations {
		if !refs[m.Group] {
			continue
		}
		roster = append(roster, m)
		if valid, ok := p.state.Accounts[m.User]; ok {
			accounts[m.User] = valid
		}
	}
	// Include all routes for affected people, including overridden origins.
	// Unrelated expirations and edits to a disjoint address group must not
	// invalidate this preflight. Apply still compares the full before/after.
	affected := map[int64]bool{}
	hosts := map[string]bool{p.group.Host: true, p.To: true}
	if p.Removal != nil {
		for _, g := range groups {
			hosts[g.Host] = true
		}
	}
	for _, rs := range [][]entryRelation{roster, p.moves, p.original.Relations} {
		for _, m := range rs {
			affected[m.User] = true
			hosts[m.Origin] = true
		}
	}
	var routes []usersvc.EntryRoute
	addresses := map[int64]bool{}
	if cmd.Address > 0 {
		addresses[cmd.Address] = true
	}
	for _, r := range p.state.Routes {
		if !affected[r.User] && !refs[r.Group] {
			continue
		}
		routes = append(routes, r)
		if r.Address > 0 {
			addresses[r.Address] = true
		}
	}
	addressIDs := []int64{}
	for id := range addresses {
		addressIDs = append(addressIDs, id)
	}
	names := []string{}
	for h := range hosts {
		if h != "" && h != "*" {
			names = append(names, h)
		}
	}
	// Retain every potential selector for the originating addresses. All
	// special rules are global selectors and intentionally stay in scope.
	err = tx.QueryRowContext(ctx, `WITH scope AS (
 SELECT unnest($1::bigint[]) id UNION SELECT group_id FROM v2_node_address_rule WHERE lower(rtrim(host,'.'))=ANY($2::text[])
 UNION SELECT id FROM v2_node_address_group WHERE lower(rtrim(fixed_host,'.'))=ANY($2::text[])
 ), config AS (
 SELECT 'a' AS kind,md5(to_jsonb(g)::text) AS v FROM v2_node_address_group g WHERE g.id IN(SELECT id FROM scope)
 UNION ALL SELECT 'r',md5(to_jsonb(r)::text) FROM v2_node_address_rule r WHERE r.group_id IN(SELECT id FROM scope)
 UNION ALL SELECT 'b',md5(to_jsonb(b)::text) FROM v2_node_address_binding b WHERE b.address_group_id IN(SELECT id FROM scope)
 UNION ALL SELECT 'm',md5(to_jsonb(s)::text) FROM v2_entry_scope_member s
 JOIN v2_dispatch_investigation_member m USING(user_id,link_id) WHERE m.group_id=ANY($3::bigint[])
 UNION ALL SELECT 'p',md5(to_jsonb(p)::text) FROM v2_entry_branch p
 UNION ALL SELECT 'v',name FROM v2_entry_migrations WHERE name='member_paths_v1'
 UNION ALL SELECT 'i',md5(to_jsonb(i)::text) FROM v2_insider_rule i)
 SELECT COALESCE(string_agg(kind||v,'' ORDER BY kind,v),'') FROM config`, addressIDs, names, ids).Scan(&selectors)
	if err != nil {
		return "", err
	}
	return entryDigest([]any{p.actor, cmd, p.group, p.pool, p.poolVersion, p.moves, p.original, p.version, p.touched, p.To,
		selectors, groups, roster, accounts, routes}), nil
}
