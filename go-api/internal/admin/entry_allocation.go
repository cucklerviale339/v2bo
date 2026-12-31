package admin

import (
	"context"
	"database/sql"
	"slices"
	"strconv"

	u "forest/go-api/internal/user"
)

// Entry management edits a single allocation. Monitor availability is evidence
// for health and failover, not an ownership check. Use the same assignment
// projection as the editor inside one snapshot, even when a monitor is missing.
func (s *DBService) GetInvestigationAllocation(ctx context.Context, id int64) (InvestigationView, error) {
	out := InvestigationView{Groups: []InvestigationGroup{}, Events: []InvestigationEvent{}, Page: 1}
	if id <= 0 {
		return out, splitEditInvalid("分配编号无效")
	}
	if err := s.ensureInvestigation(ctx); err != nil {
		return out, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err = requireLegacyDispatch(ctx, tx); err != nil {
		return out, err
	}
	if out.Settings, err = readInvestigationSettings(ctx, tx, false); err != nil {
		return out, err
	}
	groups, err := readInvestigationGroupsWhere(ctx, tx, "g.active AND g.id=$1", id)
	if err != nil || len(groups) == 0 {
		return out, err
	}
	members, err := u.InvestigationMembersForGroup(ctx, tx, id)
	if err != nil {
		return out, err
	}
	excluded, err := u.AddressExclusions(ctx, tx)
	if err != nil {
		return out, err
	}
	g := &groups[0]
	// A manual feedback roster can include protected members. Never hand their
	// IDs to the ordinary editor. Merge them back at save under the write lock.
	visible, _ := splitEntryRoster(g.UserIDs, excluded)
	g.UserIDs = visible
	g.ConfirmationProof = nil
	out.Groups = projectInvestigationGroups(groups, members, true)
	if len(out.Groups) == 0 {
		out.ReadOnlyReason = "分配仍启用，但当前没有可编辑的下发成员。已有归属保留，当前下发以分配详情为准。"
		return out, nil
	}
	at, _ := addressClock()
	if _, err = loadInvestigationMemberCounts(ctx, tx, out.Groups, at); err != nil {
		return out, err
	}
	if editableFeedbackRoster(out.Groups[0]) {
		out.Groups[0].FeedbackSplit, err = s.feedbackSplitStatus(ctx, tx, out.Groups[0], out.Settings.Enabled)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func splitEntryRoster(ids []string, excluded func(int64) bool) ([]string, []string) {
	visible, protected := make([]string, 0, len(ids)), []string{}
	for _, raw := range ids {
		uid, _ := strconv.ParseInt(raw, 10, 64)
		if excluded(uid) {
			protected = append(protected, raw)
		} else {
			visible = append(visible, raw)
		}
	}
	return visible, protected
}

// VisibleBefore is an optimistic check, never a way to claim an excluded
// member. Older clients using the original full-roster API are unchanged.
func checkEntryRoster(ctx context.Context, tx *sql.Tx, g InvestigationGroup, v *InvestigationEdit) error {
	if v.VisibleBefore == nil {
		return nil
	}
	excluded, err := u.AddressExclusions(ctx, tx)
	if err != nil {
		return err
	}
	visible, protected := splitEntryRoster(g.UserIDs, excluded)
	old := slices.Clone(*v.VisibleBefore)
	slices.Sort(old)
	slices.Sort(visible)
	if !slices.Equal(old, visible) {
		return splitEditInvalid("可编辑名单已变化，请重新核对成员差异")
	}
	if v.UserIDs == nil {
		return nil
	}
	for _, raw := range *v.UserIDs {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 || excluded(id) {
			return splitEditInvalid("包含不在当前可编辑范围内的用户，请刷新名单")
		}
	}
	// For non-manual groups g.UserIDs is already projected. Keep any
	// remaining protected assignments in both cases.
	if len(protected) > 0 {
		merged := append(slices.Clone(*v.UserIDs), protected...)
		v.UserIDs = &merged
	}
	return nil
}
