package admin

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	u "forest/go-api/internal/user"
)

// Manual feedback owns its roster. Only the global row is authoritative.
// An exit is an admission exclusion, never a saved destination or a selector.
type EntryFeedbackReport struct {
	Groups    int `json:"groups"`
	Members   int `json:"members"`
	Relations int `json:"relations"`
	Bindings  int `json:"bindings"`
}

type feedbackLink struct {
	Feedback, Root, User, Link, Business               int64
	Version, RosterVersion, Revision, BusinessRevision int64
	Bindings                                           string
}

type feedbackPlan struct {
	report EntryFeedbackReport
	links  []feedbackLink
	users  []int64
}

// group=0 is reserved for an explicit whole-site upgrade. A roster edit
// must not touch a retained (possibly hidden) account or another feedback group.
func reviewFeedback(ctx context.Context, tx *sql.Tx, group int64, users []int64, scopes []scopePlan) (p feedbackPlan, err error) {
	var args []any
	filter := ""
	if group != 0 {
		if len(users) == 0 {
			return p, nil
		}
		filter = " AND g.id=$1 AND w.user_id=ANY($2::bigint[])"
		args = []any{group, users}
	}
	// A source root may already have been removed. The current group and
	// link, not the historical root, determine ownership. Do not overlook
	// a dangling current destination, even when it has no live traffic.
	rows, err := tx.QueryContext(ctx, `SELECT g.id,g.root_id,w.user_id,m.link_id,m.group_id,
 m.entry_version,w.entry_version,g.revision,COALESCE(b.revision,0),a.evidence,a.n,
 COALESCE(b.route_scope='business' AND b.address_id=0 AND b.kind<>'confirmed',false)
 FROM v2_dispatch_global_member w JOIN v2_dispatch_investigation_group g ON g.id=w.group_id
 JOIN v2_dispatch_investigation_member m ON m.user_id=w.user_id
 LEFT JOIN v2_dispatch_investigation_group b ON b.id=m.group_id
 CROSS JOIN LATERAL (SELECT count(*) n,
   COALESCE(jsonb_agg(jsonb_build_array(s.address_id,s.old_rule_id) ORDER BY s.address_id),'[]')::text evidence
   FROM v2_entry_scope_member s WHERE (s.user_id,s.link_id)=(m.user_id,m.link_id)) a
 WHERE g.active AND `+routeFeedbackSQL+filter+`
 ORDER BY g.id,w.user_id,m.link_id`, args...)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	affected := map[int64]bool{}
	feedback := map[int64]bool{}
	detaching := map[int64]bool{}
	for rows.Next() {
		var l feedbackLink
		var bindings int
		var ordinary bool
		if err = rows.Scan(&l.Feedback, &l.Root, &l.User, &l.Link, &l.Business, &l.Version, &l.RosterVersion, &l.Revision, &l.BusinessRevision, &l.Bindings, &bindings, &ordinary); err != nil {
			return p, err
		}
		if !ordinary {
			return p, splitEditInvalid(fmt.Sprintf("手动反馈涉及实锤或非业务分组 #%d，请先核对，未改变成员", l.Business))
		}
		if !detaching[l.User] {
			detaching[l.User] = true
			p.users = append(p.users, l.User)
		}
		affected[l.Business], affected[l.Feedback], feedback[l.Feedback] = true, true, true
		p.links = append(p.links, l)
		p.report.Bindings += bindings
	}
	if err = rows.Err(); err != nil || len(p.links) == 0 {
		return p, err
	}
	// A first upgrade can create bindings before detaching the same users.
	// All links for these users go away, including the newly converted ones.
	for _, s := range scopes {
		for _, l := range s.links {
			if detaching[l.User] {
				p.report.Bindings++
			}
		}
	}
	p.report.Groups, p.report.Members, p.report.Relations = len(feedback), len(p.users), len(p.links)
	ids := make([]int64, 0, len(affected))
	for id := range affected {
		ids = append(ids, id)
	}
	var busy int64
	// A feedback incident records a versioned roster and detects later edits on
	// restore. An unmarked split must not freeze manual admissions indefinitely.
	// Keep the stricter checks on business sources, upgrades and active holds.
	err = tx.QueryRowContext(ctx, `SELECT g.id FROM v2_dispatch_investigation_group g WHERE g.id=ANY($1::bigint[]) AND (
 g.temporary_host<>'' OR g.temporary_monitor_id<>0 OR EXISTS(SELECT FROM v2_entry_maintenance t
 WHERE t.group_id=g.id OR t.original->'Destinations' @> jsonb_build_array(jsonb_build_object('ID',g.id)))
 OR EXISTS(SELECT FROM v2_entry_incident i WHERE i.closed_at=0
 AND NOT (g.id=$2 AND i.marked_at=0 AND NOT i.automatic_hold AND i.snapshot ? 'FeedbackResidual')
 AND (i.group_id=g.id
 OR i.snapshot->'Destinations' @> jsonb_build_array(jsonb_build_object('ID',g.id))
 OR i.snapshot->'After' @> jsonb_build_array(jsonb_build_object('Group',g.id)))))
 ORDER BY g.id LIMIT 1`, ids, group).Scan(&busy)
	if err == nil {
		return p, splitEditInvalid(fmt.Sprintf("分组 #%d 正在维护或等待故障复核，暂不能解除业务归属", busy))
	}
	if err != sql.ErrNoRows {
		return p, err
	}
	return p, nil
}

// Run only while holding the dispatch and address locks. The old link is
// removed without restoring a consumed address rule or resetting anyone
// else's generation or observation clock.
func detachFeedback(ctx context.Context, tx *sql.Tx, p feedbackPlan) error {
	if len(p.links) == 0 {
		return nil
	}
	links := make([]int64, 0, len(p.links))
	users := make([]int64, 0, len(p.links))
	groups := map[int64]bool{}
	for _, l := range p.links {
		links = append(links, l.Link)
		users = append(users, l.User)
		groups[l.Business] = true
	}
	const selected = ` FROM v2_dispatch_investigation_member m
 JOIN unnest($1::bigint[],$2::bigint[]) x(user_id,link_id) USING(user_id,link_id)`
	actor, _ := ctx.Value(addressActor{}).(int64)
	_, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_exit(root_id,origin_host,user_id,actor,at)
 SELECT m.root_id,m.origin_host,m.user_id,$3,$4`+selected+`
 ON CONFLICT(root_id,origin_host,user_id) DO NOTHING`, users, links, actor, time.Now().Unix())
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM v2_dispatch_stability_receipt d USING (SELECT m.origin_host,m.user_id`+selected+`) old
 WHERE (d.origin_host,d.user_id)=(old.origin_host,old.user_id)`, users, links); err != nil {
		return err
	}
	for _, step := range []struct {
		table string
		count int
	}{
		{"v2_entry_scope_member", p.report.Bindings},
		{"v2_dispatch_investigation_member", len(links)},
	} {
		r, e := tx.ExecContext(ctx, "DELETE FROM "+step.table+` m USING unnest($1::bigint[],$2::bigint[]) x(user_id,link_id)
 WHERE (m.user_id,m.link_id)=(x.user_id,x.link_id)`, users, links)
		if e != nil {
			return e
		}
		if n, e := r.RowsAffected(); e != nil || n != int64(step.count) {
			return splitEditInvalid("原业务归属或地址组绑定已变化，未提交")
		}
	}
	source := make([]int64, 0, len(groups))
	for id := range groups {
		source = append(source, id)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=ANY($1::bigint[])`, source); err != nil {
		return err
	}
	var retained bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_dispatch_investigation_member WHERE user_id=ANY($1::bigint[]))
 OR EXISTS(SELECT FROM v2_entry_scope_member WHERE user_id=ANY($1::bigint[]))`, p.users).Scan(&retained); err != nil {
		return err
	}
	if retained {
		return splitEditInvalid("存在未解除的业务归属，未提交")
	}
	for start := 0; start < len(p.links); {
		first := p.links[start]
		end := start + 1
		for end < len(p.links) && p.links[end].Feedback == first.Feedback {
			end++
		}
		if err = investigationAudit(ctx, tx, first.Root, first.Feedback, "feedback_detached", 0, map[string]any{
			"user_ids": slices.Compact(slices.Clone(users[start:end])), "relations": end - start,
			"reason": "手动反馈独立维护，已解除原业务分组和关联绑定",
		}); err != nil {
			return err
		}
		start = end
	}
	return nil
}

// Also covers a release from an older installation that has not yet run
// the backend upgrade. Call before removing the global row.
func detachFeedbackUsers(ctx context.Context, tx *sql.Tx, group int64, ids []int64) error {
	if group <= 0 {
		return splitEditInvalid("请选择手动反馈组")
	}
	if len(ids) == 0 {
		return nil
	}
	var matched int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_dispatch_global_member w
 JOIN v2_dispatch_investigation_group g ON g.id=w.group_id
 WHERE g.id=$1 AND w.user_id=ANY($2::bigint[]) AND g.active AND `+routeFeedbackSQL, group, ids).Scan(&matched); err != nil {
		return err
	}
	if matched != len(ids) {
		return splitEditInvalid("手动反馈名单或分组属性已变化，请重新核对")
	}
	p, err := reviewFeedback(ctx, tx, group, ids, nil)
	if err != nil {
		return err
	}
	return detachFeedback(ctx, tx, p)
}

func upgradeFeedback(ctx context.Context, tx *sql.Tx, p feedbackPlan, at int64) error {
	if len(p.links) == 0 {
		return nil
	}
	before, err := u.LegacyRouteDecisions(ctx, tx, at, p.users, nil)
	if err != nil {
		return err
	}
	if err = detachFeedback(ctx, tx, p); err != nil {
		return err
	}
	// Reject edits from a roster window opened before the change in release
	// semantics. Preserve generation, joined_at and all individual receipts.
	if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1
 WHERE id IN(SELECT group_id FROM v2_dispatch_global_member WHERE user_id=ANY($1::bigint[]))`, p.users); err != nil {
		return err
	}
	after, err := u.LegacyRouteDecisions(ctx, tx, at, p.users, nil)
	if err != nil {
		return err
	}
	if !slices.Equal(before, after) {
		return splitEditInvalid("解除原业务归属会改变手动反馈成员当前的节点或入口，已回滚")
	}
	return nil
}
