package admin

import (
	"fmt"
	"forest/go-api/internal/config"
	u "forest/go-api/internal/user"
	"reflect"
	"strings"
	"testing"
	"time"
)

func roleFixture(t *testing.T) *splitIntegration {
	f := newSplitIntegration(t)
	if err := f.s.ensureInvestigation(f.ctx); err != nil {
		t.Fatal(err)
	}
	return f
}
func roleOld(t *testing.T, f *splitIntegration, uid int64) map[string]u.RouteDecision {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	audit, err := u.NewRouteAudit(f.ctx, tx, time.Now().Unix(), true)
	if err != nil {
		t.Fatal(err)
	}
	ds, err := audit.Batch(f.ctx, []int64{uid}, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := map[string]u.RouteDecision{}
	for _, d := range ds {
		r[d.Node] = d
	}
	return r
}
func roleOldBody(t *testing.T, f *splitIntegration, uid int64, want map[string]string) {
	t.Helper()
	svc := u.NewDBService(config.Config{}, f.db)
	nodes, err := svc.Servers(f.ctx, uid, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, n := range nodes {
		got[fmt.Sprintf("%v-%v", n["type"], n["id"])] = fmt.Sprint(n["host"])
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("mismatched direct service", got, want)
	}
}
func TestRole39FeedbackAndIndependent(t *testing.T) {
	f := roleFixture(t)
	f.exec(`INSERT INTO v2_server_v2node(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at,protocol,tls,up_mbps,down_mbps,independent_entry)
 VALUES(34,'[1]','independent','independent.example','443',443,'1','tcp',1,1,1,'vmess',1,10,10,true);
 INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope,lifecycle_role,policy,manual_only,roster_frozen)
 VALUES(2087,2087,'stable','observation','pool.example',0,1,1,'business','stable','smart',false,true),
 (2091,2091,'feedback','observation','manual.example',0,1,1,'global','ordinary','fixed',true,true);
 INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(15,2091,1);
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(2087,'range.example',42,2087);
 INSERT INTO v2_insider_rule(id,host,match_user_ids,created_at,updated_at) VALUES(26,'exception.example','["5","15","42"]',1,1),(27,'exception2.example','["150"]',1,1);`)
	// A global host also wins before route migration. Its subscriber must
	// keep their feedback membership without crediting it with the response.
	roleOldBody(t, f, 15, map[string]string{"vmess-7": "exception.example"})
	got := roleOld(t, f, 15)
	if r := got["vmess-7"]; len(got) != 1 || r.Source != "insider" || r.Rule != 26 || r.Group != 0 || r.Host != "exception.example" {
		t.Fatalf("global rule did not take priority %v", got)
	}
	f.exec(`UPDATE v2_insider_rule SET match_user_ids='["5","42"]' WHERE id=26`)
	roleOldBody(t, f, 15, map[string]string{"vmess-7": "manual.example", "v2node-34": "independent.example"})
	got = roleOld(t, f, 15)
	if len(got) != 2 || got["vmess-7"].Group != 2091 || got["v2node-34"].Group != 0 {
		t.Fatalf("unexpected routes after removing global override %v", got)
	}
	f.exec(`UPDATE v2_insider_rule SET match_user_ids='["5","15","42"]' WHERE id=26`)
	before := f.snapshot("v2_entry_assignment", "v2_entry_routing", "v2_dispatch_investigation_group", "v2_dispatch_global_member")
	p, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p.changesVisibility() || p.Applied || p.OldGlobal != 1 || p.IndependentGuards != 2 || p.FeedbackMembers != 1 || p.FeedbackGroups != 1 || p.FeedbackRelease.Members != 1 {
		t.Fatalf("unexpected comparison %+v", p)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment", "v2_entry_routing", "v2_dispatch_investigation_group", "v2_dispatch_global_member")) {
		t.Fatal("unexpected write")
	}
	p, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, Confirm: p.Revision})
	if err != nil || !p.Applied {
		t.Fatal(err)
	}
	for _, uid := range []int64{5, 15, 42, 150} {
		host := "exception.example"
		if uid == 150 {
			host = "exception2.example"
		}
		roleOldBody(t, f, uid, map[string]string{"vmess-7": host})
	}
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 867)}
	detail := a.members(RouteQuery{User: 15}).Items[0]
	if len(detail.Routes) != 1 || detail.Routes[0].Source != "insider" || detail.FeedbackGroup != 2091 || len(detail.Under) != 2 || len(detail.Base) != 2 {
		t.Fatal("ordered traces", detail)
	}
	a.apply(RouteCommand{Action: "insiderDelete", Group: 26})
	roleOldBody(t, f, 15, map[string]string{"vmess-7": "manual.example", "v2node-34": "independent.example"})
	roleOldBody(t, f, 42, map[string]string{"vmess-7": "pool.example", "v2node-34": "independent.example"})
}
func TestRole35SeparateEntrances(t *testing.T) {
	f := roleFixture(t)
	f.exec(`UPDATE v2_dispatch_investigation_settings SET lifecycle_enabled=true,promotion_observation_only=true WHERE id=1;
 INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'CN2',1,1),(3,'oumei',1,1);
 UPDATE v2_node_address_binding SET address_group_id=3 WHERE server_id=7;
 UPDATE v2_node_address_rule SET group_id=3 WHERE group_id=1;
 UPDATE v2_node_address_group SET enabled=0 WHERE id=1;
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at) VALUES(8,'[1]','X5','x5base.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(2,'vmess',8,1,1);
 INSERT INTO v2_node_address_rule(group_id,host,match_user_id_ranges,created_at,updated_at) VALUES(2,'x5origin.example','["10-100"]',1,1);
 INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope,lifecycle_role,policy,manual_only,roster_frozen,ordinary_host,ordinary_address_group_id)
 VALUES(92,92,'stable','observation','old1.example',0,1,1,'business','stable','smart',false,true,'stable.example',3),
 (474,474,'whitelist','observation','old2.example',0,1,1,'business','whitelist','smart',false,true,'white.example',3),
 (522,522,'x5','candidate','x5.example',0,1,1,'business','ordinary','smart',false,false,'',0);
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(92,'range.example',15,92),(474,'range.example',42,474),(522,'x5origin.example',15,522),(522,'x5origin.example',42,522);`)
	for uid, h := range map[int64]string{15: "stable.example", 42: "white.example"} {
		got := roleOld(t, f, uid)
		roleOldBody(t, f, uid, map[string]string{"vmess-7": h, "vmess-8": "x5.example"})
		if len(got) != 2 || got["vmess-7"].Host != h || got["vmess-8"].Host != "x5.example" || got["vmess-8"].Group != 522 {
			t.Fatalf("unexpected assignments %v", got)
		}
	}
	before := f.snapshot("v2_entry_assignment", "v2_entry_routing", "v2_dispatch_investigation_group", "v2_dispatch_investigation_member")
	oldGroups := f.snapshot("v2_dispatch_investigation_group")
	if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{GroupScopes: map[int64]int64{92: 2, 474: 3, 522: 2}}); err == nil || !strings.Contains(err.Error(), "不符") {
		t.Fatalf("wrong scope: %v", err)
	}
	p, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 3, InferScopes: true})
	if err != nil || p.StageEntries != 2 || p.LegacyLinks != 4 || p.Assignments != 4 || p.changesVisibility() || p.PromotionPaused || !p.PromotionObservationOnly {
		t.Fatal(err, p)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment", "v2_entry_routing", "v2_dispatch_investigation_group", "v2_dispatch_investigation_member")) {
		t.Fatal("changed on preview")
	}
	// A confirmation cannot silently apply a different promotion policy.
	f.exec(`UPDATE v2_dispatch_investigation_settings SET promotion_paused=true`)
	if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 3, InferScopes: true, Confirm: p.Revision}); err == nil {
		t.Fatal("confirmed a stale policy")
	}
	f.exec(`UPDATE v2_dispatch_investigation_settings SET promotion_paused=false`)
	if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 3, InferScopes: true, Confirm: p.Revision}); err != nil {
		t.Fatal(err)
	}
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 867)}
	for uid, h := range map[int64]string{15: "stable.example", 42: "white.example"} {
		roleOldBody(t, f, uid, map[string]string{"vmess-7": h, "vmess-8": "x5.example"})
	}
	ordinary, multiplier := a.board(3), a.board(2)
	if len(ordinary.Groups) != 2 || ordinary.Groups[0].Role != "stable" || ordinary.Groups[1].Role != "whitelist" || !ordinary.Groups[0].RosterFrozen || !ordinary.PromotionObservationOnly || ordinary.AutoEnabled || len(multiplier.Groups) != 1 || multiplier.Groups[0].Total != 2 || multiplier.Groups[0].ID != 522 {
		t.Fatal(ordinary, multiplier)
	}
	back, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true, Confirm: back.Revision}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(oldGroups, f.snapshot("v2_dispatch_investigation_group")) {
		t.Fatal("lost original special hosts or versions")
	}
	roleOldBody(t, f, 15, map[string]string{"vmess-7": "stable.example", "vmess-8": "x5.example"})
}
func TestRole35FeedbackMultipleScopes(t *testing.T) {
	f := roleFixture(t)
	f.exec(`INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'CN2',1,1),(3,'oumei',1,1),(4,'X3',1,1);
 UPDATE v2_node_address_binding SET address_group_id=3 WHERE server_id=7;
 UPDATE v2_node_address_rule SET group_id=3 WHERE group_id=1;
 UPDATE v2_node_address_group SET enabled=0 WHERE id=1;
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','X5','x5.example','443',443,'1','tcp',1,1,1),(9,'[1]','X3','x3.example','443',443,'1','tcp',1,1,1),(45,'[1]','separate','different.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(2,'vmess',8,1,1),(4,'vmess',9,1,1);
 INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope,lifecycle_role,policy,manual_only,roster_frozen)
 VALUES(482,482,'historical-3d-merge','observation','merged.example',0,1,1,'business','ordinary','smart',false,true),
 (520,520,'feedback','observation','manual.example',0,1,1,'global','ordinary','fixed',true,true);
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(482,'range.example',15,482);
 INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(15,520,1);`)
	got := roleOld(t, f, 15)
	roleOldBody(t, f, 15, map[string]string{"vmess-7": "manual.example", "vmess-8": "manual.example", "vmess-9": "manual.example", "vmess-45": "manual.example"})
	if len(got) != 4 {
		t.Fatal(got)
	}
	for _, x := range got {
		if x.Group != 520 || x.Host != "manual.example" {
			t.Fatal("legacy", x)
		}
	}
	p, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 3})
	if err != nil || p.OldGlobal != 1 || p.Overlap != 1 || p.Applied {
		t.Fatal(err)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 3, Confirm: p.Revision}); err != nil {
		t.Fatal(err)
	}
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 867)}
	if p.FeedbackGroups != 1 || p.FeedbackMembers != 1 || p.FeedbackRelease.Changed != 0 || p.FeedbackRelease.Members != 1 || p.FeedbackRelease.After != 4 {
		t.Fatal("feedback audit", p)
	}
	for _, n := range []string{"vmess-7", "vmess-8", "vmess-9", "vmess-45"} {
		a.check(15, n, "feedback", "manual.example")
	}
	b := a.board(3)
	if len(b.Groups) != 1 || b.Groups[0].ID != 482 || b.Groups[0].Covered != 1 || b.Groups[0].Expected != 0 || len(b.Feedback) != 1 || b.Feedback[0].Expected != 1 || b.Feedback[0].Total != 1 {
		t.Fatal(b)
	}
	for _, q := range []RouteQuery{{Group: 520, Filter: "expected"}, {Group: 520, Address: 3, Source: "feedback"}, {Group: 520, Unbound: true, Source: "feedback"}, {Address: 3, Group: 482, Filter: "covered"}} {
		if m := a.members(q); m.Total != 1 || m.Items[0].ID != 15 {
			t.Fatal(q, m)
		}
	}
	if m := a.members(RouteQuery{User: 15}); len(m.Items[0].Base) != 4 || m.Items[0].FeedbackGroup != 520 {
		t.Fatal(m)
	}
	a.deny(RouteCommand{Action: "release", Address: 3, Group: 520, Users: []int64{15}})
	before := f.snapshot("v2_entry_assignment", "v2_dispatch_global_member")
	a.apply(RouteCommand{Action: "feedbackRemove", Group: 520, Users: []int64{15}})
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment", "v2_dispatch_global_member")) {
		t.Fatal("overlay changed underlying roster")
	}
	roleOldBody(t, f, 15, map[string]string{"vmess-7": "merged.example", "vmess-8": "x5.example", "vmess-9": "x3.example", "vmess-45": "different.example"})
	a.apply(RouteCommand{Action: "feedbackAdd", Group: 520, Users: []int64{15}})
	a.apply(RouteCommand{Action: "host", Address: 3, Group: 482, Host: "later.example"})
	a.check(15, "vmess-7", "feedback", "manual.example")
	a.apply(RouteCommand{Action: "feedbackRemove", Group: 520, Users: []int64{15}})
	a.check(15, "vmess-7", "group", "later.example")
}
func TestRole39FeedbackWithoutOverrideAndStable(t *testing.T) {
	f := roleFixture(t)
	f.exec(`INSERT INTO v2_server_v2node(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at,protocol,tls,up_mbps,down_mbps,independent_entry)
 VALUES(34,'[1]','independent','independent.example','443',443,'1','tcp',1,1,1,'vmess',1,10,10,true);
 INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope,lifecycle_role,policy,manual_only,roster_frozen)
 VALUES(2087,2087,'stable','observation','pool.example',0,1,1,'business','stable','smart',false,true),
 (2091,2091,'feedback','observation','manual.example',0,1,1,'global','ordinary','fixed',true,true),
 (2076,2076,'original','observation','ordinary.example',0,1,1,'business','ordinary','smart',false,true);
 INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(15,2091,1);
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(2087,'range.example',42,2087),(2076,'range.example',15,2076);`)
	manual := map[string]string{"vmess-7": "manual.example", "v2node-34": "independent.example"}
	stable := map[string]string{"vmess-7": "pool.example", "v2node-34": "independent.example"}
	roleOldBody(t, f, 15, manual)
	roleOldBody(t, f, 42, stable)
	p, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1})
	if err != nil || p.Effective.Changed != 0 || p.changesVisibility() || p.OldGlobal != 1 || p.Overlap != 1 || p.Applied {
		t.Fatal(err, p)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, Confirm: p.Revision}); err != nil {
		t.Fatal(err)
	}
	roleOldBody(t, f, 15, manual)
	roleOldBody(t, f, 42, stable)
	var good bool
	if err = f.db.QueryRow(`select exists(select from v2_dispatch_investigation_group where id=2087 and lifecycle_role='stable' and address_id=1) and exists(select from v2_dispatch_investigation_group where id=2091 and route_scope='global' and policy='fixed' and manual_only and address_id=0) and not exists(select from v2_entry_routing where auto_enabled)`).Scan(&good); err != nil || !good {
		t.Fatal("roles", err, good)
	}
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 867)}
	a.apply(RouteCommand{Action: "feedbackRemove", Group: 2091, Users: []int64{15}})
	roleOldBody(t, f, 15, map[string]string{"vmess-7": "ordinary.example", "v2node-34": "independent.example"})

}
