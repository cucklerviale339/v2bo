package admin

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"forest/go-api/internal/platform/postgres"
	u "forest/go-api/internal/user"
)

type managementFixture struct {
	*splitIntegration
	ctx   context.Context
	calls int
}

func startRouteAdmin(t *testing.T) *managementFixture {
	f, _ := newScopedAutoFixture(t)
	return &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 888)}
}
func (f *managementFixture) preview(c RouteCommand) RouteResult {
	f.t.Helper()
	c.Mode = "preview"
	r, err := f.s.ManageRoutes(f.ctx, c)
	if err != nil {
		f.t.Fatalf("%s 预览失败 %v", c.Action, err)
	}
	return r
}
func (f *managementFixture) apply(c RouteCommand) RouteResult {
	f.t.Helper()
	if c.Note == "" {
		c.Note = "人工核对测试"
	}
	c.AcceptUnknown = true
	before := f.snapshot("v2_entry_assignment", "v2_dispatch_investigation_group", "v2_entry_routing", "v2_node_address_binding", "v2_entry_change", "v2_entry_maintenance")
	p := f.preview(c)
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment", "v2_dispatch_investigation_group", "v2_entry_routing", "v2_node_address_binding", "v2_entry_change", "v2_entry_maintenance")) {
		f.t.Fatal("preview mutated saved state", c.Action)
	}
	if p.Committed || p.ID != 0 || len(p.Revision) != 64 || len(p.Blocked) > 0 || p.Conflicts > 0 {
		f.t.Fatalf("unexpected preview %s %+v", c.Action, p)
	}
	f.calls++
	c.Revision = p.Revision
	c.Request = fmt.Sprintf("review-admin-request-%d", f.calls)
	c.Mode = "apply"
	res, err := f.s.ManageRoutes(f.ctx, c)
	if err != nil || res.ID <= 0 || !res.Committed || p.Changed != res.Changed || p.Total != res.Total || res.Revision != p.Revision {
		f.t.Fatalf("apply %s: %v %+v", c.Action, err, res)
	}
	again, err := f.s.ManageRoutes(f.ctx, c)
	if err != nil || !reflect.DeepEqual(res, again) {
		f.t.Fatalf("duplicate %s did not replay: %v %#v %#v", c.Action, err, res, again)
	}
	c.Name += "altered"
	if _, err = f.s.ManageRoutes(f.ctx, c); err == nil {
		f.t.Fatalf("same request with altered content executed for %s", c.Action)
	}
	return res
}
func (f *managementFixture) deny(c RouteCommand) {
	f.t.Helper()
	c.Mode = "preview"
	p, err := f.s.ManageRoutes(f.ctx, c)
	if err == nil && len(p.Blocked) == 0 {
		f.t.Fatalf("unexpectedly permitted %s %+v", c.Action, p)
	}
}
func (f *managementFixture) board(sid int64) RouteBoard {
	f.t.Helper()
	data, err := f.s.RoutePlanRead(f.ctx, "board", RouteQuery{Address: sid})
	if err != nil {
		f.t.Fatal(err)
	}
	return data.(RouteBoard)
}
func (f *managementFixture) members(q RouteQuery) RouteMembers {
	f.t.Helper()
	data, err := f.s.RoutePlanRead(f.ctx, "members", q)
	if err != nil {
		f.t.Fatal(err)
	}
	return data.(RouteMembers)
}
func (f *managementFixture) check(uid int64, key, source, host string) {
	f.t.Helper()
	list := f.members(RouteQuery{User: uid})
	if list.Total != 1 {
		f.t.Fatal("missing account", uid)
	}
	for _, r := range list.Items[0].Routes {
		if r.Node == key && r.Source == source && r.Host == host {
			return
		}
	}
	f.t.Fatal("unexpected route", uid, key, source, host, list)
}
func TestPostgresRouteAdminReassignAndProtect(t *testing.T) {
	f := startRouteAdmin(t)
	if _, err := f.s.ManageRoutes(f.splitIntegration.ctx, RouteCommand{Action: "automatic", Mode: "preview"}); err == nil {
		t.Fatal("anonymous management action allowed")
	}
	b := f.board(1)
	if len(b.Groups) != 1 || b.Groups[0].Total != 2 || b.Groups[0].Expected != 2 || b.Scopes[0].Defaults != 2 {
		t.Fatal(b)
	}
	f.check(5, "vmess-7", "group", "range.example")
	f.deny(RouteCommand{Action: "create", Address: 1, Host: "untested.example", Name: "no check"})
	f.deny(RouteCommand{Action: "create", Address: 1, Host: "range.example", Name: "reuse", AcceptUnknown: true, Note: "checked"})
	c := RouteCommand{Action: "move", Address: 1, Target: 405, Users: []int64{42, 42}, AcceptUnknown: true, Note: "checked"}
	p := f.preview(c)
	g := f.apply(RouteCommand{Action: "create", Address: 1, Host: "second.example", Name: "new", Policy: "smart"})
	if g.Group <= 0 {
		t.Fatal(g)
	}
	c.Mode = "apply"
	c.Request = "stale-version-is-not-allowed"
	c.Revision = p.Revision
	if _, err := f.s.ManageRoutes(f.ctx, c); err == nil {
		t.Fatal("stale preview committed")
	}
	v := f.apply(RouteCommand{Action: "move", Address: 1, Target: g.Group, Users: []int64{5, 15, 15, 9000}})
	if v.Changed != 2 || v.Skipped != 1 || v.Total != 2 {
		t.Fatal(v)
	}
	f.check(5, "vmess-7", "group", "second.example")
	f.deny(RouteCommand{Action: "archive", Address: 1, Group: g.Group})
	f.apply(RouteCommand{Action: "release", Address: 1, Group: g.Group, Users: []int64{15}})
	f.check(15, "vmess-7", "default", "base.example")
	q := RouteCommand{Action: "restore", Address: 1, Event: v.ID, Note: "未误覆盖", AcceptUnknown: true}
	preview := f.preview(q)
	if preview.Conflicts != 1 || len(preview.Blocked) == 0 {
		t.Fatal(preview)
	}
	q.Users = []int64{5}
	f.apply(q)
	f.check(5, "vmess-7", "group", "range.example")
	f.check(15, "vmess-7", "default", "base.example")
	f.apply(RouteCommand{Action: "archive", Address: 1, Group: g.Group})
	f.deny(RouteCommand{Action: "move", Address: 1, Target: g.Group, Users: []int64{42}})
	f.deny(RouteCommand{Action: "archive", Address: 1, Group: 405})
	f.deny(RouteCommand{Action: "scopeArchive", Address: 1})
	f.deny(RouteCommand{Action: "policy", Address: 1, Group: 405, Policy: "fixed"})
}
func TestPostgresRouteAdminGlobalAndCrossScope(t *testing.T) {
	f := startRouteAdmin(t)
	f.exec(`BEGIN; SET LOCAL forest.route_command='on';
  INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
   VALUES (8,'[1]','unbound','other.example','1888',1888,'1','tcp',1,1,1),(9,'[1]','hidden','hidden.example','1999',1999,'1','tcp',0,1,1),(10,'[2]','forbidden','other-plan.example','1000',1000,'1','tcp',1,1,1);
  SELECT setval(pg_get_serial_sequence('v2_node_address_group','id'),100,true);
  COMMIT`)
	second := f.apply(RouteCommand{Action: "scope", Name: "x5"}).Address
	if second == 0 {
		t.Fatal("no scope")
	}
	f.apply(RouteCommand{Action: "bind", Address: second, Nodes: []string{"vmess-8"}})
	g := f.apply(RouteCommand{Action: "create", Name: "x5 一组", Address: second, Host: "x5.example", Users: []int64{5}})
	f.check(5, "vmess-7", "group", "range.example")
	f.check(5, "vmess-8", "group", "x5.example")
	f.deny(RouteCommand{Action: "move", Address: 1, Target: g.Group, Users: []int64{5}})
	f.deny(RouteCommand{Action: "merge", Address: 1, Target: 405, Groups: []int64{g.Group}})
	ins := f.apply(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "local-test", IDs: []string{"5"}, Host: "every.example"}})
	if ins.Changed != 1 {
		t.Fatal(ins)
	}
	for _, sid := range []int64{1, second} {
		b := f.board(sid)
		x := b.Breakdown
		if x.Covered != 1 || x.Valid == 0 || x.Valid != x.Expected+x.Covered+x.Defaults+x.Unknown+x.Hidden {
			t.Fatalf("范围 %d 人数没有对齐 %+v", sid, x)
		}
		for filter, want := range map[string]int{"covered": x.Covered, "expected": x.Expected, "default": x.Defaults, "unknown": x.Unknown, "hidden": x.Hidden} {
			got := f.members(RouteQuery{Address: sid, Filter: filter, All: true})
			if got.Total != want || len(got.IDs) != want {
				t.Fatalf("范围 %d 分类 %s，列表 %d，统计 %d", sid, filter, got.Total, want)
			}
		}
	}
	if v := f.members(RouteQuery{User: 5}); len(v.Items) != 1 || len(v.Items[0].Routes) != 2 || len(v.Items[0].Under) != 2 {
		t.Fatal(v)
	}
	for _, node := range []string{"vmess-7", "vmess-8"} {
		f.check(5, node, "insider", "every.example")
	}
	f.deny(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "dup", IDs: []string{"5"}, Host: "duplicate.example"}, Note: "test", AcceptUnknown: true})
	move := f.apply(RouteCommand{Action: "release", Address: 1, Group: 405, Users: []int64{5}})
	if move.Later != 1 || move.Changed != 0 {
		t.Fatal("hidden assignment was counted as current", move)
	}
	f.apply(RouteCommand{Action: "insiderDelete", Group: ins.Group})
	f.check(5, "vmess-7", "default", "base.example")
	f.check(5, "vmess-8", "group", "x5.example")
	f.apply(RouteCommand{Action: "bind", Nodes: []string{"vmess-8"}})
	f.check(5, "vmess-8", "default", "other.example")
	f.apply(RouteCommand{Action: "bind", Address: second, Nodes: []string{"vmess-8"}})
	f.check(5, "vmess-8", "group", "x5.example")
	f.apply(RouteCommand{Action: "nodeHost", Nodes: []string{"vmess-8"}, Host: "batch.example"})
	f.check(5, "vmess-8", "group", "x5.example")
	f.check(42, "vmess-8", "default", "batch.example")
	if got := f.members(RouteQuery{Host: "batch.example", Unbound: true}); got.Total != 0 {
		t.Fatal(got)
	}
	if got := f.members(RouteQuery{Host: "batch.example", All: true, Valid: true}); got.Total != 3 || len(got.IDs) != 3 {
		t.Fatal(got)
	}
}
func TestPostgresRouteAdminTemporaryAndRestore(t *testing.T) {
	f := startRouteAdmin(t)
	temp := f.apply(RouteCommand{Action: "temporary", Address: 1, Group: 405, Host: "temporary.example", Hours: 6})
	if temp.Changed != 2 {
		t.Fatal(temp)
	}
	f.check(5, "vmess-7", "group", "temporary.example")
	f.deny(RouteCommand{Action: "release", Address: 1, Users: []int64{5}})
	f.apply(RouteCommand{Action: "extend", Address: 1, Group: 405, Hours: 1})
	f.apply(RouteCommand{Action: "mark", Address: 1, Event: temp.ID})
	if b := f.board(1); len(b.Events) != 1 || b.Events[0].Marked == 0 || b.Groups[0].NormalHost != "range.example" || b.Groups[0].Total != 2 {
		t.Fatal(b)
	}
	f.apply(RouteCommand{Action: "return", Address: 1, Group: 405})
	f.check(5, "vmess-7", "group", "range.example")
	f.apply(RouteCommand{Action: "dismiss", Address: 1, Event: temp.ID})
	split := f.apply(RouteCommand{Action: "split", Address: 1, Group: 405, Users: []int64{15}, Host: "observer.example"})
	if split.Group <= 0 || split.Group == 405 || split.Changed != 1 {
		t.Fatal(split)
	}
	f.deny(RouteCommand{Action: "restore", Event: split.ID, Note: "before mark"})
	f.apply(RouteCommand{Action: "mark", Event: split.ID})
	f.apply(RouteCommand{Action: "restore", Event: split.ID})
	f.check(15, "vmess-7", "group", "range.example")
	f.deny(RouteCommand{Action: "restore", Event: split.ID, Note: "repeat"})
	f.apply(RouteCommand{Action: "archive", Address: 1, Group: split.Group})
	f.apply(RouteCommand{Action: "temporary", Address: 1, Group: 405, Host: "keep.example", Hours: 2})
	f.apply(RouteCommand{Action: "keep", Address: 1, Group: 405})
	f.check(5, "vmess-7", "group", "keep.example")
	f.apply(RouteCommand{Action: "hold", Address: 1, Group: 405, Hours: 1})
	f.apply(RouteCommand{Action: "resume", Address: 1, Group: 405})
}
func TestPostgresRouteAdminMergeAndCleanup(t *testing.T) {
	f := startRouteAdmin(t)
	newGroup := f.apply(RouteCommand{Action: "create", Address: 1, Host: "new.example", Users: []int64{42, 150}, Policy: "smart", Name: "待合并"})
	m := f.apply(RouteCommand{Action: "merge", Address: 1, Target: 405, Groups: []int64{newGroup.Group}, Host: "merged.example"})
	if m.Total != 4 || m.Changed != 4 || len(f.board(1).Groups) != 1 {
		t.Fatal(m)
	}
	f.check(42, "vmess-7", "group", "merged.example")
	f.apply(RouteCommand{Action: "carrier", Name: "联通", Target: f.pid})
	if b := f.board(1); len(b.Carriers) != 1 || b.Carriers[0].Carrier != "联通" {
		t.Fatal(b.Carriers)
	}
	for _, stmt := range []string{`UPDATE v2_dispatch_investigation_group SET host='direct.example' WHERE id=405`, `UPDATE v2_node_address_rule SET enabled=0`, `UPDATE v2_server_vmess SET host='wrong.example' WHERE id=7`, `DELETE FROM v2_entry_assignment WHERE user_id=5`} {
		if _, err := f.db.Exec(stmt); err == nil {
			t.Fatalf("old writer bypassed preview for %s", stmt)
		}
	}
	f.exec(`DELETE FROM v2_user WHERE id=42`)
	if b := f.board(1); b.Groups[0].Total != 3 {
		t.Fatal("deleted ID retained", b.Groups)
	}
}
func TestPostgresRouteAdminMigrationAndReversal(t *testing.T) {
	f := newSplitIntegration(t)
	if err := f.s.ensureInvestigation(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope)
 VALUES(401,401,'explicit','observation','range.example',0,1,1,'business'),(402,402,'old global','observation','old-global.example',0,1,1,'global');
 INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(15,402,1);
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(401,'range.example',15,401),(401,'range.example',42,401);
 INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at) VALUES(1,1,'[]',1);
 INSERT INTO v2_entry_scope_member(address_id,user_id,link_id,old_rule_id) SELECT 1,user_id,link_id,1 FROM v2_dispatch_investigation_member WHERE group_id=401`)
	if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{}); err == nil {
		t.Fatal("global without destination accepted")
	}
	stable := []string{"v2_dispatch_global_member", "v2_entry_scope_member", "v2_dispatch_investigation_group", "v2_entry_assignment", "v2_entry_routing"}
	before := f.snapshot(stable...)
	p, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p.Applied || p.Assignments != 2 || p.Overlap != 1 || p.Effective.Changed != 0 || p.Effective.Before != 4 || !reflect.DeepEqual(before, f.snapshot(stable...)) {
		t.Fatal(p)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, Confirm: strings.Repeat("x", 64)}); err == nil {
		t.Fatal("unreviewed baseline committed")
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, Confirm: p.Revision}); err != nil {
		t.Fatal(err)
	}
	if err = postgres.EnsureNodeAddressSchema(f.ctx, f.db); err != nil {
		t.Fatal("startup", err)
	}
	res, err := u.RouteDecisions(f.ctx, f.db, time.Now().Unix(), []int64{15}, nil)
	if err != nil || len(res) != 1 || res[0].Group != 402 {
		t.Fatalf("overlap %v %#v", err, res)
	}
	rev, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true})
	if err != nil {
		t.Fatal(err)
	}
	if rev.Effective.Before != 4 || rev.Effective.After != 4 || rev.Effective.Members == 0 {
		t.Fatal("missing reverse comparison", rev)
	}
	f.exec(`UPDATE v2_user SET banned=1 WHERE id=15`)
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true, Confirm: rev.Revision}); err == nil {
		t.Fatal("stale subscription audit confirmed a rollback")
	}
	f.exec(`UPDATE v2_user SET banned=0 WHERE id=15`)
	rev, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true, Confirm: rev.Revision}); err != nil {
		t.Fatal(err)
	}
	var active bool
	if err = f.db.QueryRow(`SELECT enabled FROM v2_entry_routing`).Scan(&active); err != nil || active {
		t.Fatal(err)
	}
	p, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, Confirm: p.Revision}); err != nil {
		t.Fatal(err)
	}
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 789)}
	a.apply(RouteCommand{Action: "release", Address: 1, Group: 402, Users: []int64{15}})
	a.check(15, "vmess-7", "default", "base.example")
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true}); err == nil {
		t.Fatal("reversal overwrote a newer edit")
	}
}
func TestPostgresRouteAdminReceiptDeduplication(t *testing.T) {
	f := startRouteAdmin(t)
	at := time.Now().Unix()
	f.exec(`INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,epoch,source,host,port,delivered_at,precise)
 SELECT 5,'vmess-7',1,405,1,'group','range.example',18443,$1::bigint-i,true FROM generate_series(1,4) i`, at)
	f.exec(`INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,epoch,source,host,port,delivered_at,precise)
 VALUES (15,'vmess-7',1,405,0,'group','range.example',18443,$1,true)`, at)
	b := f.board(1)
	if b.Groups[0].Actual != 1 {
		t.Fatal("counts were not deduplicated", b.Groups)
	}
	m := f.members(RouteQuery{User: 5})
	if len(m.Items) != 1 || len(m.Items[0].Receipts) != 1 || m.Items[0].Actual != 4 || m.Items[0].Receipts[0].Count != 4 {
		t.Fatal(m)
	}
	q := RouteQuery{Host: "RANGE.EXAMPLE.", Valid: true, Filter: "actual", All: true}
	if got := f.members(q); got.Total != 1 || got.IDs[0] != 5 {
		t.Fatal(got)
	}
	f.exec(`UPDATE v2_user SET expired_at=1 WHERE id=5`)
	if got := f.members(q); got.Total != 0 {
		t.Fatal("expired subscriber counted as currently valid", got)
	}
}
func TestRouteComparisonCategories(t *testing.T) {
	cases := []struct {
		rule string
		a, b comparedRoute
		want bool
	}{
		{"hidden", comparedRoute{}, comparedRoute{}, false},
		{"host", comparedRoute{Host: "a"}, comparedRoute{Host: "b"}, true},
		{"group", comparedRoute{Host: "a", Group: 1}, comparedRoute{Host: "a", Group: 2}, false},
	}
	for _, tt := range cases {
		t.Run(tt.rule, func(t *testing.T) {
			row := func(r comparedRoute) u.RouteDecision {
				return u.RouteDecision{User: 1, Node: "a-1", Group: r.Group, Host: r.Host}
			}
			v, err := compareRouteMigration([]u.RouteDecision{row(tt.a)}, []u.RouteDecision{row(tt.b)}, map[int64]bool{1: true})
			if err != nil || (v.Changed == 1) != tt.want {
				t.Fatal(v, err)
			}
		})
	}
}
