package admin

import (
	"reflect"
	"strings"
	"testing"
)

func newPriorRouteVersion(t *testing.T) *managementFixture {
	t.Helper()
	f := roleFixture(t)
	f.exec(`INSERT INTO v2_dispatch_investigation_group
  (id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope,policy,manual_only,roster_frozen,address_id)
  VALUES (41,41,'prior','observation','prior.example',0,1,1,'business','smart',false,true,1),
  (44,44,'manual','observation','manual.example',0,1,1,'business','fixed',true,true,1),
  (45,45,'global-smart','observation','elsewhere.example',0,1,1,'business','smart',false,true,1);
 INSERT INTO v2_entry_route_backup(epoch,created_at,baseline)
 SELECT 2,1,jsonb_build_object('revision',2,'groups',jsonb_agg(jsonb_build_object('id',id,'scope',CASE WHEN id=41 THEN 'business' ELSE 'global' END,'address',0,'revision',revision,'generation',generation,'host',host))) FROM v2_dispatch_investigation_group;
 INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES (15,44,1),(42,44,1),(150,45,1);
 INSERT INTO v2_entry_assignment(address_id,user_id,group_id,source,updated_at) VALUES
 (1,15,44,'global',1),(1,42,44,'global',1),(1,150,45,'global',1);
 INSERT INTO v2_entry_origin_map(address_id,user_id,original_group,original_root,origin_host,group_id,reason)
 VALUES(1,15,41,41,'range.example',41,'explicit'),(1,15,44,44,'*',44,'global'),
 (1,42,44,44,'*',44,'global'),(1,150,45,45,'*',45,'global');
 INSERT INTO v2_entry_scope_policy(address_id) VALUES(1);
 UPDATE v2_dispatch_investigation_settings SET lifecycle_enabled=true,promotion_observation_only=true WHERE id=1;
 UPDATE v2_entry_routing SET enabled=true,revision=2,epoch=2,switched_at=1,report='{"revision":"r3"}';`)
	return &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 867)}
}

func TestPostgresRouteAdoptsOnlyProvableFeedback(t *testing.T) {
	f := newPriorRouteVersion(t)
	tables := []string{"v2_entry_assignment", "v2_entry_feedback_member", "v2_entry_change", "v2_entry_origin_map", "v2_entry_route_backup", "v2_dispatch_investigation_group", "v2_entry_routing"}
	before := f.snapshot(tables...)
	c := RouteMigration{AdoptRoles: true}
	p, err := MigrateRoutes(f.ctx, f.db, c)
	if err != nil || p.Applied || p.FeedbackMembers != 2 || p.RestoredScopes != 1 || p.FeedbackGroups != 1 || p.Effective.Changed != 0 || p.changesVisibility() {
		t.Fatal(err, p)
	}
	if !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("preview wrote to prior version")
	}
	c.Confirm = p.Revision
	if _, err = MigrateRoutes(f.ctx, f.db, c); err != nil {
		t.Fatal(err)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, c); err == nil {
		t.Fatal("adoption ran twice")
	}
	if b := f.board(1); len(b.Feedback) != 1 || !b.PromotionObservationOnly || b.PromotionPaused || b.Feedback[0].Total != 2 || len(b.Groups) != 2 {
		t.Fatal(b)
	}
	f.check(15, "vmess-7", "feedback", "manual.example")
	f.check(150, "vmess-7", "group", "elsewhere.example")
	f.apply(RouteCommand{Action: "feedbackRemove", Group: 44, Users: []int64{15, 42}})
	f.check(15, "vmess-7", "group", "prior.example")
	f.check(42, "vmess-7", "default", "base.example")
}

func TestPostgresRouteAdoptionStopsOnChangedRoster(t *testing.T) {
	f := newPriorRouteVersion(t)
	c := RouteMigration{AdoptRoles: true}
	p, err := MigrateRoutes(f.ctx, f.db, c)
	if err != nil {
		t.Fatal(err)
	}
	f.apply(RouteCommand{Action: "release", Address: 1, Group: 44, Users: []int64{15}})
	c.Confirm = p.Revision
	if _, err = MigrateRoutes(f.ctx, f.db, c); err == nil {
		t.Fatal("replaced a reviewed release")
	}
	f.check(15, "vmess-7", "default", "base.example")
	f.check(42, "vmess-7", "group", "manual.example")
}

func TestPostgresRoutePreservesDirectMultiplierWinners(t *testing.T) {
	f := roleFixture(t)
	f.exec(`UPDATE v2_server_vmess SET rate='5' WHERE id=7;
 INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope)
 VALUES(401,401,'candidate','candidate','independent-scope.example',0,1,1,'business');
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES
 (401,'range.example',15,401),(401,'range.example',42,401);
 INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at) VALUES
 (1,'precise.example','["42"]',1,1);
 SELECT setval(pg_get_serial_sequence('v2_dispatch_investigation_group','id'),401);`)
	tables := []string{"v2_entry_assignment", "v2_dispatch_investigation_group", "v2_server_vmess", "v2_entry_scope_policy", "v2_dispatch_investigation_member", "v2_node_address_rule"}
	before := f.snapshot(tables...)
	c := RouteMigration{KeepDirect: true, InferScopes: true}
	p, err := MigrateRoutes(f.ctx, f.db, c)
	if err != nil || p.Effective.Changed != 0 || p.DirectMembers != 1 || p.DirectGroups != 1 || p.LegacyLinks != 1 || p.Groups != 2 || p.Assignments != 2 {
		t.Fatal(err, p)
	}
	if !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("preview changed live data")
	}
	again, err := MigrateRoutes(f.ctx, f.db, c)
	if err != nil || p.Revision != again.Revision {
		t.Fatal("unstable digest", err, p, again)
	}
	c.Confirm = p.Revision
	actual, err := MigrateRoutes(f.ctx, f.db, c)
	if err != nil || !actual.Applied {
		t.Fatal(err, actual)
	}
	for _, g := range actual.ScopeGroups {
		if g.Group == 0 {
			t.Fatal("missing final group ID", g)
		}
	}
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 867)}
	a.check(5, "vmess-7", "default", "base.example")
	a.check(15, "vmess-7", "group", "independent-scope.example")
	a.check(42, "vmess-7", "group", "precise.example")
	if b := a.board(1); !strings.HasPrefix(b.Nodes[0].Rate, "5") || len(b.Groups) != 2 || b.Groups[1].Policy != "fixed" || !b.Groups[1].RosterFrozen {
		t.Fatal(b)
	}
	back, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true, Confirm: back.Revision}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("rollback mutated original groups, nodes or rule selectors")
	}
}
