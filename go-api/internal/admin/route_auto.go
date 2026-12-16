package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"forest/go-api/internal/platform/postgres"
	u "forest/go-api/internal/user"
)

func routeLifecycleActive(ctx context.Context, q dispatchQueryer) (bool, error) {
	return postgres.RoutingActive(ctx, q)
}

func requireLegacyDispatch(ctx context.Context, tx *sql.Tx) error {
	routed, err := routeLifecycleActive(ctx, tx)
	if err != nil {
		return err
	}
	if routed {
		return splitEditInvalid(routeRetired)
	}
	return nil
}

// A maintenance window is closed by a reviewed action. Its expiry is never an
// invitation to move members, resume observation, or return to a failed host.
const eligibleAutoGroups = ` FROM v2_dispatch_investigation_group g
 JOIN v2_node_address_group a ON a.id=g.address_id AND a.enabled=1
 JOIN v2_entry_scope_policy p ON p.address_id=g.address_id AND p.enabled
 JOIN v2_entry_routing r ON r.id=1 AND r.enabled AND r.auto_enabled
 WHERE g.active AND g.route_scope='business' AND g.address_id>0 AND g.host<>''
 AND g.policy IN ('smart','failover') AND NOT g.manual_only AND g.kind<>'confirmed'
 AND g.temporary_host='' AND NOT EXISTS(SELECT FROM v2_entry_maintenance m WHERE m.group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_entry_change c WHERE c.routing_epoch=r.epoch AND c.address_id=g.address_id
   AND c.marked_at>0 AND c.closed_at=0 AND (c.group_id=g.id OR EXISTS(SELECT FROM v2_entry_change_member x
     WHERE x.change_id=c.id AND x.restored_by=0 AND (x.previous_group=g.id OR x.following_group=g.id OR
       EXISTS(SELECT FROM v2_entry_assignment z WHERE z.group_id=g.id AND z.user_id=x.user_id))))) `

type autoGroup struct {
	ID, Address, Revision, Generation, Since, Receive, Epoch, GlobalVersion, NodeVersion, StationSession, ScopeSession, Armed int64
	ReceiverSince                                                                                                             int64
	Host, Policy, Role, BindingKey                                                                                            string
	// Keep the checkpoint format for an existing single-port observation.
	// Only the actual check port belongs here. Bindings include service ports.
	CheckPorts []int64 `json:"Ports"`
	// BindingKey already includes the raw specification. These bounds are
	// only for matching a receipt against the ports this node can render.
	randomPorts map[string][2]int64
	// These are part of promotion proofs only. Keep this unexported so the
	// serialized observation key and unrelated outage proofs stay unchanged.
	promotion routePromotionPolicy
}

func loadAutoGroup(ctx context.Context, tx *sql.Tx, id int64) (autoGroup, error) {
	g := autoGroup{}
	err := tx.QueryRowContext(ctx, `SELECT g.id,g.address_id,g.revision,g.generation,g.epoch_at,g.host,g.policy,g.lifecycle_role,
   p.receive_group,r.epoch,r.insider_version,r.node_version,r.auto_session,p.auto_session,p.armed_at,
   greatest(r.switched_at,r.auto_armed_at,coalesce(nullif(p.observation_armed_at,0),p.armed_at),
    COALESCE((SELECT max(b.updated_at) FROM v2_node_address_binding b WHERE b.address_group_id=g.address_id),0)),
   r.promotion_paused,p.promotion_paused,r.promotion_observation_only,g.kind,g.roster_frozen,
   NOT EXISTS(SELECT FROM v2_entry_assignment a WHERE a.address_id=g.address_id AND a.group_id=g.id OFFSET 1)
   `+eligibleAutoGroups+`AND g.id=$1`, id).
		Scan(&g.ID, &g.Address, &g.Revision, &g.Generation, &g.Since, &g.Host, &g.Policy, &g.Role, &g.Receive, &g.Epoch,
			&g.GlobalVersion, &g.NodeVersion, &g.StationSession, &g.ScopeSession, &g.ReceiverSince, &g.Armed,
			&g.promotion.SitePaused, &g.promotion.ScopePaused, &g.promotion.ObservationOnly,
			&g.promotion.Kind, &g.promotion.Frozen, &g.promotion.SmallRoster)
	if errors.Is(err, sql.ErrNoRows) {
		return autoGroup{}, nil
	}
	if err != nil {
		return autoGroup{}, err
	}
	g.BindingKey, g.randomPorts, err = autoServingBindings(ctx, tx, g.Address)
	return g, err
}

// The serving identity changes on a rebind or a service-port edit. Validate
// client port syntax without expanding ranges or making them probe targets.
func autoServingBindings(ctx context.Context, tx *sql.Tx, address int64) (string, map[string][2]int64, error) {
	var parts []string
	for _, kind := range sortedRouteKeys(managedServerDefinitions) {
		// Both identifiers originate in the static server registry.
		query := `SELECT b.server_type,b.server_id,b.version,COALESCE(n.port::text,'') FROM ` + quoteIdentifier(managedServerDefinitions[kind].table) + ` n
   JOIN v2_node_address_binding b ON b.server_type='` + kind + `' AND b.server_id=n.id
   WHERE b.address_group_id=$1 AND n."show"=1`
		if kind == "v2node" {
			query += ` AND NOT COALESCE(n.independent_entry,false)`
		}
		parts = append(parts, query)
	}
	valid := true
	type binding struct {
		Kind, Ports string
		ID, Version int64
	}
	var bindings []binding
	var ranges map[string][2]int64
	err := scanRouteRows(ctx, tx, strings.Join(parts, " UNION ALL ")+" ORDER BY 1,2", func(row *sql.Rows) error {
		var b binding
		if err := row.Scan(&b.Kind, &b.ID, &b.Version, &b.Ports); err != nil {
			return err
		}
		bindings = append(bindings, b)
		valid = valid && u.ValidRoutePorts(b.Ports)
		if lo, hi, ok := u.RandomServicePortBounds(b.Kind, b.Ports); ok && lo != hi {
			if ranges == nil {
				ranges = make(map[string][2]int64)
			}
			ranges[fmt.Sprintf("%s-%d", b.Kind, b.ID)] = [2]int64{lo, hi}
		}
		return nil
	}, address)
	if err != nil || !valid || len(bindings) == 0 {
		return "", nil, err
	}
	return entryDigest(bindings), ranges, nil
}

// Inspect groups in round-robin order, issue at most one command per poll, and
// never hold a discovery transaction open during preview or application. A busy
// administrator wins; one bad group cannot monopolize the next pass.
func (s *DBService) runScopedAutomation(ctx context.Context) error {
	if _, snapshot := addressClock(); snapshot > 0 {
		return nil
	}
	ids := []int64{}
	err := scanRouteRows(ctx, s.db, `SELECT g.id`+eligibleAutoGroups+`ORDER BY g.id`, func(row *sql.Rows) error {
		var id int64
		if e := row.Scan(&id); e != nil {
			return e
		}
		ids = append(ids, id)
		return nil
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	s.dispatchAutoSplitMu.Lock()
	cursor := s.investigationCursor
	s.dispatchAutoSplitMu.Unlock()
	defer func() { s.dispatchAutoSplitMu.Lock(); s.investigationCursor = cursor; s.dispatchAutoSplitMu.Unlock() }()
	offset := sort.Search(len(ids), func(i int) bool { return ids[i] > cursor })
	var failures []error
	for i := 0; i < min(len(ids), 30); i++ {
		if err = ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if d, ok := ctx.Deadline(); ok && time.Until(d) < investigationActionBudget {
			break
		}
		id := ids[(i+offset)%len(ids)]
		actionCtx, cancel := context.WithTimeout(ctx, investigationActionBudget)
		proposed, e := s.inspectAutoGroup(actionCtx, id)
		cancel()
		if errors.Is(e, ErrInvestigationBusy) {
			break
		}
		cursor = id
		if e != nil {
			failures = append(failures, fmt.Errorf("获取分组 #%d 自动处理证据: %w", id, e))
			continue
		}
		if proposed == nil {
			continue
		}
		proposed.Revision, e = s.previewAutomaticRoute(ctx, *proposed)
		if e == nil {
			e = s.applyAutomaticRoute(ctx, *proposed)
		}
		if e != nil {
			failures = append(failures, fmt.Errorf("分组 #%d 自动处理: %w", id, e))
		}
		break
	}
	return errors.Join(failures...)
}

func (s *DBService) inspectAutoGroup(ctx context.Context, id int64) (*RouteCommand, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var locked bool
	if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(7642309023)`).Scan(&locked); err != nil {
		return nil, err
	}
	if !locked {
		return nil, ErrInvestigationBusy
	}
	at, snapshot := addressClock()
	if snapshot > 0 {
		return nil, nil
	}
	c, err := s.planAutomaticRoute(ctx, tx, id, at, true)
	if err != nil {
		return nil, err
	}
	return c, tx.Commit()
}

func (s *DBService) checkAutomaticRoute(ctx context.Context, tx *sql.Tx, c RouteCommand, at int64) error {
	_, snapshot := addressClock()
	if snapshot > 0 {
		return errors.New("自动处理已暂停")
	}
	if c.EvidenceAt <= 0 || c.EvidenceAt > at || at-c.EvidenceAt > 60 ||
		c.ExpectedRevision <= 0 || c.ExpectedGeneration <= 0 || c.Evidence == "" || c.Shared || c.AcceptUnknown {
		return errors.New("当前证据不足或已过期，已暂停本次自动处理")
	}
	id := c.Group
	if id == 0 && c.Action == "move" {
		id = c.Target
	}
	current, err := s.planAutomaticRoute(ctx, tx, id, at, false)
	if err != nil {
		return err
	}
	if current == nil || current.ExpectedRevision != c.ExpectedRevision || current.ExpectedGeneration != c.ExpectedGeneration ||
		current.ReserveHost != c.ReserveHost || current.autoPoolPort != c.autoPoolPort || current.Evidence != c.Evidence || current.autoProof != c.autoProof ||
		entryDigest(normalizedRouteCommand(*current)) != entryDigest(normalizedRouteCommand(c)) {
		return errors.New("自动处理条件已变化，待下一轮重新评估")
	}
	return nil
}

// The checkpoint is the only data changed during discovery. Every routing
// mutation, including reception, goes through the common command transaction.
func (s *DBService) planAutomaticRoute(ctx context.Context, tx *sql.Tx, id, at int64, record bool) (*RouteCommand, error) {
	g, err := loadAutoGroup(ctx, tx, id)
	if err != nil || g.ID == 0 {
		return nil, err
	}
	if g.BindingKey == "" || g.Armed <= 0 || g.Armed > at || g.Since > at {
		if !record {
			return nil, nil
		}
		return nil, writeRouteCheckpoint(ctx, tx, g, routeCheckpoint{Reason: "缺少有效的绑定节点或未开始本轮观察"}, at)
	}
	checks, err := s.routeChecks(ctx, tx, g.Host, at)
	if err != nil {
		return nil, err
	}
	primary := primaryHealth(checks)
	if primary.Port > 0 {
		g.CheckPorts = []int64{primary.Port}
	}
	health := primary.Status
	for _, d := range checks {
		if d.Reported <= max(g.Armed, g.Since) {
			health = "unknown"
			break
		}
	}
	cp, err := autoObservation(ctx, tx, g, checks, health)
	if err != nil {
		return nil, err
	}
	var command *RouteCommand
	switch {
	case health == "unhealthy":
		command, cp.Reason, err = s.autoOutage(ctx, tx, g, checks, at)
	case health == "healthy" && g.Policy == "smart":
		// A continuous stream of new accounts must not prevent existing members
		// from moving on after their own full observation period.
		command, cp.Reason, err = s.autoPromotion(ctx, tx, g, cp, at)
		if err == nil && command == nil && g.Receive == g.ID && g.Role == "ordinary" && cp.Checked > g.ReceiverSince {
			command, err = s.autoReception(ctx, tx, g, at)
		}
		if err == nil && command == nil && cp.Reason == "" {
			if g.Role == "whitelist" {
				cp.Reason = "老实人组入口当前正常，保留现有分配"
			}
			if g.Role == "review" {
				cp.Reason = "复核组等待人工处理，不自动晋级"
			}
		}
	case health == "healthy" && g.Policy == "failover":
		cp.Reason = "入口探测正常，当前策略仅自动保通"
	}
	if err != nil {
		return nil, err
	}
	if record {
		if err = writeRouteCheckpoint(ctx, tx, g, cp, at); err != nil {
			return nil, err
		}
	}
	if command == nil {
		return nil, nil
	}
	c := normalizedRouteCommand(*command)
	c.Address = g.Address
	c.ExpectedRevision = g.Revision
	c.ExpectedGeneration = g.Generation
	c.EvidenceAt = at
	// Moving to an existing stage is a promotion just like creating one.
	// A newcomer move has no source group and follows reception settings.
	if c.Action == "promote" || c.Action == "move" && c.Group > 0 {
		c.Evidence = entryDigest([]any{c.Evidence, g.promotion})
	}
	c.Evidence = entryDigest([]any{g, c, autoCheckIdentity(checks), c.ReserveHost, c.Evidence, c.autoProof})
	return &c, nil
}

// A new, equally healthy sample may arrive while a large selection is being
// previewed. Recompute freshness and continuity at each transaction, and bind
// the digest to the result and probe identity, not the polling counter.
func autoCheckIdentity(checks []routeEndpoint) []routeEndpoint {
	out := make([]routeEndpoint, len(checks))
	for i, d := range checks {
		d.Sequence = 0
		d.Reported = 0
		if d.Streak > 2 {
			d.Streak = 2
		}
		out[i] = d
	}
	return out
}

// Keep retention work bounded per statement, with cancellation between batches.
// Changes and prior assignment identities must outlive short-lived receipts.
func (s *DBService) cleanupRouteEvidence(ctx context.Context) error {
	at, snapshot := addressClock()
	if snapshot > 0 {
		return nil
	}
	const batch = 10000
	// The latest-client hint is an estimate with the same retention window
	// as receipts, not a permanent device history.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM v2_entry_client_sample WHERE user_id IN
   (SELECT user_id FROM v2_entry_client_sample WHERE delivered_at<$1 ORDER BY delivered_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, at-90*86400, batch); err != nil {
		return err
	}
	for i := 0; i < 100; i++ {
		result, err := s.db.ExecContext(ctx, `DELETE FROM v2_entry_receipt WHERE id IN
    (SELECT id FROM v2_entry_receipt WHERE delivered_at<$1 ORDER BY delivered_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, at-90*86400, batch)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count < batch {
			break
		}
	}
	return nil
}
