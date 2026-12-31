package admin

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	u "forest/go-api/internal/user"
)

// The feedback marker freezes roster admission and promotion. It does not
// disable incident handling. Other fixed or manual groups remain untouched.
const investigationWorkSQL = `((NOT g.manual_only AND g.policy<>'fixed' AND g.kind<>'confirmed') OR ` + routeFeedbackSQL + `)`

func investigationCanProcess(g InvestigationGroup) bool {
	return g.ID > 0 && g.OrdinaryEntry == nil && !investigationSingleManual(g) &&
		(editableFeedbackRoster(g) || (!g.ManualOnly && g.Policy != "fixed"))
}

func feedbackAllocation(g entryGroup) bool {
	return editableFeedbackRoster(InvestigationGroup{
		RouteScope: g.Scope, LifecycleRole: g.Role, Kind: g.Kind,
		ManualOnly: g.Manual, RosterFrozen: g.Frozen, Policy: g.Policy,
	})
}

type FeedbackSplitStatus struct {
	Preview    string                `json:"preview,omitempty"`
	CutoffAt   int64                 `json:"cutoff_at,omitempty"`
	Branches   []FeedbackSplitBranch `json:"branches,omitempty"`
	CanConfirm bool                  `json:"can_confirm"`
	CanTrigger bool                  `json:"can_trigger"`
	Available  int                   `json:"available"`
	Required   int                   `json:"required"`
	Port       int64                 `json:"port"`
	Whole      bool                  `json:"whole,omitempty"`
	Reason     string                `json:"reason"`
}

// Only aggregate counts leave the planning step. The original branch also
// keeps any unselected rows, which are never included in the split counts.
type FeedbackSplitBranch struct {
	Kind     string `json:"kind"`
	Members  int    `json:"members"`
	Original bool   `json:"original"`
}

func feedbackBranches(g InvestigationGroup, ids []int64, pulled, recent map[int64]bool, incomplete bool) []FeedbackSplitBranch {
	if len(ids) == 0 {
		return nil
	}
	if incomplete {
		return []FeedbackSplitBranch{{Kind: "incomplete", Members: len(ids), Original: true}}
	}
	yes, no := investigationPullPartition(ids, pulled)
	recentIDs, earlier := investigationPullPartition(yes, recent)
	mode, parts := investigationPartitions(g, ids, yes, no, recentIDs, earlier)
	primary := feedbackPrimary(parts)
	branches := make([]FeedbackSplitBranch, len(parts))
	for i, p := range parts {
		kind := p.Kind
		if mode == "no_pulls" || mode == "bisected" {
			kind = mode
		} else if len(ids) == 1 {
			kind = "single"
		}
		branches[i] = FeedbackSplitBranch{Kind: kind, Members: len(p.IDs), Original: i == primary}
	}
	return branches
}

// Match the actual monitor, not only a valid monitor ID. Never clone a
// different host's probe bindings or accidentally create unmonitored children.
func feedbackMonitor(ctx context.Context, tx *sql.Tx, g InvestigationGroup) (entryGroup, string, error) {
	groups, err := entryGroups(ctx, tx, []int64{g.ID})
	if err != nil {
		return entryGroup{}, "", err
	}
	v := groups[g.ID]
	if !v.Active || v.Root <= 0 || !feedbackAllocation(v) || v.Host != g.Host || v.Monitor != g.MonitorID || !v.Enabled || v.Port <= 0 {
		return v, "请在备用监控核对并启用本组入口监控", nil
	}
	var bound, eligible bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_dispatch_monitor_probe b
 JOIN v2_dns_probe p ON p.id=b.probe_id AND p.enabled=1 WHERE b.monitor_id=$1),
 EXISTS(SELECT 1 FROM v2_dispatch_investigation_group g WHERE g.id=$2 AND `+routeFeedbackSQL+`)`, v.Monitor, v.ID).Scan(&bound, &eligible)
	if err != nil {
		return v, "", err
	}
	if !eligible {
		return v, "分组范围已变化，请刷新后重试", nil
	}
	if !bound {
		return v, "请在备用监控为本入口绑定已启用的探针", nil
	}
	return v, "", nil
}

func (s *DBService) feedbackSplitStatus(ctx context.Context, tx *sql.Tx, g InvestigationGroup, enabled bool) (*FeedbackSplitStatus, error) {
	st := &FeedbackSplitStatus{}
	switch {
	case !enabled:
		st.Reason = "自动处理总开关已关闭"
	case g.ValidSubscriptionCount == 0:
		st.Reason = "当前没有由本组有效下发的成员"
	case g.OrdinaryEntry != nil:
		st.Reason = "请先核对独立普通入口"
	}
	if st.Reason != "" {
		return st, nil
	}
	held, err := entryHeld(ctx, tx, g.ID)
	if err != nil {
		return nil, err
	}
	if held {
		st.Reason = "维护或故障复核中，暂停细分"
		return st, nil
	}
	v, reason, err := feedbackMonitor(ctx, tx, g)
	if err != nil {
		return nil, err
	}
	st.Port = v.Port
	if reason != "" && (!v.Enabled || v.Port <= 0) {
		st.Reason = reason
		return st, nil
	}
	refs, err := dispatchPoolReferences(ctx, tx)
	if err != nil {
		return nil, err
	}
	choices, err := s.entryPool(ctx, tx, refs, v, 0)
	if err != nil {
		return nil, err
	}
	st.Available = len(choices)
	if reason != "" {
		st.Reason = reason
		if st.Available == 0 {
			st.Reason += fmt.Sprintf("。备用池还缺少检测端口 %d 的健康空闲全站兼容 IP", v.Port)
		}
		return st, nil
	}
	key, probes, fresh, err := investigationProbeConfig(ctx, tx, g.MonitorID)
	if err != nil {
		return nil, err
	}
	for _, p := range probes {
		fresh = fresh && !s.dispatchProbeResetBlocked(p.ProbeID)
	}
	st.CanConfirm = fresh
	evidence, err := resolveManualEvidence(ctx, tx, g, probes, false)
	if err != nil {
		return nil, err
	}
	ids := investigationGroupIDs(InvestigationGroup{UserIDs: g.EffectiveUserIDs})
	pulled, recent, err := investigationPullsBefore(ctx, tx, g, ids, evidence.First)
	if err != nil {
		return nil, err
	}
	if evidence.CutoffSource != "manual_snapshot" {
		st.CutoffAt = evidence.First
	}
	st.Whole = evidence.ReceiptsIncomplete
	st.Branches = feedbackBranches(g, ids, pulled, recent, st.Whole)
	st.Required = len(st.Branches)
	st.CanTrigger = st.Required > 0 && st.Available >= st.Required
	if st.CanTrigger {
		st.Preview = feedbackPreview(g, key, ids, pulled, recent, evidence)
	}
	switch {
	case !st.CanTrigger:
		st.Reason = fmt.Sprintf("检测端口 %d 需要 %d 个健康空闲的全站兼容 IP，当前可用 %d 个", v.Port, st.Required, st.Available)
	case st.Whole:
		st.Reason = "本轮拉取记录不完整，只能整组换址"
	case !fresh:
		st.Reason = "等待探针恢复并上报新数据"
	case g.ReadyAt == 0:
		st.Reason = "等待本轮入口首次确认正常"
	}
	return st, nil
}

// Confirm the same grouping the operator saw. A moving clock alone is not
// a conflict, but a new incident, changed membership or different partition is.
func feedbackPreview(g InvestigationGroup, key string, ids []int64, pulled, recent map[int64]bool, e investigationEvidence) string {
	cutoff := e.First
	if e.CutoffSource == "manual_snapshot" {
		cutoff = 0
	}
	return entryDigest([]any{g.ID, g.Revision, g.Generation, g.Host, g.MonitorID, key, ids, pulled, recent, e.ReceiptsIncomplete, e.CutoffSource, cutoff})
}

// Only visible accounts actually receiving this entrance participate in
// screening. Keep dormant and protected rows on the same group ID. Do not
// mistake a historical selector, fixed multiplier or expired plan for a pull.
func feedbackRecipients(ctx context.Context, tx *sql.Tx, g InvestigationGroup) ([]int64, error) {
	excluded, err := u.AddressExclusions(ctx, tx)
	if err != nil {
		return nil, err
	}
	ids := investigationGroupIDs(g)
	now, _ := addressClock()
	routes, err := u.EntryRoutesForUsers(ctx, tx, now, nil, ids)
	if err != nil {
		return nil, err
	}
	eligible := map[int64]bool{}
	for _, r := range routes {
		if r.Group == g.ID && r.Origin == "*" && r.Host == g.Host && !r.Private && !excluded(r.User) {
			eligible[r.User] = true
		}
	}
	out, _ := investigationPullPartition(ids, eligible)
	return out, nil
}

// Prefer the unpulled branch, then earlier recipients. If a single time
// class is bisected, the first half keeps its existing ID. A later incident
// can partition a child again without losing its manual editor.
func feedbackPrimary(parts []investigationPartition) int {
	first := 0
	for i, p := range parts {
		if p.Kind == "observation" {
			return i
		}
		if p.Kind == "candidate" && parts[first].Kind != "candidate" {
			first = i
		}
	}
	return first
}

// An in-place feedback split keeps exactly one branch on the original
// group. Store only a digest of unselected rows, never expand its public
// screening audit or later overwrite intervening edits during a restore.
func feedbackResidual(rows, selected []entryRelation) string {
	seen := map[entryKey]bool{}
	for _, r := range selected {
		seen[r.entryKey] = true
	}
	var residual []entryRelation
	for _, r := range rows {
		if !seen[r.entryKey] {
			residual = append(residual, r)
		}
	}
	return entryDigest(residual)
}

func sourceMatchesIncident(rows []entryRelation, t entryTrace) bool {
	if t.FeedbackResidual == "" || !feedbackAllocation(t.Group) {
		return entryDigest(rows) == entryDigest(t.After)
	}
	if feedbackResidual(rows, t.After) != t.FeedbackResidual {
		return false
	}
	byKey := map[entryKey]entryRelation{}
	for _, m := range rows {
		byKey[m.entryKey] = m
	}
	for _, m := range t.After {
		if m.Group == t.Group.ID {
			if byKey[m.entryKey] != m {
				return false
			}
		} else if _, ok := byKey[m.entryKey]; ok {
			return false
		}
	}
	return true
}

func feedbackAuditGroup(g InvestigationGroup, ids []int64, pulled map[int64]bool) InvestigationGroup {
	g.ExcludedUserIDs = nil
	g.UserIDs = nil
	g.PulledUserIDs = nil
	for _, id := range ids {
		raw := strconv.FormatInt(id, 10)
		g.UserIDs = append(g.UserIDs, raw)
		if pulled[id] {
			g.PulledUserIDs = append(g.PulledUserIDs, raw)
		}
	}
	g.PulledCount = int64(len(g.PulledUserIDs))
	g.MemberCount = len(ids)
	g.ValidSubscriptionCount = len(ids)
	return g
}

func confirmFeedbackRecipients(ctx context.Context, tx *sql.Tx, g InvestigationGroup, ids []int64, evidence investigationEvidence, pulled, recent map[int64]bool) error {
	if v, reason, err := feedbackMonitor(ctx, tx, g); err != nil {
		return err
	} else if reason != "" || v.Revision != g.Revision || v.Round != g.Generation {
		return splitEditInvalid("反馈分组或监控已变化，请重新核对")
	}
	latest, err := feedbackRecipients(ctx, tx, g)
	if err != nil {
		return err
	}
	if !slices.Equal(latest, ids) {
		return splitEditInvalid("有效反馈成员已变化，请重新核对")
	}
	if evidence.First <= 0 || evidence.First > time.Now().Unix() {
		return splitEditInvalid("故障时间无效，请重新核对")
	}
	ps, rs, err := investigationPullsBefore(ctx, tx, g, ids, evidence.First)
	if err != nil {
		return err
	}
	if !maps.Equal(ps, pulled) || !maps.Equal(rs, recent) {
		return splitEditInvalid("本轮拉取记录已变化，请重新核对")
	}
	if !evidence.ReceiptsIncomplete {
		broken, err := feedbackReceiptsIncomplete(ctx, tx, g)
		if err != nil {
			return err
		}
		if broken {
			return splitEditInvalid("本轮拉取记录不完整，请重新核对")
		}
	}
	return nil
}

func feedbackReceiptsIncomplete(ctx context.Context, tx *sql.Tx, g InvestigationGroup) (bool, error) {
	var failed int64
	err := tx.QueryRowContext(ctx, `SELECT delivery_failure_at FROM v2_dispatch_investigation_health WHERE id=1`).Scan(&failed)
	return max(failed, u.InvestigationDeliveryFailureAt()) >= g.EpochAt, err
}
