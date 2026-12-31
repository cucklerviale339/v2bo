package admin

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	usersvc "forest/go-api/internal/user"
)

// EntryRemoval is also the public audit summary. Never copy the dissolved
// roster or protected account IDs into it.
type EntryRemoval struct {
	Groups       []int64
	Links, Roots int
	Protected    bool
	Repair       []int64 `json:",omitempty"`
}

// The list reviewed by the operator is the only permissible write set.
// In particular a newly unused group must not be swept into an earlier plan.
func validateRemoval(c EntryCommand) error {
	if len(c.Targets) == 0 || len(c.Targets) > 200 || c.Group != c.Targets[0] ||
		c.Address != 0 || c.Pool != 0 || c.Event != 0 || c.Root != 0 || c.Hours != 0 ||
		c.Note != "" || c.Chain || c.Partial || c.Rebind {
		return splitEditInvalid("请指定要删除的零下发组，每次最多 200 个，不可同时更改其他配置")
	}
	for i, id := range c.Targets {
		if id <= 0 || (i > 0 && id <= c.Targets[i-1]) {
			return splitEditInvalid("分组编号必须按升序排列且不能重复")
		}
	}
	return nil
}

func lockRemoval(ctx context.Context, tx *sql.Tx, ids []int64) error {
	// The common path already holds the dispatch, configuration and
	// membership locks. Also serialize scope migration and account changes.
	if err := requireLegacyDispatch(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `LOCK TABLE v2_entry_scope_member IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT id FROM v2_dispatch_monitor WHERE id IN
	 (SELECT monitor_id FROM v2_dispatch_investigation_group WHERE id=ANY($1::bigint[])) ORDER BY id FOR SHARE`, ids); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `SELECT id FROM v2_user WHERE id IN
	 (SELECT user_id FROM v2_dispatch_investigation_member WHERE group_id=ANY($1::bigint[])
	  UNION SELECT user_id FROM v2_dispatch_global_member WHERE group_id=ANY($1::bigint[]))
	 ORDER BY id FOR SHARE`, ids)
	return err
}

// The report excludes users who exhausted their quota. The profile endpoint
// can still serve their configuration. Reuse the request reader for precisely
// those extra accounts, keeping the reporting and promotion rules unchanged.
func reviewDownloadable(ctx context.Context, tx *sql.Tx, st entryState, status map[int64]string, at int64) ([]int64, string, error) {
	var users []int64
	seen := map[int64]bool{}
	for _, m := range st.Relations {
		if reason, ok := status[m.Group]; !ok || reason != "" || st.Accounts[m.User] || seen[m.User] {
			continue
		}
		seen[m.User] = true
		users = append(users, m.User)
	}
	if len(users) == 0 {
		return nil, "", nil
	}
	ids := make([]int64, 0)
	err := scanRouteRows(ctx, tx, `SELECT u.id FROM v2_user u WHERE `+usersvc.RouteDownloadableSQL()+` AND u.id=ANY($2::bigint[]) ORDER BY u.id`, func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
		return nil
	}, at, users)
	if err != nil || len(ids) == 0 {
		return nil, "", err
	}
	routes, err := usersvc.LegacyRouteDecisions(ctx, tx, at, ids, nil)
	if err != nil {
		return nil, "", err
	}
	for _, r := range routes {
		if reason, ok := status[r.Group]; ok && reason == "" {
			status[r.Group] = "仍有可下载的订阅配置使用本组"
		}
	}
	return ids, entryDigest(routes), nil
}

func planUnusedRemoval(ctx context.Context, tx *sql.Tx, p *entryPlan, at int64) error {
	if err := requireLegacyDispatch(ctx, tx); err != nil {
		return err
	}
	status, err := entryDeletionReview(ctx, tx, p.state, 0, true)
	if err != nil {
		return err
	}
	ids := p.cmd.Targets
	removal := &EntryRemoval{Groups: slices.Clone(ids)}
	selected := map[int64]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	for id := range status {
		if !selected[id] {
			delete(status, id)
		}
	}
	p.downloads, p.downloadDigest, err = reviewDownloadable(ctx, tx, p.state, status, at)
	if err != nil {
		return err
	}
	for _, id := range ids {
		g, ok := p.state.Groups[id]
		if !ok || !g.Active {
			return p.block(fmt.Sprintf("分配 #%d 已停用或删除，请刷新", id))
		}
		reason, ok := status[id]
		if !ok {
			return p.block(fmt.Sprintf("分配 #%d 仍有全站下发，整批未删除", id))
		}
		if reason != "" {
			return p.block(fmt.Sprintf("分配 #%d 暂不能删除，%s", id, reason))
		}
		if g.Root == id && g.Scope == "business" {
			removal.Roots++
		}
	}
	if len(ids) == 1 {
		p.From = p.group.Host
	}
	excluded, err := usersvc.AddressExclusions(ctx, tx)
	if err != nil {
		return err
	}
	for _, m := range p.state.Relations {
		if !selected[m.Group] {
			continue
		}
		p.Relationships++
		if excluded(m.User) {
			removal.Protected = true
		}
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_entry_scope_member b
	 JOIN v2_dispatch_investigation_member m USING(user_id,link_id) WHERE m.group_id=ANY($1::bigint[])`, ids).Scan(&removal.Links); err != nil {
		return err
	}
	if err = scanRouteRows(ctx, tx, `SELECT id FROM v2_dispatch_investigation_group
	 WHERE id=ANY($1::bigint[]) AND observation_repair_pending ORDER BY id`, func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		removal.Repair = append(removal.Repair, id)
		return nil
	}, ids); err != nil {
		return err
	}
	p.Removal = removal
	p.touched = ids
	p.version = entryDigest([]any{removal, p.Relationships, p.downloads, p.downloadDigest})
	return nil
}

// Unlink just the selected destinations. A root carried by another allocation
// remains its historical source. No restored IP rules, DNS, probe changes,
// pool operations, archived allocations or edits to special rules.
func removeUnusedAllocations(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	ids := p.Removal.Groups
	exec := func(q string) (int64, error) {
		r, err := tx.ExecContext(ctx, q, ids)
		if err != nil {
			return 0, err
		}
		return r.RowsAffected()
	}
	// A surviving original group must not admit the detached members again
	// on its next cycle. Retain the normal opt-out only for such roots.
	_, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_exit(root_id,origin_host,user_id,actor,at)
	 SELECT m.root_id,m.origin_host,m.user_id,$2,$3 FROM v2_dispatch_investigation_member m
	 JOIN v2_dispatch_investigation_group r ON r.id=m.root_id AND r.id=r.root_id
	 WHERE m.group_id=ANY($1::bigint[]) AND NOT (r.id=ANY($1::bigint[]))
	 AND r.active AND r.route_scope='business' AND r.policy='smart' AND NOT r.manual_only
	 ON CONFLICT(root_id,origin_host,user_id) DO NOTHING`, ids, p.actor, p.At)
	if err != nil {
		return err
	}
	n, err := exec(`DELETE FROM v2_entry_scope_member b USING v2_dispatch_investigation_member m
	 WHERE (b.user_id,b.link_id)=(m.user_id,m.link_id) AND m.group_id=ANY($1::bigint[])`)
	if err != nil {
		return err
	}
	if n != int64(p.Removal.Links) {
		return splitEditInvalid("成员绑定已变化，未删除")
	}
	n, err = exec(`DELETE FROM v2_dispatch_investigation_member WHERE group_id=ANY($1::bigint[])`)
	if err != nil {
		return err
	}
	k, err := exec(`DELETE FROM v2_dispatch_global_member WHERE group_id=ANY($1::bigint[])`)
	if err != nil {
		return err
	}
	if n+k != int64(p.Relationships) {
		return splitEditInvalid("分组关系已变化，未删除")
	}
	n, err = exec(`DELETE FROM v2_dispatch_investigation_group g WHERE g.id=ANY($1::bigint[])
	 AND g.active AND g.address_id=0 AND g.temporary_host='' AND g.lifecycle_role='ordinary'
	 AND NOT EXISTS(SELECT FROM v2_entry_maintenance h WHERE h.group_id=g.id)`)
	if err != nil {
		return err
	}
	if n != int64(len(ids)) {
		return splitEditInvalid("分组状态已变化，未删除")
	}
	return nil
}

// Leave the standard full-site verifier intact for all other commands.
// The only expected difference is removal of the reviewed relationships.
func verifyUnusedRemoval(ctx context.Context, tx *sql.Tx, old *entryState, next entryState, p *entryPlan, at int64) error {
	r := p.Removal
	if len(p.downloads) > 0 {
		routes, err := usersvc.LegacyRouteDecisions(ctx, tx, at, p.downloads, nil)
		if err != nil {
			return err
		}
		if entryDigest(routes) != p.downloadDigest {
			return splitEditInvalid("可下载的订阅配置已变化，已整批回滚")
		}
	}
	if len(old.Groups) != len(next.Groups)+len(r.Groups) || !slices.Equal(old.Routes, next.Routes) {
		return splitEditInvalid("删除会改变当前全站下发，已整批回滚")
	}
	removed := map[int64]bool{}
	for _, id := range r.Groups {
		if _, ok := next.Groups[id]; ok {
			return splitEditInvalid("分组未完整删除，已回滚")
		}
		removed[id] = true
	}
	for id, g := range next.Groups {
		if prior, ok := old.Groups[id]; !ok || prior != g {
			return splitEditInvalid("其他分组状态已变化，已回滚")
		}
	}
	for _, route := range old.Routes {
		if removed[route.Group] {
			return splitEditInvalid("分组已有下发，已回滚")
		}
	}
	kept := make([]entryRelation, 0, len(next.Relations))
	for _, m := range old.Relations {
		if !removed[m.Group] {
			kept = append(kept, m)
		}
	}
	if !slices.Equal(kept, next.Relations) {
		return splitEditInvalid("存在未核对的成员变动，已回滚")
	}
	old.Relations = kept
	return nil
}

func auditUnusedRemoval(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	for _, id := range p.Removal.Groups {
		g := p.state.Groups[id]
		if err := investigationAudit(ctx, tx, g.Root, id, "entry_deleteUnused", 0, map[string]any{
			"actor": p.actor, "change_id": p.ID, "host": g.Host,
			"monitor_id": g.Monitor, "monitor_version": g.MonitorVersion,
			"repair_cancelled": slices.Contains(p.Removal.Repair, id),
		}); err != nil {
			return err
		}
	}
	return nil
}
