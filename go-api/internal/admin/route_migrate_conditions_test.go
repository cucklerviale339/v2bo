package admin

import (
	"reflect"
	"strings"
	"testing"
)

func TestPostgresRouteConditionalImportAndRelease(t *testing.T) {
	f := roleFixture(t)
	f.exec(`UPDATE v2_server_vmess SET host='other.example(Uios),base.example' WHERE id=7;
 INSERT INTO v2_dispatch_investigation_group (id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope)
 VALUES(401,401,'group','observation','service.example',0,1,1,'business'),(402,402,'else','observation','else.example',0,1,1,'business');
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id)
 VALUES (401,'base.example',5,401),(402,'other.example',5,402),(401,'range.example',15,401);
 SELECT setval(pg_get_serial_sequence('v2_dispatch_investigation_group','id'),402);`)
	c := RouteMigration{Scope: 1, KeepConditions: true}
	if _, err := MigrateRoutes(f.ctx, f.db, c); err == nil {
		t.Fatal("conditional import must require direct import")
	}
	c.KeepDirect = true
	if _, err := MigrateRoutes(f.ctx, f.db, c); err == nil || !strings.Contains(err.Error(), "多个组") {
		t.Fatal("ambiguous", err)
	}
	f.exec(`UPDATE v2_dispatch_investigation_member SET origin_host='stale.example' WHERE group_id=402`)
	before := f.snapshot("v2_entry_assignment", "v2_dispatch_investigation_member", "v2_entry_origin_map")
	p, err := MigrateRoutes(f.ctx, f.db, c)
	if err != nil || p.ConditionMembers != 1 || p.Effective.Changed != 0 || p.EmptyClient.Changed != 0 || !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment", "v2_dispatch_investigation_member", "v2_entry_origin_map")) {
		t.Fatal(err, p)
	}
	c.Confirm = p.Revision
	if _, err = MigrateRoutes(f.ctx, f.db, c); err != nil {
		t.Fatal(err)
	}
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 713)}
	check := func(ua, source, host string, conditional bool) {
		t.Helper()
		got := a.members(RouteQuery{Address: 1, User: 5, UA: &ua})
		if got.Total != 1 || len(got.Items[0].Routes) != 1 || got.Items[0].Routes[0].Source != source || got.Items[0].Routes[0].Host != host || got.Items[0].Conditional != conditional {
			t.Fatal(got)
		}
	}
	check("ios", "default", "other.example", true)
	check("android", "group", "service.example", true)
	client := "ios"
	data, err := f.s.RoutePlanRead(a.ctx, "board", RouteQuery{Address: 1, UA: &client})
	if err != nil {
		t.Fatal(err)
	}
	board := data.(RouteBoard)
	if board.Groups[0].Defaults != 1 || board.Groups[0].Hidden != 0 || board.Breakdown.Defaults != board.Scopes[0].Defaults {
		t.Fatal("a conditional default was counted as an invisible member")
	}
	a.apply(RouteCommand{Action: "move", Group: 401, Target: 402, Address: 1, Users: []int64{5}})
	check("ios", "default", "other.example", true)
	check("android", "group", "else.example", true)
	a.apply(RouteCommand{Action: "release", Group: 402, Address: 1, Users: []int64{5}})
	check("android", "default", "base.example", false)
	a.apply(RouteCommand{Action: "move", Target: 401, Address: 1, Users: []int64{5}})
	check("ios", "group", "service.example", false)
}
func TestPostgresRouteDirectRequiresIntactScopeEvidence(t *testing.T) {
	f := roleFixture(t)
	f.exec(`INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at) VALUES(1,1,'[]',1)`)
	if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, KeepDirect: true}); err == nil || !strings.Contains(err.Error(), "保留记录") {
		t.Fatal(err)
	}
}
