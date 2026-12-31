package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	usersvc "forest/go-api/internal/user"
)

type investigationMemberEdit struct {
	Changed        bool
	Added, Removed []int64
	ExpectedHosts  map[int64]map[string]bool
}

func editableFeedbackRoster(g InvestigationGroup) bool {
	return g.RouteScope == "global" && g.LifecycleRole == "ordinary" && g.Kind != "confirmed" &&
		g.ManualOnly && g.RosterFrozen && g.Policy == "fixed"
}

// Edits transfer only existing, effective business assignments. They cannot
// turn a partial-node assignment into an all-node override. Removing a member
// releases this group's assignments back to the original business selectors.
func editInvestigationMembers(ctx context.Context, tx *sql.Tx, g InvestigationGroup, v *InvestigationEdit) (investigationMemberEdit, error) {
	out := investigationMemberEdit{}
	feedback := editableFeedbackRoster(g)
	if v.UserIDs == nil && (!feedback || v.Host == g.Host) {
		return out, nil
	}
	if !feedback && (g.RouteScope != "business" || (g.LifecycleRole != "stable" && g.LifecycleRole != "whitelist")) {
		return out, splitEditInvalid("此分组不支持编辑成员")
	}
	requested := g.UserIDs
	if v.UserIDs != nil {
		requested = *v.UserIDs
	}
	if len(requested) > 20000 || (!feedback && len(requested) == 0) {
		if feedback {
			return out, splitEditInvalid("最多可选择20000名成员")
		}
		return out, splitEditInvalid("请填写1至20000个具体用户ID，至少保留一名成员")
	}
	wanted := map[int64]bool{}
	ids := []int64{}
	for _, raw := range requested {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id < 1 {
			return out, splitEditInvalid("成员必须是具体用户ID，不支持ID范围")
		}
		if !wanted[id] {
			wanted[id] = true
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	normalized := make([]string, len(ids))
	for i, id := range ids {
		normalized[i] = strconv.FormatInt(id, 10)
	}
	if v.UserIDs != nil {
		v.UserIDs = &normalized
	}
	if g.Kind == "confirmed" {
		v.ManualOnly = true
	}
	rawIDs, _ := json.Marshal(ids)
	// Keep account deletion from racing the projection and the final commit.
	rows, err := tx.QueryContext(ctx, `SELECT id FROM v2_user WHERE id IN(SELECT value::bigint FROM jsonb_array_elements_text($1::jsonb)) ORDER BY id FOR KEY SHARE`, string(rawIDs))
	if err != nil {
		return out, err
	}
	count := 0
	for rows.Next() {
		count++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if count != len(ids) {
		return out, splitEditInvalid("成员中有不存在或已删除的用户")
	}
	if feedback {
		return editFeedbackRoster(ctx, tx, g, v.Host, ids, wanted)
	}
	existing := map[int64]bool{}
	for _, id := range investigationGroupIDs(g) {
		existing[id] = true
		if !wanted[id] {
			out.Removed = append(out.Removed, id)
		}
	}
	added := map[int64]bool{}
	for _, id := range ids {
		if !existing[id] {
			added[id] = true
			out.Added = append(out.Added, id)
		}
	}
	// A visible roster is a projection. Only remove the differences against
	// that projection and leave dormant, unrelated origin rows untouched.
	out.Changed = len(out.Added)+len(out.Removed) > 0
	if !out.Changed && v.Host == g.Host {
		return out, nil
	}
	// Re-evaluate every business of each retained, added or removed member.
	// The complete before/after catalogs still verify users outside this set.
	base, err := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, tx)
	if err != nil {
		return out, err
	}
	checked := append(append([]int64(nil), ids...), out.Removed...)
	assignments, err := usersvc.LoadInvestigationAssignmentsForUsers(ctx, tx, checked)
	if err != nil {
		return out, err
	}
	baseByHost := map[string]usersvc.DispatchEntry{}
	for _, entry := range base {
		baseByHost[entry.Host] = entry
	}
	type transfer struct {
		RootID int64  `json:"root_id"`
		Origin string `json:"origin_host"`
		UserID int64  `json:"user_id"`
		Source int64  `json:"group_id"`
	}
	transfers := []transfer{}
	found := map[int64]bool{}
	removed := make(map[int64]bool, len(out.Removed))
	for _, id := range out.Removed {
		removed[id] = true
	}
	var detach []transfer
	sources := map[int64]map[int64]bool{}
	expectedAssignments := []usersvc.InvestigationAssignment{}
	for _, a := range assignments {
		if added[a.UserID] {
			if a.OriginHost == "*" {
				return out, splitEditInvalid(fmt.Sprintf("用户%d仍由旧全站分组管理，请先退出全站管理", a.UserID))
			}
			if baseByHost[a.OriginHost].OwnsMembership(a) {
				if found[a.UserID] {
					return out, splitEditInvalid("新增成员同时命中多个来源，请先核对具体业务关系")
				}
				found[a.UserID] = true
				if a.GroupID != g.ID {
					transfers = append(transfers, transfer{a.RootID, a.OriginHost, a.UserID, a.GroupID})
					if sources[a.GroupID] == nil {
						sources[a.GroupID] = map[int64]bool{}
					}
					sources[a.GroupID][a.UserID] = true
				}
				a.GroupID, a.Host = g.ID, v.Host
			}
		}
		if a.GroupID == g.ID {
			if removed[a.UserID] && baseByHost[a.OriginHost].OwnsMembership(a) {
				if found[a.UserID] {
					return out, splitEditInvalid("移出成员同时命中多个来源，请先核对具体业务关系")
				}
				found[a.UserID] = true
				detach = append(detach, transfer{a.RootID, a.OriginHost, a.UserID, a.GroupID})
				continue
			}
			a.Host = v.Host
		}
		expectedAssignments = append(expectedAssignments, a)
	}
	for _, id := range out.Added {
		if !found[id] {
			return out, splitEditInvalid(fmt.Sprintf("用户%d没有当前有效的入口分组，请先纳入入口监控", id))
		}
	}
	// Calculate each changed user's complete host set, including their unrelated
	// nodes. A catalog-level move from a single old IP would lose that distinction.
	out.ExpectedHosts = map[int64]map[string]bool{}
	for id := range existing {
		out.ExpectedHosts[id] = map[string]bool{}
	}
	for id := range wanted {
		out.ExpectedHosts[id] = map[string]bool{}
	}
	projectInvestigationMemberHosts(base, expectedAssignments, out.ExpectedHosts)
	// Reset only entrants' personal clocks. Existing members keep their earned
	// days; a returning member cannot reuse a receipt from a previous admission.
	if len(detach) != len(removed) {
		return out, splitEditInvalid("待移出成员的来源已变化，请刷新后重试")
	}
	if len(detach) > 0 {
		raw, _ := json.Marshal(detach)
		if err = releaseScopedMembers(ctx, tx, string(raw)); err != nil {
			return out, err
		}
		if v.StopAdmission {
			actor, _ := ctx.Value(addressActor{}).(int64)
			if _, err = tx.ExecContext(ctx, `INSERT INTO v2_entry_exit(root_id,origin_host,user_id,actor,at)
		SELECT root_id,origin_host,user_id,$2,$3 FROM jsonb_to_recordset($1::jsonb) x(root_id bigint,origin_host text,user_id bigint)
		ON CONFLICT(root_id,origin_host,user_id) DO UPDATE SET actor=EXCLUDED.actor,at=EXCLUDED.at`, string(raw), actor, time.Now().Unix()); err != nil {
				return out, err
			}
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM v2_dispatch_stability_receipt d USING jsonb_to_recordset($1::jsonb) x(origin_host text,user_id bigint) WHERE d.origin_host=x.origin_host AND d.user_id=x.user_id`, string(raw)); err != nil {
			return out, err
		}
		result, e := tx.ExecContext(ctx, `DELETE FROM v2_dispatch_investigation_member m USING jsonb_to_recordset($1::jsonb) x(root_id bigint,origin_host text,user_id bigint,group_id bigint) WHERE (m.root_id,m.origin_host,m.user_id,m.group_id)=(x.root_id,x.origin_host,x.user_id,x.group_id)`, string(raw))
		if e != nil {
			return out, e
		}
		if n, e := result.RowsAffected(); e != nil || n != int64(len(detach)) {
			return out, splitEditInvalid("移出成员的关系已变化，未提交")
		}
	}
	if len(transfers) > 0 {
		raw, _ := json.Marshal(transfers)
		if _, err = tx.ExecContext(ctx, `DELETE FROM v2_dispatch_stability_receipt d USING jsonb_to_recordset($1::jsonb) x(root_id bigint,origin_host text,user_id bigint,group_id bigint) WHERE d.origin_host=x.origin_host AND d.user_id=x.user_id`, string(raw)); err != nil {
			return out, err
		}
		result, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_member m SET group_id=$2 FROM jsonb_to_recordset($1::jsonb) x(root_id bigint,origin_host text,user_id bigint,group_id bigint) WHERE m.root_id=x.root_id AND m.origin_host=x.origin_host AND m.user_id=x.user_id AND m.group_id=x.group_id`, string(raw), g.ID)
		if e != nil {
			return out, e
		}
		if n, e := result.RowsAffected(); e != nil || n != int64(len(transfers)) {
			return out, splitEditInvalid("成员下发关系已变化，请刷新后重试")
		}
	}
	for source, sourceMembers := range sources {
		if err = requireEntryEditable(ctx, tx, source); err != nil {
			return out, err
		}
		var sourceRoot int64
		if err = tx.QueryRowContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1 RETURNING root_id`, source).Scan(&sourceRoot); err != nil {
			return out, err
		}
		sourceIDs := []int64{}
		for id := range sourceMembers {
			sourceIDs = append(sourceIDs, id)
		}
		sort.Slice(sourceIDs, func(i, j int) bool { return sourceIDs[i] < sourceIDs[j] })
		if err = investigationAudit(ctx, tx, sourceRoot, source, "members_moved", 0, map[string]any{"target_group_id": g.ID, "user_ids": sourceIDs}); err != nil {
			return out, err
		}
	}
	return out, nil
}

func editFeedbackRoster(ctx context.Context, tx *sql.Tx, g InvestigationGroup, host string, ids []int64, wanted map[int64]bool) (investigationMemberEdit, error) {
	out := investigationMemberEdit{ExpectedHosts: map[int64]map[string]bool{}}
	existing := map[int64]bool{}
	for _, id := range investigationGroupIDs(g) {
		existing[id] = true
		if !wanted[id] {
			out.Removed = append(out.Removed, id)
			out.ExpectedHosts[id] = map[string]bool{}
		}
	}
	for _, id := range ids {
		if !existing[id] {
			out.Added = append(out.Added, id)
		}
		if !existing[id] || host != g.Host {
			out.ExpectedHosts[id] = map[string]bool{}
		}
	}
	out.Changed = len(out.Added)+len(out.Removed) > 0
	if !out.Changed && host == g.Host {
		return out, nil
	}

	now := time.Now().Unix()
	if len(out.Added) > 0 {
		added, _ := json.Marshal(out.Added)
		if e := requireNoBusinessHold(ctx, tx, string(added)); e != nil {
			return out, e
		}
		var userID, groupID int64
		err := tx.QueryRowContext(ctx, `SELECT user_id,group_id FROM v2_dispatch_global_member
			WHERE user_id IN(SELECT value::bigint FROM jsonb_array_elements_text($1::jsonb)) ORDER BY user_id LIMIT 1`, string(added)).Scan(&userID, &groupID)
		if err == nil {
			return out, splitEditInvalid(fmt.Sprintf("用户%d已在全站分组 #%d，请先移出原分组", userID, groupID))
		}
		if err != sql.ErrNoRows {
			return out, err
		}
		// Receipts have second precision. On a same-round re-entry start at
		// the next full second, so a receipt from just before removal cannot
		// be attributed to the new admission. First admissions are immediate.
		if _, err = tx.ExecContext(ctx, `INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at)
			SELECT value::bigint,$2::bigint,$3::bigint + CASE WHEN EXISTS(
 SELECT 1 FROM v2_dispatch_investigation_delivery d WHERE d.group_id=$2 AND d.generation=$4 AND d.user_id=value::bigint
 ) THEN 1 ELSE 0 END FROM jsonb_array_elements_text($1::jsonb)`, string(added), g.ID, now, g.Generation); err != nil {
			return out, err
		}
	}
	// The old global row must still exist when releasing a pre-upgrade member.
	changed := append(append([]int64(nil), out.Added...), out.Removed...)
	if err := detachFeedbackUsers(ctx, tx, g.ID, changed); err != nil {
		return out, err
	}
	if len(out.Removed) > 0 {
		if err := removeGlobalMembers(ctx, tx, g.ID, out.Removed); err != nil {
			return out, err
		}
	}

	base, err := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, tx)
	if err != nil {
		return out, err
	}
	checked := make([]int64, 0, len(out.ExpectedHosts))
	for id := range out.ExpectedHosts {
		checked = append(checked, id)
	}
	assignments, err := usersvc.LoadInvestigationAssignmentsForUsers(ctx, tx, checked)
	if err != nil {
		return out, err
	}
	for i := range assignments {
		if assignments[i].GroupID == g.ID {
			assignments[i].Host = host
		}
	}
	projectInvestigationMemberHosts(base, assignments, out.ExpectedHosts)
	return out, nil
}

func projectInvestigationMemberHosts(base []usersvc.DispatchEntry, assignments []usersvc.InvestigationAssignment, expected map[int64]map[string]bool) {
	byUser := map[int64][]usersvc.InvestigationAssignment{}
	for _, a := range assignments {
		byUser[a.UserID] = append(byUser[a.UserID], a)
	}
	for id, hosts := range expected {
		for _, entry := range base {
			entry.AddMemberDestinations(id, byUser[id], hosts)
		}
	}
}

func verifyInvestigationMemberEdit(before, after []usersvc.DispatchEntry, expected map[int64]map[string]bool) error {
	masks := make([]splitEditSpan, 0, len(expected))
	for id, hosts := range expected {
		masks = append(masks, splitEditSpan{id, id})
		got := map[string]bool{}
		for _, entry := range after {
			if usersvc.DispatchEntryContains(entry, id) {
				got[entry.Host] = true
			}
		}
		if !reflect.DeepEqual(hosts, got) {
			return splitEditInvalid("成员实际下发与预期不一致，已回滚")
		}
	}
	if !reflect.DeepEqual(splitScopesOutside(before, masks), splitScopesOutside(after, masks)) {
		return splitEditInvalid("修改影响了其他用户的下发，已回滚")
	}
	return nil
}
