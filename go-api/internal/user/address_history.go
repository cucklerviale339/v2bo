package user

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type AddressEvidence struct {
	Group, Rule int64
	Direct      bool
}
type addressTraceKey struct{}
type addressTrace struct {
	owner       *DBService
	account     int64
	selectedAt  int64
	client      *routeClientHint
	routes      map[string]RouteDecision
	replacement bool
	private     bool
	forest      bool
	groups      []ClientEntryGroup
	nodes       map[string]AddressEvidence
	extras      map[int64]AddressEvidence
	selected    map[int64]int64
	confirmed   []AddressEvidence
}

// The trace is request-local. No private identifiers are added to rendered servers.
func WithAddressTrace(ctx context.Context) context.Context {
	return context.WithValue(ctx, addressTraceKey{}, &addressTrace{nodes: map[string]AddressEvidence{}, extras: map[int64]AddressEvidence{}, selected: map[int64]int64{}})
}

func (t *addressTrace) reset(s *DBService, userID int64) {
	clear(t.nodes)
	clear(t.extras)
	clear(t.selected)
	t.confirmed = nil
	t.routes = nil
	t.groups = nil
	t.selectedAt = 0
	t.client = nil
	t.replacement = false
	t.private = false
	t.owner, t.account = s, userID
}

// WithForestTrace asks Servers to fetch the client's presentation groups
// in the same snapshot as node permissions and addresses.
func WithForestTrace(ctx context.Context) context.Context {
	ctx = WithAddressTrace(ctx)
	ctx.Value(addressTraceKey{}).(*addressTrace).forest = true
	return ctx
}
func traceSelection(ctx context.Context, s *nodeAddressSelector, account serverFetchUser, item map[string]any, inside bool, extra *nodeAddressRule, keep bool) {
	trace, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if trace != nil && inside {
		trace.private = true
	}
	if trace == nil || inside || s == nil {
		return
	}
	kind, id := fmt.Sprint(item["type"]), mapInt64(item["id"])
	if independentV2Node(kind, item) {
		return
	}
	key := nodeAddressServerKey(kind, id)
	group := s.bindings[key]
	if group == 0 {
		return
	}
	rule, found := trace.selected[group]
	if !found {
		r, _ := s.ResolveRule(kind, id, account)
		rule = r.ID
		trace.selected[group] = rule
	}
	if rule <= 0 {
		return
	}
	ev := AddressEvidence{Group: group, Rule: rule}
	if extra != nil {
		trace.extras[extra.ID] = ev
	}
	if !keep {
		return
	}
	_, direct := item["host"].(AddressGroupHost)
	ev.Direct = direct && s.fixedHosts[group] == "" && extra == nil
	trace.nodes[key] = ev
}
func AddressTraceOf(ctx context.Context, server map[string]any) AddressEvidence {
	t, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if t == nil {
		return AddressEvidence{}
	}
	if extra := mapInt64(server["node_address_rule_id"]); extra > 0 {
		return t.extras[extra]
	}
	return t.nodes[nodeAddressServerKey(fmt.Sprint(server["type"]), mapInt64(server["id"]))]
}
func ConfirmAddressTrace(ctx context.Context, evidence []AddressEvidence) {
	if t, _ := ctx.Value(addressTraceKey{}).(*addressTrace); t != nil {
		t.confirmed = evidence
	}
}

// Only response endpoint names and matched rule identifiers are persisted.
// Retain at most the latest 20 personal records per user. Daily counters are anonymous.
func (s *DBService) RecordAddressDelivery(ctx context.Context, uid int64, hosts []string) error {
	if uid <= 0 || len(hosts) == 0 {
		return nil
	}
	// Keep the historical endpoint list subject to the same exclusion
	// as the current report, even after an override is removed later.
	if t, _ := ctx.Value(addressTraceKey{}).(*addressTrace); t != nil && t.private {
		return nil
	}
	b, err := json.Marshal(hosts)
	if err != nil {
		return err
	}
	var matched = []AddressEvidence{}
	if t, _ := ctx.Value(addressTraceKey{}).(*addressTrace); t != nil && len(t.confirmed) > 0 {
		matched = t.confirmed
	}
	evidence, err := json.Marshal(matched)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	// Serialize retention for this account. The next statement gets a fresh
	// snapshot after waiting, even if a concurrent writer took the final slot.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(7529,hashtext($1::text))", fmt.Sprint(uid)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH legacy AS (SELECT 1 FROM v2_entry_routing WHERE id=1 AND NOT enabled), logged AS (
 INSERT INTO v2_address_delivery(user_id,at,hosts,evidence) SELECT $1,$2,$3::jsonb,$4::jsonb FROM legacy
 ), daily AS (
 INSERT INTO v2_address_rule_daily(group_id,rule_id,day,hits,directs,last_hit,last_direct)
 SELECT "Group","Rule",($2::bigint+28800)/86400,1,bool_or("Direct")::int,$2,CASE WHEN bool_or("Direct") THEN $2 ELSE 0 END
 FROM jsonb_to_recordset($4::jsonb) AS x("Group" bigint,"Rule" bigint,"Direct" boolean)
 WHERE EXISTS(SELECT 1 FROM legacy)
 GROUP BY "Group","Rule" ORDER BY "Group","Rule"
 ON CONFLICT(group_id,rule_id,day) DO UPDATE SET hits=v2_address_rule_daily.hits+1,
 directs=v2_address_rule_daily.directs+excluded.directs,last_hit=greatest(v2_address_rule_daily.last_hit,excluded.last_hit),
 last_direct=greatest(v2_address_rule_daily.last_direct,excluded.last_direct))
 DELETE FROM v2_address_delivery WHERE EXISTS(SELECT 1 FROM legacy) AND user_id=$1 AND id <= (SELECT id FROM v2_address_delivery WHERE user_id=$1 ORDER BY id DESC OFFSET 19 LIMIT 1)`, uid, now, string(b), string(evidence))
	if err != nil {
		return err
	}
	return tx.Commit()
}
