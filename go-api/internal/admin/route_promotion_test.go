package admin

import (
	"reflect"
	"strings"
	"testing"

	u "forest/go-api/internal/user"
)

func TestScopedPromotionGatesMatchLegacy(t *testing.T) {
	g := autoGroup{ID: 405, Address: 1, Role: "ordinary", Policy: "smart", BindingKey: "a"}
	key := autoObservationKey(g, nil)
	for _, paused := range []bool{false, true} {
		for _, only := range []bool{false, true} {
			for _, role := range []string{"ordinary", "stable"} {
				for _, kind := range []string{"candidate", "observation", "recent"} {
					for _, frozen := range []bool{false, true} {
						old := InvestigationSettings{PromotionPaused: &paused, PromotionObservationOnly: &only}
						allowed := old.promotionAllowed(InvestigationGroup{Kind: kind, LifecycleRole: role, RosterFrozen: frozen})
						rule := routePromotionPolicy{SitePaused: paused, ObservationOnly: only, Kind: kind, Frozen: frozen}
						if (rule.reason(role) == "") != allowed {
							t.Fatal("unexpected difference from legacy policy", role, rule)
						}
						rule.ScopePaused = true
						if rule.reason(role) == "" {
							t.Fatal("scope pause ignored", role, rule)
						}
						g.promotion = rule
						if key != autoObservationKey(g, nil) {
							t.Fatal("promotion-only settings changed health identity", rule)
						}
					}
				}
			}
		}
	}
	for _, role := range []string{"review", "whitelist", "feedback", "unknown"} {
		if (routePromotionPolicy{Kind: "observation"}).reason(role) == "" {
			t.Fatal("non-promotable role", role)
		}
	}
	// Feedback covers all ordinary nodes, including unbound nodes, and
	// cannot contribute to another assignment even with a mixed snapshot.
	r := autoReceipt{User: 5, Version: 1, Binding: 2, Port: 443, Node: "vmess-7"}
	group := u.RouteDecision{Address: 1, Group: g.ID, User: 5, Source: "group", Host: "test.example", Node: r.Node, RelationVersion: 1, BindingVersion: 2, Port: 443}
	g.Host = group.Host
	feedback := u.RouteDecision{User: 5, Source: "feedback", Host: "manual.example"}
	if !autoCurrentUser(g, []u.RouteDecision{group}, r, false) ||
		autoCurrentUser(g, []u.RouteDecision{group, feedback}, r, false) {
		t.Fatal("feedback counted as current group evidence")
	}
}

func readyScopedPromotion(t *testing.T, role string) (*splitIntegration, int64, int64) {
	t.Helper()
	f, at := newScopedAutoFixture(t)
	_, duration := promotionWindow(role)
	if role == "stable" {
		scopedFixtureEdit(t, f, `UPDATE v2_dispatch_investigation_group SET lifecycle_role='stable',roster_frozen=true WHERE id=405;
 UPDATE v2_entry_scope_policy SET receive_group=0 WHERE address_id=1`)
	}
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.pool("192.0.2.231")
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("promoted before observation", c)
	}
	start := at - duration - 200
	f.exec(`UPDATE v2_entry_auto_checkpoint SET from_at=$1 WHERE group_id=405`, start)
	recordScopedWitness(t, f, 15, 7, start+10)
	recordScopedWitness(t, f, 5, 7, at-1)
	return f, at, start
}

func expectScopedStage(t *testing.T, f *splitIntegration, action, policy string) *RouteCommand {
	t.Helper()
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != action || c.Policy != policy || c.Group != 405 || !reflect.DeepEqual(c.Users, []int64{15}) {
		t.Fatal("the only eligible user in a two-person roster should advance", action, policy, c)
	}
	return c
}

func TestPostgresScopedPromotionCommandsKeepObservation(t *testing.T) {
	f, _, start := readyScopedPromotion(t, "ordinary")
	admin := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 888)}
	scopedFixtureEdit(t, f, `INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'other',1,1)`)
	for _, bad := range []RouteCommand{
		{Policy: "inherit"}, {Policy: "unknown"}, {Policy: "all"}, {Address: 1, Policy: "all"},
		{Address: 1, Policy: "observation"}, {Address: 1, Policy: "inherit"}, {Address: 88, Policy: "paused"},
		{Policy: "paused", Group: 405}, {Policy: "paused", Users: []int64{5}}, {Policy: "paused", Enabled: true},
	} {
		bad.Action = "promotion"
		admin.deny(bad)
	}
	old := expectScopedStage(t, f, "promote", "stable")
	if _, err := f.s.previewAutomaticRoute(f.ctx, RouteCommand{Action: "promotion", Policy: "paused"}); err == nil {
		t.Fatal("a worker altered the policy")
	}
	change := func(address int64, policy string) {
		t.Helper()
		result := admin.apply(RouteCommand{Action: "promotion", Address: address, Policy: policy})
		if result.Total != 0 || result.Changed != 0 {
			t.Fatal("policy changed subscription routing", result)
		}
	}
	change(2, "paused")
	if other := expectScopedStage(t, f, "promote", "stable"); other.Evidence != old.Evidence {
		t.Fatal("another scope changed this promotion proof")
	}
	var off bool
	if err := f.db.QueryRow(`SELECT NOT enabled AND receive_group=0 AND armed_at=0 AND promotion_paused
 FROM v2_entry_scope_policy WHERE address_id=2`).Scan(&off); err != nil || !off {
		t.Fatal("scope promotion policy inadvertently armed the scope", off, err)
	}
	change(0, "observation")
	if _, err := f.s.previewAutomaticRoute(f.ctx, *old); err == nil {
		t.Fatal("an otherwise eligible proposal reused the old full-policy proof")
	}
	c := expectScopedStage(t, f, "promote", "stable")
	revision, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil {
		t.Fatal(err)
	}
	c.Revision = revision
	change(1, "paused")
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("applied a promotion after the scope paused")
	}
	if got := scopedAutoPlan(t, f, true); got != nil {
		t.Fatal("scope pause ignored", got)
	}
	b := admin.board(1)
	if len(b.Groups) != 1 || !strings.Contains(b.Groups[0].PromotionReason, "本范围") || !b.PromotionObservationOnly || b.PromotionPaused {
		t.Fatal("board does not reflect scope and site policy", b)
	}
	change(0, "paused")
	change(1, "inherit")
	if got := scopedAutoPlan(t, f, true); got != nil {
		t.Fatal("scope inherit bypassed global pause", got)
	}
	b = admin.board(1)
	if !b.PromotionPaused || !b.PromotionObservationOnly || !strings.Contains(b.Groups[0].PromotionReason, "全站") {
		t.Fatal("global pause lost original restriction", b)
	}
	change(0, "observation")
	var since, receiver, session int64
	if err = f.db.QueryRow(`SELECT cp.from_at,p.receive_group,p.auto_session FROM v2_entry_auto_checkpoint cp
 JOIN v2_entry_scope_policy p USING(address_id) WHERE cp.group_id=405 AND p.enabled`).Scan(&since, &receiver, &session); err != nil ||
		since != start || receiver != 405 || session != 1 {
		t.Fatal("promotion settings rewound health, reception or scope session", since, receiver, session, err)
	}
	if got := admin.board(1).Groups[0].PromotionReason; got != "" {
		t.Fatal("board still reports a stale pause", got)
	}
	scopedAutoApply(t, f, expectScopedStage(t, f, "promote", "stable"))
}

func TestPostgresScopedPromotionRestrictedExistingStage(t *testing.T) {
	f, _, _ := readyScopedPromotion(t, "ordinary")
	scopedFixtureEdit(t, f, `UPDATE v2_entry_routing SET promotion_observation_only=true WHERE id=1;
 INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,address_id,policy,lifecycle_role,roster_frozen)
 VALUES(406,405,'stable','observation','192.0.2.231',0,1,1,1,'smart','stable',true)`)
	c := expectScopedStage(t, f, "move", "")
	if c.Target != 406 {
		t.Fatal("wrong stage destination", c)
	}
	rev, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil {
		t.Fatal(err)
	}
	c.Revision = rev
	scopedFixtureEdit(t, f, `UPDATE v2_dispatch_investigation_group SET roster_frozen=true WHERE id=405`)
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("newly frozen source moved to existing stage")
	}
	if got := scopedAutoPlan(t, f, true); got != nil {
		t.Fatal("frozen roster promoted", got)
	}
	scopedFixtureEdit(t, f, `UPDATE v2_dispatch_investigation_group SET roster_frozen=false,kind='candidate' WHERE id=405`)
	if got := scopedAutoPlan(t, f, true); got != nil {
		t.Fatal("candidate promoted under observation-only policy", got)
	}
	scopedFixtureEdit(t, f, `UPDATE v2_entry_routing SET promotion_observation_only=false WHERE id=1`)
	c = expectScopedStage(t, f, "move", "")
	scopedFixtureEdit(t, f, `UPDATE v2_dispatch_investigation_group SET roster_frozen=true WHERE id=405`)
	if _, err = f.s.previewAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("freeze changed but the old proof remained valid")
	}
	expectScopedStage(t, f, "move", "")
	scopedFixtureEdit(t, f, `UPDATE v2_entry_assignment SET group_id=NULL WHERE address_id=1 AND user_id=5`)
	if got := scopedAutoPlan(t, f, true); got != nil {
		t.Fatal("a single remaining member was promoted", got)
	}
}

func TestPostgresScopedPromotionStableAndHistoricalRestrictions(t *testing.T) {
	f, _, _ := readyScopedPromotion(t, "stable")
	scopedFixtureEdit(t, f, `UPDATE v2_entry_routing SET promotion_observation_only=true WHERE id=1`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("stable source promoted under observation-only policy", c)
	}
	scopedFixtureEdit(t, f, `UPDATE v2_entry_routing SET promotion_observation_only=false WHERE id=1`)
	expectScopedStage(t, f, "promote", "whitelist")
	f.exec(`INSERT INTO v2_dispatch_risk_history_issue(id,event_id,root_id,group_id,kind) VALUES(1,77,405,405,'filtered')`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("promoted during unresolved history repair", c)
	}
	f.exec(`DELETE FROM v2_dispatch_risk_history_issue WHERE id=1;
 INSERT INTO v2_dispatch_investigation_event(root_id,group_id,kind,created_at,payload)
 VALUES(405,405,'legacy',1,'{"confirmation":{"version":1,"user_id":15}}')`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("historically confirmed member promoted after a group change", c)
	}
}
