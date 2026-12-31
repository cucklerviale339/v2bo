package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"forest/go-api/internal/platform/addrutil"
	"forest/go-api/internal/platform/postgres"
	usersvc "forest/go-api/internal/user"
)

type InvestigationSettings struct {
	Enabled                  bool   `json:"enabled"`
	LifecycleEnabled         bool   `json:"lifecycle_enabled"`
	PromotionPaused          *bool  `json:"promotion_paused"`
	PromotionObservationOnly *bool  `json:"promotion_observation_only"`
	LifecycleStartedAt       int64  `json:"lifecycle_started_at"`
	Scope                    string `json:"scope"`
	Revision                 int64  `json:"revision"`
	ArmedAt                  int64  `json:"armed_at"`
	EntryWindowMinutes       int64  `json:"entry_window_minutes"`
	GlobalWindowMinutes      int64  `json:"global_window_minutes"`
	GlobalMax                int64  `json:"global_max"`
}
type InvestigationGroup struct {
	FeedbackSplit            *FeedbackSplitStatus        `json:"feedback_split,omitempty"`
	ManualRosterUserIDs      *[]string                   `json:"manual_roster_user_ids,omitempty"`
	ID                       int64                       `json:"id"`
	RootID                   int64                       `json:"root_id"`
	ParentID                 int64                       `json:"parent_id"`
	LegacyRootID             int64                       `json:"legacy_root_id"`
	Name                     string                      `json:"name"`
	Kind                     string                      `json:"kind"`
	Host                     string                      `json:"host"`
	OrdinaryEntry            *InvestigationOrdinaryEntry `json:"ordinary_entry,omitempty"`
	MonitorID                int64                       `json:"monitor_id"`
	Active                   bool                        `json:"active"`
	ManualOnly               bool                        `json:"manual_only"`
	Revision                 int64                       `json:"revision"`
	Generation               int64                       `json:"generation"`
	EpochAt                  int64                       `json:"epoch_at"`
	ReadyAt                  int64                       `json:"ready_at"`
	ConfirmedAt              int64                       `json:"confirmed_at"`
	ConfigKey                string                      `json:"-"`
	Reason                   string                      `json:"reason"`
	NoPullCount              int64                       `json:"no_pull_count"`
	UserIDs                  []string                    `json:"user_ids"`
	ExcludedUserIDs          []string                    `json:"excluded_user_ids,omitempty"`
	RouteScope               string                      `json:"route_scope"`
	LifecycleRole            string                      `json:"lifecycle_role"`
	Policy                   string                      `json:"policy"`
	NormalSince              int64                       `json:"normal_since"`
	NormalObservedAt         int64                       `json:"normal_observed_at"`
	MemberCount              int                         `json:"member_count"`
	EffectiveUserIDs         []string                    `json:"effective_user_ids,omitempty"`
	ValidSubscriptionCount   int                         `json:"valid_subscription_count"`
	PulledCount              int64                       `json:"pulled_count"`
	PulledUserIDs            []string                    `json:"-"`
	RosterFrozen             bool                        `json:"roster_frozen"`
	NormalCheckpoints        json.RawMessage             `json:"-"`
	NormalHistoryImported    bool                        `json:"-"`
	ObservationRepairPending bool                        `json:"observation_repair_pending"`
	PromotionBlockedCount    int64                       `json:"promotion_blocked_count"`
	PromotionBlockedUserIDs  []string                    `json:"-"`
	PromotionHoldCount       int64                       `json:"promotion_hold_count"`
	PromotionHoldUserIDs     []string                    `json:"-"`
	ConfirmationProof        json.RawMessage             `json:"confirmation_proof"`
}

// Only an evidenced confirmed group is locked. A one-person partition still
// needs a new healthy round; group size alone never disables automation.
func investigationSingleManual(g InvestigationGroup) bool {
	return len(g.UserIDs) == 0 || g.Kind == "confirmed"
}

type InvestigationEvent struct {
	ID             int64           `json:"id"`
	RootID         int64           `json:"root_id"`
	GroupID        int64           `json:"group_id"`
	Kind           string          `json:"kind"`
	FirstFailureAt int64           `json:"first_failure_at"`
	CreatedAt      int64           `json:"created_at"`
	Payload        json.RawMessage `json:"payload"`
}
type InvestigationView struct {
	ReadOnlyReason             string                             `json:"read_only_reason,omitempty"`
	ActiveGroupCount           int                                `json:"active_group_count,omitempty"`
	Settings                   InvestigationSettings              `json:"settings"`
	Groups                     []InvestigationGroup               `json:"groups"`
	SiteValidSubscriptionCount int                                `json:"site_valid_subscription_count"`
	Events                     []InvestigationEvent               `json:"events"`
	Total                      int64                              `json:"total"`
	Page                       int64                              `json:"page"`
	WorkerError                string                             `json:"worker_error,omitempty"`
	RiskHistoryIssue           *postgres.DispatchRiskHistoryIssue `json:"risk_history_issue,omitempty"`
}

func (s *DBService) ensureInvestigation(ctx context.Context) error {
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return err
	}
	if err := s.ensureDispatchMonitorSchema(ctx); err != nil {
		return err
	}
	if err := s.ensureDispatchHistorySchema(ctx); err != nil {
		return err
	}
	if routed, err := routeLifecycleActive(ctx, s.db); err != nil || routed {
		return err
	}
	if err := s.ensureDispatchAutoSplitSchema(ctx); err != nil {
		return err
	}
	if err := s.excludeDeletedInvestigations(ctx); err != nil {
		return err
	}
	return s.migrateInvestigationNames(ctx)
}

// Naming is local to this module; member IDs are displayed separately.
func investigationGroupName(kind string) string {
	if kind == "confirmed" {
		return "实锤内鬼"
	}
	if kind == "observation" {
		return "观察"
	}
	if kind == "recent" {
		return "120分钟"
	}
	return "卧底"
}

var investigationLegacyRangeName = regexp.MustCompile(`^(卧底|观察) [0-9]+(-[0-9]+)?(, [0-9]+(-[0-9]+)?)*$`)

func (s *DBService) migrateInvestigationNames(ctx context.Context) error {
	s.investigationNameMu.Lock()
	defer s.investigationNameMu.Unlock()
	if s.investigationNamesMigrated {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7642309023)`); err != nil {
		return err
	}
	if routed, err := routeLifecycleActive(ctx, tx); err != nil || routed {
		return err
	}
	groups, err := readInvestigationGroups(ctx, tx, true)
	if err != nil {
		return err
	}
	for _, g := range groups {
		old := strings.TrimSuffix(g.Name, " · 无人拉取")
		if old != "候选组" && old != "观察" && !strings.HasPrefix(old, "候选组 · ") && !investigationLegacyRangeName.MatchString(old) {
			continue
		}
		name := investigationGroupName(g.Kind)
		if g.NoPullCount > 0 {
			name += " · 无人拉取"
		}
		if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET name=$2,revision=revision+1 WHERE id=$1 AND name<>$2`, g.ID, name); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.investigationNamesMigrated = true
	return nil
}
func readInvestigationSettings(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, lock bool) (InvestigationSettings, error) {
	var v InvestigationSettings
	query := `SELECT enabled,scope,revision,armed_at,entry_window_minutes,global_window_minutes,global_max,
lifecycle_enabled,lifecycle_started_at,promotion_paused,promotion_observation_only FROM v2_dispatch_investigation_settings WHERE id=1`
	if lock {
		query += ` FOR UPDATE`
	}
	err := q.QueryRowContext(ctx, query).Scan(&v.Enabled, &v.Scope, &v.Revision, &v.ArmedAt, &v.EntryWindowMinutes, &v.GlobalWindowMinutes, &v.GlobalMax,
		&v.LifecycleEnabled, &v.LifecycleStartedAt, &v.PromotionPaused, &v.PromotionObservationOnly)
	return v, err
}
func readInvestigationGroups(ctx context.Context, q dispatchQueryer, active bool) ([]InvestigationGroup, error) {
	return readInvestigationGroupsWhere(ctx, q, `NOT $1 OR g.active`, active)
}

// Aggregate the roster once. A correlated aggregate scans the entire account
// table again for every group on installations with larger rosters.
func readInvestigationGroupsWhere(ctx context.Context, q dispatchQueryer, predicate string, args ...any) ([]InvestigationGroup, error) {
	rows, err := q.QueryContext(ctx, `WITH selected AS MATERIALIZED (SELECT g.* FROM v2_dispatch_investigation_group g WHERE `+predicate+`), roster AS (
SELECT m.group_id,jsonb_agg(m.user_id::text ORDER BY m.user_id) AS ids
FROM selected g JOIN (SELECT m.group_id,m.user_id FROM v2_dispatch_investigation_member m JOIN selected sg ON sg.id=m.group_id AND sg.route_scope='business'
UNION SELECT w.group_id,w.user_id FROM v2_dispatch_global_member w) m ON m.group_id=g.id JOIN v2_user u ON u.id=m.user_id GROUP BY m.group_id)
SELECT g.id,g.root_id,g.parent_id,g.legacy_root_id,g.name,g.kind,COALESCE(NULLIF(g.temporary_host,''),g.host),COALESCE(NULLIF(g.temporary_monitor_id,0),g.monitor_id),g.active,g.manual_only,g.revision,g.generation,g.epoch_at,g.ready_at,g.config_key,g.reason,g.no_pull_count,COALESCE(c.confirmed_at,0),COALESCE(r.ids,'[]'::jsonb),g.route_scope,g.lifecycle_role,g.policy,g.normal_since,g.normal_checkpoints,
(SELECT COALESCE(jsonb_agg(DISTINCT d.user_id::text),'[]'::jsonb) FROM v2_dispatch_investigation_delivery d JOIN v2_user u ON u.id=d.user_id
 WHERE d.group_id=g.id AND d.generation=g.generation AND
 (g.route_scope<>'global' OR EXISTS(SELECT 1 FROM v2_dispatch_global_member w WHERE w.user_id=d.user_id AND w.group_id=g.id
 AND (d.delivered_at>=w.joined_at OR EXISTS(SELECT 1 FROM v2_dispatch_investigation_delivery_recent r
 WHERE r.group_id=g.id AND r.generation=g.generation AND r.user_id=w.user_id AND r.delivered_at>=w.joined_at))))),
g.roster_frozen,g.normal_history_imported,g.observation_repair_pending,g.confirmation_proof,
(SELECT COALESCE(jsonb_agg(DISTINCT m.user_id::text),'[]') FROM v2_dispatch_investigation_member m WHERE m.group_id=g.id AND `+investigationRiskBlocked+`),
(SELECT COALESCE(jsonb_agg(DISTINCT m.user_id::text),'[]') FROM v2_dispatch_investigation_member m WHERE m.group_id=g.id AND `+investigationPromotionHold+`),g.ordinary_host,g.ordinary_address_group_id,g.ordinary_entry_revision
FROM selected g LEFT JOIN roster r ON r.group_id=g.id LEFT JOIN v2_dispatch_investigation_confirmation c ON c.group_id=g.id AND c.generation=g.generation ORDER BY g.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InvestigationGroup{}
	for rows.Next() {
		var g InvestigationGroup
		var ids []byte
		var pulls []byte
		var blocked []byte
		var held []byte
		var ordinary InvestigationOrdinaryEntry
		if err = rows.Scan(&g.ID, &g.RootID, &g.ParentID, &g.LegacyRootID, &g.Name, &g.Kind, &g.Host, &g.MonitorID, &g.Active, &g.ManualOnly, &g.Revision, &g.Generation, &g.EpochAt, &g.ReadyAt, &g.ConfigKey, &g.Reason, &g.NoPullCount, &g.ConfirmedAt, &ids, &g.RouteScope, &g.LifecycleRole, &g.Policy, &g.NormalSince, &g.NormalCheckpoints, &pulls, &g.RosterFrozen, &g.NormalHistoryImported, &g.ObservationRepairPending, &g.ConfirmationProof, &blocked, &held, &ordinary.Host, &ordinary.AddressGroupID, &ordinary.revision); err != nil {
			return nil, err
		}
		if ordinary.Host != "" && ordinary.AddressGroupID > 0 {
			g.OrdinaryEntry = &ordinary
		}
		if err = json.Unmarshal(ids, &g.UserIDs); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(pulls, &g.PulledUserIDs); err != nil {
			return nil, err
		}
		g.PulledCount = int64(len(g.PulledUserIDs))
		if err = json.Unmarshal(blocked, &g.PromotionBlockedUserIDs); err != nil {
			return nil, err
		}
		g.PromotionBlockedCount = int64(len(g.PromotionBlockedUserIDs))
		if err = json.Unmarshal(held, &g.PromotionHoldUserIDs); err != nil {
			return nil, err
		}
		g.PromotionHoldCount = int64(len(g.PromotionHoldUserIDs))
		checkpoints := map[int64]normalCheckpoint{}
		if err = json.Unmarshal(g.NormalCheckpoints, &checkpoints); err != nil {
			return nil, err
		}
		for _, cp := range checkpoints {
			if g.NormalObservedAt == 0 || cp.ReportedAt < g.NormalObservedAt {
				g.NormalObservedAt = cp.ReportedAt
			}
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
func (s *DBService) GetInvestigation(ctx context.Context, page int64) (InvestigationView, error) {
	return s.GetInvestigationCategory(ctx, page, "all")
}

func (s *DBService) GetInvestigationCategory(ctx context.Context, page int64, category string) (InvestigationView, error) {
	return s.readInvestigationView(ctx, page, category, false)
}

func (s *DBService) GetEntryHistory(ctx context.Context, page int64, category string) (InvestigationView, error) {
	return s.readInvestigationView(ctx, page, category, true)
}

func (s *DBService) readInvestigationView(ctx context.Context, page int64, category string, compact bool) (InvestigationView, error) {
	out := InvestigationView{Groups: []InvestigationGroup{}, Events: []InvestigationEvent{}, Page: page}
	if page < 1 || page > 100000 {
		return out, splitEditInvalid("页码无效")
	}
	if category != "all" && category != "screening" && category != "lifecycle" && category != "management" {
		return out, splitEditInvalid("历史分类无效")
	}
	if err := s.ensureInvestigation(ctx); err != nil {
		return out, err
	}
	if err := s.guardLegacyRoute(ctx); err != nil {
		return out, err
	}
	var err error
	var q interface {
		dispatchQueryer
		QueryRowContext(context.Context, string, ...any) *sql.Row
	} = s.db
	var excluded func(int64) bool
	if compact {
		tx, e := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		if err = requireLegacyDispatch(ctx, tx); err != nil {
			return out, err
		}
		q = tx
		if excluded, err = entryHistorySummary(ctx, tx, &out); err != nil {
			return out, err
		}
	}
	out.Settings, err = readInvestigationSettings(ctx, q, false)
	if err != nil {
		return out, err
	}
	out.RiskHistoryIssue, err = postgres.ReadDispatchRiskHistoryIssue(ctx, q)
	if err != nil {
		return out, err
	}
	if !compact {
		out.Groups, err = readInvestigationGroups(ctx, s.db, true)
		if err != nil {
			return out, err
		}
		_, members, err := usersvc.DispatchEntriesWithInvestigationMembersFrom(ctx, s.db)
		if err != nil {
			return out, err
		}
		out.Groups = projectInvestigationGroups(out.Groups, members, true)
		asOf, _ := addressClock()
		if out.SiteValidSubscriptionCount, err = loadInvestigationMemberCounts(ctx, s.db, out.Groups, asOf); err != nil {
			return out, err
		}
	}
	// Audit remains visible after a monitor is retired or replaced.
	visibleEvents := ` FROM v2_dispatch_investigation_event e WHERE TRUE`
	const lifecycleEvents = `(e.kind IN('stable_promoted','whitelist_promoted','whitelist_failed_over','whitelist_bisected','whitelist_returned','observation_imported','stage_corrected') OR (e.kind IN('recovered','no_pulls','filtered','bisected','branch_fault') AND COALESCE(e.payload->'before'->>'lifecycle_role','') IN('stable','whitelist','review')))`
	const screeningEvents = `(e.kind IN('filtered','bisected','no_pulls','branch_fault','recovered','observation_corrected','observation_repaired','confirmation_corrected') AND NOT ` + lifecycleEvents + `)`
	switch category {
	case "screening":
		visibleEvents += ` AND ` + screeningEvents
	case "lifecycle":
		visibleEvents += ` AND ` + lifecycleEvents
	case "management":
		visibleEvents += ` AND NOT ` + lifecycleEvents + ` AND NOT ` + screeningEvents
	}
	if err = q.QueryRowContext(ctx, `SELECT count(*)`+visibleEvents).Scan(&out.Total); err != nil {
		return out, err
	}
	if compact {
		last := (out.Total + 19) / 20
		if last < 1 {
			last = 1
		}
		if page > last {
			page = last
			out.Page = page
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT e.id,e.root_id,e.group_id,e.kind,e.first_failure_at,e.created_at,e.payload`+visibleEvents+` ORDER BY e.id DESC LIMIT 20 OFFSET $1`, (page-1)*20)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var e InvestigationEvent
		if err = rows.Scan(&e.ID, &e.RootID, &e.GroupID, &e.Kind, &e.FirstFailureAt, &e.CreatedAt, &e.Payload); err != nil {
			return out, err
		}
		if compact {
			e.Payload = entryHistoryPayload(e.Payload, excluded)
		}
		out.Events = append(out.Events, e)
	}
	s.dispatchAutoSplitMu.Lock()
	out.WorkerError = s.investigationLastError
	s.dispatchAutoSplitMu.Unlock()
	return out, rows.Err()
}

func loadInvestigationMemberCounts(ctx context.Context, q dispatchQueryer, groups []InvestigationGroup, now int64) (int, error) {
	type roster struct {
		GroupID          int64    `json:"group_id"`
		Generation       int64    `json:"generation"`
		UserIDs          []string `json:"user_ids"`
		OrdinaryRevision int64    `json:"ordinary_revision"`
	}
	input := make([]roster, 0, len(groups))
	for i := range groups {
		g := &groups[i]
		g.MemberCount = len(g.UserIDs) + len(g.ExcludedUserIDs)
		entry := roster{GroupID: g.ID, Generation: g.Generation, UserIDs: g.UserIDs}
		if g.OrdinaryEntry != nil {
			entry.OrdinaryRevision = g.OrdinaryEntry.revision
			g.PulledCount = 0
		}
		input = append(input, entry)
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return 0, err
	}
	var siteValid int
	var recipients map[int64]map[int64]bool
	if len(groups) == 1 {
		siteValid, recipients, err = usersvc.InvestigationRosterCounts(ctx, q, now, investigationGroupIDs(groups[0]))
	} else {
		siteValid, recipients, err = usersvc.InvestigationSubscriptionCounts(ctx, q, now)
	}
	if err != nil {
		return 0, fmt.Errorf("count investigation subscriptions: %w", err)
	}
	for i := range groups {
		group := &groups[i]
		group.ValidSubscriptionCount = 0
		group.EffectiveUserIDs = nil
		var feedbackPulls map[string]bool
		if editableFeedbackRoster(*group) {
			feedbackPulls = make(map[string]bool, len(group.PulledUserIDs))
			for _, id := range group.PulledUserIDs {
				feedbackPulls[id] = true
			}
			group.PulledCount = 0
		}
		for _, rawID := range group.UserIDs {
			id, _ := strconv.ParseInt(rawID, 10, 64)
			if recipients[group.ID][id] {
				group.ValidSubscriptionCount++
				if feedbackPulls[rawID] {
					group.PulledCount++
				}
				if group.RouteScope == "global" {
					group.EffectiveUserIDs = append(group.EffectiveUserIDs, rawID)
				}
			}
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT r.group_id,count(d.user_id)
FROM jsonb_to_recordset($1::jsonb) AS r(group_id bigint,generation bigint,user_ids jsonb,ordinary_revision bigint)
CROSS JOIN LATERAL jsonb_array_elements_text(r.user_ids) AS ids(user_id)
JOIN v2_dispatch_investigation_ordinary_delivery d
ON d.group_id=r.group_id AND d.generation=r.generation AND d.entry_revision=r.ordinary_revision
AND d.user_id=ids.user_id::bigint
WHERE r.ordinary_revision>0
GROUP BY r.group_id`, string(raw))
	if err != nil {
		return 0, fmt.Errorf("count ordinary investigation deliveries: %w", err)
	}
	defer rows.Close()
	counts := make(map[int64]int64, len(groups))
	for rows.Next() {
		var id, count int64
		if err := rows.Scan(&id, &count); err != nil {
			return 0, err
		}
		counts[id] = count
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for i := range groups {
		g := &groups[i]
		if g.OrdinaryEntry != nil {
			g.PulledCount = counts[g.ID]
		}
	}
	return siteValid, nil
}

// Visibility follows current dispatch ownership. Do not alter stored groups
// or assignments when a node/rule is temporarily disabled or reconfigured.
func currentInvestigationGroups(groups []InvestigationGroup, members map[int64]usersvc.InvestigationMembers) []InvestigationGroup {
	return projectInvestigationGroups(groups, members, false)
}

func projectInvestigationGroups(groups []InvestigationGroup, members map[int64]usersvc.InvestigationMembers, showManualRosters bool) []InvestigationGroup {
	visible := make([]InvestigationGroup, 0, len(groups))
	for _, g := range groups {
		showRoster := showManualRosters && editableFeedbackRoster(g)
		actual := members[g.ID]
		if actual.Host != g.Host && !showRoster {
			continue
		}
		if showRoster {
			roster := g.UserIDs
			g.ManualRosterUserIDs = &roster
		}
		ids := []string{}
		var excluded []string
		for _, id := range investigationGroupIDs(g) {
			if actual.Host == g.Host && actual.IDs[id] {
				ids = append(ids, strconv.FormatInt(id, 10))
			} else {
				excluded = append(excluded, strconv.FormatInt(id, 10))
			}
		}
		g.UserIDs, g.ExcludedUserIDs = ids, excluded
		pulled := map[string]bool{}
		for _, id := range g.PulledUserIDs {
			pulled[id] = true
		}
		g.PulledCount = 0
		blocked := map[string]bool{}
		for _, id := range g.PromotionBlockedUserIDs {
			blocked[id] = true
		}
		g.PromotionBlockedCount = 0
		held := map[string]bool{}
		for _, id := range g.PromotionHoldUserIDs {
			held[id] = true
		}
		g.PromotionHoldCount = 0
		for _, id := range ids {
			if pulled[id] {
				g.PulledCount++
			}
			if blocked[id] {
				g.PromotionBlockedCount++
			}
			if held[id] {
				g.PromotionHoldCount++
			}
		}
		if len(ids) > 0 || showRoster {
			visible = append(visible, g)
		}
	}
	return visible
}
func (s *DBService) SaveInvestigation(ctx context.Context, v InvestigationSettings) error {
	if v.Scope != "" && v.Scope != "all" && v.Scope != "multi_range" {
		return splitEditInvalid("生效范围无效")
	}
	if v.Revision < 1 || v.EntryWindowMinutes < 1 || v.EntryWindowMinutes > 10080 || v.GlobalWindowMinutes < 1 || v.GlobalWindowMinutes > 10080 || v.GlobalMax < 1 || v.GlobalMax > 100 {
		return splitEditInvalid("频率设置或版本无效")
	}
	if err := s.ensureInvestigation(ctx); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='5s'`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7642309023)`); err != nil {
		return err
	}
	if err = requireLegacyDispatch(ctx, tx); err != nil {
		return err
	}
	current, err := readInvestigationSettings(ctx, tx, true)
	if err != nil {
		return err
	}
	if v.Revision != current.Revision {
		return splitEditInvalid("设置已更新，请刷新后重试")
	}
	if v.Scope == "" {
		v.Scope = current.Scope
	}
	if v.PromotionPaused == nil {
		v.PromotionPaused = current.PromotionPaused
	}
	if v.PromotionObservationOnly == nil {
		v.PromotionObservationOnly = current.PromotionObservationOnly
	}
	now := time.Now().Unix()
	armed := current.ArmedAt
	if current.Enabled != v.Enabled || current.Scope != v.Scope {
		armed = now
	}
	lifecycleStarted := current.LifecycleStartedAt
	if v.LifecycleEnabled && (!current.LifecycleEnabled || !current.Enabled && v.Enabled) {
		lifecycleStarted = now
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_settings SET enabled=$1,entry_window_minutes=$2,global_window_minutes=$3,global_max=$4,
armed_at=$5,scope=$6,revision=revision+1,lifecycle_enabled=$7,lifecycle_started_at=$8,promotion_paused=$9,promotion_observation_only=$10 WHERE id=1`,
		v.Enabled, v.EntryWindowMinutes, v.GlobalWindowMinutes, v.GlobalMax, armed, v.Scope, v.LifecycleEnabled, lifecycleStarted, v.PromotionPaused, v.PromotionObservationOnly); err != nil {
		return err
	}
	if current.Enabled != v.Enabled || current.Scope != v.Scope {
		if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET epoch_at=$1,ready_at=0,config_key='',normal_since=0,normal_checkpoints='{}',generation=generation+1,revision=revision+1,reason=CASE WHEN manual_only THEN reason ELSE '等待入口恢复正常后重新观察' END WHERE active`, now); err != nil {
			return err
		}
	}
	if err = investigationAudit(ctx, tx, 0, 0, "settings", 0, map[string]any{"before": current, "after": v}); err != nil {
		return err
	}
	return tx.Commit()
}
func investigationAudit(ctx context.Context, tx *sql.Tx, root, group int64, kind string, first int64, payload any) error {
	refresh, err := appendInvestigationAudit(ctx, tx, root, group, kind, first, payload)
	if err != nil || !refresh {
		return err
	}
	return postgres.RefreshDispatchRisk(ctx, tx)
}

func appendInvestigationAudit(ctx context.Context, tx *sql.Tx, root, group int64, kind string, first int64, payload any) (bool, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	risk, err := postgres.EncodeDispatchRiskTransition(kind, raw)
	if err != nil {
		return false, fmt.Errorf("invalid investigation transition %s: %w", kind, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO v2_dispatch_investigation_event(root_id,group_id,kind,first_failure_at,created_at,payload,risk_payload)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,'')::jsonb)`, root, group, kind, first, time.Now().Unix(), string(raw), risk)
	return risk != "", err
}
func (s *DBService) invalidateDispatchCatalog() {
	s.dispatchCacheMu.Lock()
	if s.dispatchCacheLoading != nil {
		close(s.dispatchCacheLoading)
		s.dispatchCacheLoading = nil
	}
	s.dispatchCacheAt = time.Time{}
	s.dispatchCachedHosts = nil
	s.dispatchCachedScopes = nil
	s.dispatchCacheMu.Unlock()
}

func (s *DBService) cleanupInvestigationDeliveries(ctx context.Context) error {
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return err
	}
	if routed, err := routeLifecycleActive(ctx, s.db); err != nil || routed {
		if err != nil {
			return err
		}
		return s.cleanupRouteEvidence(ctx)
	}
	_, err := s.db.ExecContext(ctx, `WITH incidents AS (DELETE FROM v2_dispatch_investigation_incident d WHERE reported_at<$1 AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_group g WHERE g.id=d.group_id AND g.active AND g.generation=d.generation)), cleared AS (DELETE FROM v2_dispatch_investigation_delivery_recent d WHERE delivered_at<$1 AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_group g WHERE g.id=d.group_id AND g.active AND g.generation=d.generation)) DELETE FROM v2_dispatch_investigation_delivery d WHERE delivered_at<$1 AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_group g WHERE g.id=d.group_id AND g.active AND g.generation=d.generation)`, time.Now().Add(-90*24*time.Hour).Unix())
	return err
}

func (s *DBService) runInvestigationCycle(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*investigationActionBudget+4*time.Second)
	defer cancel()
	err := s.investigationCycle(ctx)
	s.dispatchAutoSplitMu.Lock()
	s.investigationLastError = ""
	if err != nil {
		var groupFailure *investigationActionFailure
		if errors.As(err, &groupFailure) {
			s.investigationLastError = fmt.Sprintf("分组 #%d 在「%s」失败，等待重试。详情见服务日志。", groupFailure.groupID, groupFailure.stage)
		} else {
			s.investigationLastError = "入口筛选任务暂不可用，等待重试。详情见服务日志。"
		}
	}
	s.dispatchAutoSplitMu.Unlock()
	return err
}
func (s *DBService) investigationCycle(ctx context.Context) error {
	if err := s.ensureInvestigation(ctx); err != nil {
		return fmt.Errorf("准备入口筛选: %w", err)
	}
	routed, err := routeLifecycleActive(ctx, s.db)
	if err != nil {
		return err
	}
	if routed {
		return s.runScopedAutomation(ctx)
	}
	settings, err := readInvestigationSettings(ctx, s.db, false)
	if err != nil || !settings.Enabled {
		return err
	}
	bootstrapErr := s.bootstrapInvestigation(ctx)
	// Scheduling needs only IDs; each action loads its current group again under
	// the shared lock. Do not materialize all rosters for this inventory pass.
	rows, err := s.db.QueryContext(ctx, `SELECT g.id FROM v2_dispatch_investigation_group g WHERE g.active AND `+investigationWorkSQL+`
 AND NOT EXISTS(SELECT 1 FROM v2_entry_maintenance h WHERE h.group_id=g.id)
 AND (NOT g.manual_only OR EXISTS(SELECT 1 FROM v2_dispatch_global_member w WHERE w.group_id=g.id))
 ORDER BY g.id`)
	if err != nil {
		return errors.Join(bootstrapErr, err)
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return errors.Join(bootstrapErr, err)
	}
	s.dispatchAutoSplitMu.Lock()
	cursor := s.investigationCursor
	s.dispatchAutoSplitMu.Unlock()
	cursor, err = investigationBatch(ctx, ids, cursor, func(ctx context.Context, id int64) error {
		return s.processInvestigationAction(ctx, id, 0, false)
	})
	s.dispatchAutoSplitMu.Lock()
	s.investigationCursor = cursor
	s.dispatchAutoSplitMu.Unlock()
	return errors.Join(bootstrapErr, err)
}

const investigationActionBudget = 8 * time.Second
const investigationDiscoveryBatchSize = 2

// Budget exhaustion between actions is an ordinary yield, not a failed cycle.
// A single failed group must not starve the remaining roots. Busy groups stay
// at the front of the next pass so manual work can finish without losing them.
func investigationBatch(ctx context.Context, ids []int64, cursor int64, process func(context.Context, int64) error) (int64, error) {
	index := sort.Search(len(ids), func(i int) bool { return ids[i] > cursor })
	ids = append(append([]int64{}, ids[index:]...), ids[:index]...)
	var failures []error
	for i, id := range ids {
		if i >= 30 {
			break
		}
		if err := ctx.Err(); err != nil {
			return cursor, errors.Join(append(failures, err)...)
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < investigationActionBudget {
			break
		}
		actionCtx, cancel := context.WithTimeout(ctx, investigationActionBudget)
		err := process(actionCtx, id)
		cancel()
		if errors.Is(err, ErrInvestigationBusy) {
			break
		}
		cursor = id
		if err != nil {
			failures = append(failures, fmt.Errorf("处理分组 #%d: %w", id, err))
		}
	}
	return cursor, errors.Join(failures...)
}

func (s *DBService) bootstrapInvestigation(ctx context.Context) error {
	directCtx, stop := context.WithTimeout(ctx, investigationActionBudget)
	err := s.syncRegistrationMonitors(directCtx)
	stop()
	if err != nil {
		return fmt.Errorf("同步节点直发监控: %w", err)
	}
	discoveryCtx, cancel := context.WithTimeout(ctx, investigationActionBudget)
	err = s.discoverInvestigationGroups(discoveryCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("初始化入口分组: %w", err)
	}
	admissionCtx, cancel := context.WithTimeout(ctx, investigationActionBudget)
	defer cancel()
	if err := s.admitInvestigationMembers(admissionCtx); err != nil {
		return fmt.Errorf("接收入口分组新成员: %w", err)
	}
	return nil
}

// Both phases serialize with edits, but admission cannot roll back discovery.
func (s *DBService) beginInvestigationBootstrap(ctx context.Context) (*sql.Tx, error) {
	s.dispatchAutoSplitMu.Lock()
	pending := s.investigationManualPending > 0
	s.dispatchAutoSplitMu.Unlock()
	if pending {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='5s'`); err != nil {
		tx.Rollback()
		return nil, err
	}
	var locked bool
	if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(7642309023)`).Scan(&locked); err != nil || !locked {
		tx.Rollback()
		return nil, err
	}
	if routed, err := routeLifecycleActive(ctx, tx); err != nil || routed {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// Freeze the existing account roster without consulting availability, plans or
// permissions. The original selector remains the admission boundary forever.
func (s *DBService) discoverInvestigationGroups(ctx context.Context) error {
	tx, err := s.beginInvestigationBootstrap(ctx)
	if err != nil || tx == nil {
		return err
	}
	defer tx.Rollback()
	settings, err := readInvestigationSettings(ctx, tx, true)
	if err != nil || !settings.Enabled {
		return err
	}
	issue, err := postgres.ReadDispatchRiskHistoryIssue(ctx, tx)
	if err != nil {
		return err
	}
	if issue != nil {
		if err := postgres.RefreshDispatchRisk(ctx, tx); err != nil {
			return err
		}
	}
	// An explicit deletion must survive the next poll. A changed monitor
	// version, replacement monitor or different host is a fresh configuration.
	rows, err := tx.QueryContext(ctx, `SELECT m.id,m.host,COALESCE(g.root_group_id,0)
 FROM v2_dispatch_monitor m LEFT JOIN v2_dispatch_auto_split_group g ON g.monitor_id=m.id
 WHERE m.enabled AND NOT m.deleted AND NOT EXISTS(SELECT 1 FROM v2_entry_maintenance h WHERE h.host=m.host)
 AND EXISTS(SELECT 1 FROM v2_dispatch_monitor_probe b WHERE b.monitor_id=m.id)
 AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_group i WHERE i.monitor_id=m.id OR (i.active AND i.temporary_monitor_id=m.id) OR (i.active AND i.ordinary_host=m.host AND i.ordinary_address_group_id>0))
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_event e WHERE e.kind='entry_deleteUnused'
   AND e.payload->>'monitor_id'=m.id::text AND e.payload->>'monitor_version'=m.version::text AND e.payload->>'host'=m.host)
 ORDER BY m.id`)
	if err != nil {
		return err
	}
	type original struct {
		id     int64
		host   string
		legacy int64
	}
	originals := []original{}
	for rows.Next() {
		var o original
		if err = rows.Scan(&o.id, &o.host, &o.legacy); err != nil {
			break
		}
		originals = append(originals, o)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	if len(originals) == 0 {
		return tx.Commit()
	}
	hosts := make([]string, 0, len(originals))
	for _, o := range originals {
		hosts = append(hosts, o.host)
	}
	entries, err := usersvc.DispatchEntriesForHostsFrom(ctx, tx, hosts)
	if err != nil {
		return err
	}
	byHost := map[string]usersvc.DispatchEntry{}
	for _, e := range entries {
		byHost[e.Host] = e
	}
	eligibleHosts, err := investigationScopeHosts(ctx, tx, settings.Scope)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	refreshRisk := false
	accountScopes := make(map[string][]int64)
	var registration registrationAccounts
	created := 0
	for _, o := range originals {
		if settings.Scope == "multi_range" && !eligibleHosts[o.host] {
			continue
		}
		entry, ok := byHost[o.host]
		if !ok || entry.DirectUntilFailure() {
			continue
		}
		scopeKey := strings.Join(entry.UserIDs, ",") + "|" + strings.Join(entry.UserIDRanges, ",")
		if entry.RegistrationBranch() {
			scopeKey = entry.Host
		}
		ids, known := accountScopes[scopeKey]
		if !known {
			var e error
			ids, e = registration.admissionIDs(ctx, tx, entry, now)
			if e != nil {
				return e
			}
			accountScopes[scopeKey] = ids
		}
		if len(ids) == 0 {
			continue
		}
		var excluded []int64
		var excludedJSON []byte
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(user_id),'[]') FROM (
 SELECT user_id FROM v2_entry_exit WHERE origin_host=$1
 UNION SELECT w.user_id FROM v2_dispatch_global_member w JOIN v2_dispatch_investigation_group g ON g.id=w.group_id
 WHERE g.active AND `+routeFeedbackSQL+`) excluded`, o.host).Scan(&excludedJSON); err != nil {
			return err
		}
		if err = json.Unmarshal(excludedJSON, &excluded); err != nil {
			return err
		}
		if len(excluded) > 0 {
			skipped := map[int64]bool{}
			for _, id := range excluded {
				skipped[id] = true
			}
			_, ids = investigationPullPartition(ids, skipped)
			if len(ids) == 0 {
				continue
			}
		}
		var overlap bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_dispatch_investigation_member m WHERE m.origin_host=$1 AND m.user_id=ANY($2::bigint[]))`, o.host, ids).Scan(&overlap); err != nil {
			return err
		}
		if overlap {
			continue
		}
		var root int64
		name := investigationGroupName("candidate")
		reason := "等待入口正常后开始观察"
		if err = tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group(name,kind,host,monitor_id,legacy_root_id,manual_only,epoch_at,created_at,reason) VALUES($1,'candidate',$2,$3,$4,$5,$6,$6,$7) RETURNING id`, name, o.host, o.id, o.legacy, false, now, reason).Scan(&root); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET root_id=id WHERE id=$1`, root); err != nil {
			return err
		}
		if err = enrolBusinessMembers(ctx, tx, root, root, o.host, ids); err != nil {
			return err
		}
		refresh, err := appendInvestigationAudit(ctx, tx, root, root, "started", 0, map[string]any{"host": o.host, "user_ids": ids})
		if err != nil {
			return err
		}
		refreshRisk = refreshRisk || refresh
		created++
		if created == investigationDiscoveryBatchSize {
			break
		}
	}
	// Replay risk history once for the whole discovery batch.
	if refreshRisk {
		if err = postgres.RefreshDispatchRisk(ctx, tx); err != nil {
			return fmt.Errorf("更新新分组风险记录: %w", err)
		}
	}
	if err = tx.Commit(); err == nil && created > 0 {
		s.invalidateDispatchCatalog()
	}
	return err
}

func investigationScopeHosts(ctx context.Context, q usersvc.DispatchQueryer, scope string) (map[string]bool, error) {
	if scope != "multi_range" {
		return nil, nil
	}
	entries, err := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, q)
	if err != nil {
		return nil, err
	}
	return investigationMultiRangeHosts(entries), nil
}

func investigationMultiRangeHosts(entries []usersvc.DispatchEntry) map[string]bool {
	hosts := map[string]bool{}
	for _, e := range entries {
		if len(e.UserIDRanges) >= 2 {
			hosts[e.Host] = true
		}
	}
	return hosts
}

func investigationGroupInScope(ctx context.Context, tx *sql.Tx, scope string, root int64) (bool, error) {
	if scope != "multi_range" {
		return true, nil
	}
	hosts, err := investigationScopeHosts(ctx, tx, scope)
	if err != nil {
		return false, err
	}
	return investigationRootInHosts(ctx, tx, root, hosts)
}

func investigationRootInHosts(ctx context.Context, tx *sql.Tx, root int64, hosts map[string]bool) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT origin_host FROM v2_dispatch_investigation_member WHERE root_id=$1`, root)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return false, err
		}
		found = found || hosts[host]
	}
	return found, rows.Err()
}

type InvestigationOrdinaryEntry struct {
	revision       int64
	Host           string `json:"host"`
	AddressGroupID int64  `json:"address_group_id"`
}

type InvestigationEdit struct {
	StopAdmission bool                        `json:"stop_admission,omitempty"`
	VisibleBefore *[]string                   `json:"visible_before,omitempty"`
	ID            int64                       `json:"id"`
	Revision      int64                       `json:"revision"`
	Name          string                      `json:"name"`
	Host          string                      `json:"host"`
	ManualOnly    bool                        `json:"manual_only"`
	Policy        string                      `json:"policy"`
	UserIDs       *[]string                   `json:"user_ids,omitempty"`
	OrdinaryEntry *InvestigationOrdinaryEntry `json:"ordinary_entry,omitempty"`
}

func (s *DBService) EditInvestigation(ctx context.Context, v InvestigationEdit) error {
	v.Host = normalizeDispatchMonitorHost(v.Host)
	v.Name = strings.TrimSpace(v.Name)
	if v.ID < 1 || v.Revision < 1 || v.Name == "" || len([]rune(v.Name)) > 200 {
		return splitEditInvalid("分组名称或下发地址无效")
	}
	if err := s.ensureInvestigation(ctx); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='5s'`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7642309023)`); err != nil {
		return err
	}
	if err = requireLegacyDispatch(ctx, tx); err != nil {
		return err
	}
	groups, err := readInvestigationGroupsWhere(ctx, tx, "g.active AND g.id=$1", v.ID)
	if err != nil {
		return err
	}
	var g InvestigationGroup
	if len(groups) == 1 {
		g = groups[0]
	}
	if err = requireEntryEditable(ctx, tx, v.ID); err != nil {
		return err
	}
	if g.ID == 0 || g.Revision != v.Revision {
		return splitEditInvalid("分组已变化，请刷新后重试")
	}
	if g.OrdinaryEntry != nil {
		if v.Host != "" && v.Host != g.Host {
			return splitEditInvalid("此分组只下发普通节点入口，请编辑普通节点入口")
		}
		if v.OrdinaryEntry != nil && strings.TrimSpace(v.OrdinaryEntry.Host) == "" {
			return splitEditInvalid("请填写普通节点入口")
		}
		v.Host = g.Host
	}
	if !addrutil.IsIPOrHostname(v.Host) {
		return splitEditInvalid("分组名称或下发地址无效")
	}
	if v.Policy == "" {
		v.Policy = g.Policy
	}
	if v.Policy != "smart" && v.Policy != "failover" && v.Policy != "fixed" {
		return splitEditInvalid("自动策略无效")
	}
	if v.UserIDs == nil && investigationSingleManual(g) && !v.ManualOnly {
		return splitEditInvalid("已确认实锤组只能人工操作")
	}
	feedbackRoster := editableFeedbackRoster(g)
	if feedbackRoster && (!v.ManualOnly || v.Policy != "fixed") {
		return splitEditInvalid("手动反馈名单仅支持人工操作和固定下发")
	}
	nextPolicy := g
	nextPolicy.ManualOnly, nextPolicy.Policy = v.ManualOnly, v.Policy
	if !feedbackRoster && editableFeedbackRoster(nextPolicy) {
		return splitEditInvalid("更改策略不能将全站分组转换为手动反馈名单")
	}
	if err = lockInvestigationAddresses(ctx, tx); err != nil {
		return err
	}
	if entry := v.OrdinaryEntry; entry != nil {
		entry.Host = normalizeDispatchMonitorHost(entry.Host)
		if entry.Host != "" || entry.AddressGroupID != 0 {
			if g.RouteScope != "business" || (g.LifecycleRole != "stable" && g.LifecycleRole != "whitelist") {
				return splitEditInvalid("仅业务下发的稳定组和老实人组支持指定普通节点入口")
			}
			if entry.AddressGroupID <= 0 || entry.Host == v.Host || !addrutil.IsIPOrHostname(entry.Host) {
				return splitEditInvalid("请选择节点地址组，并填写不同于原入口的有效地址")
			}
			var bound bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_node_address_group g JOIN v2_node_address_binding b ON b.address_group_id=g.id WHERE g.id=$1 AND g.enabled=1)`, entry.AddressGroupID).Scan(&bound); err != nil {
				return err
			}
			if !bound {
				return splitEditInvalid("节点地址组未启用或没有绑定节点")
			}
		}
	}
	before, members, err := usersvc.DispatchEntriesWithInvestigationMembersFrom(ctx, tx)
	if err != nil {
		return err
	}
	current := currentInvestigationGroups([]InvestigationGroup{g}, members)
	if !feedbackRoster {
		if len(current) == 0 {
			return splitEditInvalid("分组已不参与当前下发")
		}
		g = current[0]
	}
	if v.UserIDs == nil && investigationSingleManual(g) && !v.ManualOnly {
		return splitEditInvalid("已确认实锤组只能人工操作")
	}
	now := time.Now().Unix()
	monitor := g.MonitorID
	if v.Host != g.Host {
		for _, entry := range before {
			if entry.Host == v.Host {
				return splitEditInvalid("新地址已经参与其他实际下发")
			}
		}
		refs, e := dispatchPoolReferences(ctx, tx)
		if e != nil {
			return e
		}
		if len(refs[v.Host]) > 0 {
			return splitEditInvalid("新地址已被其他规则引用")
		}
		monitor, err = investigationCloneMonitor(ctx, tx, g.MonitorID, v.Host)
		if err != nil {
			return err
		}
	}
	if v.StopAdmission && (g.RouteScope != "business" || v.UserIDs == nil) {
		return splitEditInvalid("停止接收仅适用于移出具体业务成员")
	}
	if err = checkEntryRoster(ctx, tx, g, &v); err != nil {
		return err
	}
	memberEdit, err := editInvestigationMembers(ctx, tx, g, &v)
	if err != nil {
		return err
	}
	if v.Host != g.Host {
		// A -> B -> A without a B receipt must not reuse A's old clock.
		if _, err = tx.ExecContext(ctx, `DELETE FROM v2_dispatch_stability_receipt d USING v2_dispatch_investigation_member m WHERE m.group_id=$1 AND d.origin_host=m.origin_host AND d.user_id=m.user_id`, g.ID); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET name=$2,host=$3,monitor_id=$4,manual_only=$5,policy=$7,revision=revision+1,
generation=generation+CASE WHEN host<>$3 OR $8 THEN 1 ELSE 0 END,epoch_at=CASE WHEN host<>$3 OR $8 THEN $6 ELSE epoch_at END,ready_at=CASE WHEN host<>$3 OR $8 THEN 0 ELSE ready_at END,config_key=CASE WHEN host<>$3 THEN '' ELSE config_key END,
normal_since=CASE WHEN host<>$3 OR manual_only<>$5 OR policy<>$7 THEN 0 ELSE normal_since END,normal_checkpoints=CASE WHEN host<>$3 OR manual_only<>$5 OR policy<>$7 THEN '{}'::jsonb ELSE normal_checkpoints END,observation_repair_pending=CASE WHEN host<>$3 THEN FALSE ELSE observation_repair_pending END,reason=CASE WHEN host<>$3 OR $8 THEN '人工编辑后重新观察' ELSE reason END WHERE id=$1`, g.ID, v.Name, v.Host, monitor, v.ManualOnly, now, v.Policy, memberEdit.Changed && !feedbackRoster); err != nil {
		return err
	}
	if entry := v.OrdinaryEntry; entry != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET ordinary_host=$2,ordinary_address_group_id=$3 WHERE id=$1`, g.ID, entry.Host, entry.AddressGroupID); err != nil {
			return err
		}
	}
	if err = investigationAudit(ctx, tx, g.RootID, g.ID, "edited", 0, map[string]any{"before": g, "after": v, "added_ids": memberEdit.Added, "removed_ids": memberEdit.Removed}); err != nil {
		return err
	}
	after, err := usersvc.DispatchEntriesFrom(ctx, tx)
	if err != nil {
		return err
	}
	moves := map[int64]string{}
	for _, id := range investigationGroupIDs(g) {
		moves[id] = v.Host
	}
	if memberEdit.ExpectedHosts != nil {
		err = verifyInvestigationMemberEdit(before, after, memberEdit.ExpectedHosts)
	} else {
		err = verifyInvestigationMove(before, after, g.Host, moves)
	}
	if err != nil {
		return splitEditInvalid(err.Error())
	}
	if err = checkDispatchCapacity(ctx, tx); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		s.invalidateDispatchCatalog()
	}
	return err
}
func investigationCloneMonitor(ctx context.Context, tx *sql.Tx, source int64, host string) (int64, error) {
	return cloneDispatchPoolMonitor(ctx, tx, source, host)
}

// Used before the old splitter takes ownership, including when the new master
// switch is off: disabling automation must not undo dispatch or singleton locks.
func investigationManaged(ctx context.Context, tx *sql.Tx, entry usersvc.DispatchEntry) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_dispatch_investigation_group WHERE active AND (host=$1 OR temporary_host=$1)) OR EXISTS(SELECT 1 FROM v2_entry_maintenance WHERE host=$1)`, entry.Host).Scan(&exists)
	if err != nil || exists {
		return exists, err
	}
	for _, source := range entry.Sources {
		if strings.HasPrefix(source, "谁是卧底 #") {
			return true, nil
		}
	}
	return false, nil
}
