package admin

import (
	"strings"
	"testing"

	"forest/go-api/internal/platform/postgres"
)

func expectRouteDestinationBlock(t *testing.T, f *managementFixture, c RouteCommand, text string) {
	t.Helper()
	c.Note = "已人工检查，缺少数据允许提交，已知失败必须阻止"
	c.AcceptUnknown = true
	result := f.preview(c)
	if !strings.Contains(strings.Join(result.Blocked, " "), text) {
		t.Fatalf("expected %s to report %q, got %+v", c.Action, text, result)
	}
}

func TestPostgresRouteDefaultAndGroupReservationChanges(t *testing.T) {
	f := startRouteAdmin(t)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.pool("192.0.2.201", "192.0.2.202")
	now, _ := addressClock()
	f.exec(`INSERT INTO v2_entry_cooldown(host,released_at,until_at) VALUES('192.0.2.201',$1::bigint,$1::bigint+1200)`, now)
	f.exec(`INSERT INTO v2_entry_receipt(user_id,epoch,host,port,delivered_at) VALUES(15,1,'192.0.2.202',18443,$1)`, now-5)
	node := RouteCommand{Action: "nodeHost", Nodes: []string{"vmess-7"}, Host: "range.example"}
	expectRouteDestinationBlock(t, f, node, "共用")
	node.Host = "192.0.2.42"
	expectRouteDestinationBlock(t, f, node, "共用")
	for _, host := range []string{"192.0.2.201", "192.0.2.202"} {
		node.Host = host
		if p := f.preview(node); len(p.Blocked) != 0 {
			t.Fatal("idle pool IP blocked by previous timer or receipt", p)
		}
	}
	save := RouteCommand{Action: "serverSave", Server: &RouteServer{Type: "vmess", ID: 7, Values: map[string]any{
		"name": "original node", "host": "base.example(Uios),range.example", "port": "18443", "server_port": float64(443),
		"rate": "1", "group_id": []any{float64(1)}, "tls": float64(0), "network": "tcp",
	}}}
	expectRouteDestinationBlock(t, f, save, "共用")
	save.AcceptUnknown, save.Note = true, "已核对条件分支"
	save.Server.Values["host"] = "base.example(Uios),192.0.2.201"
	if p := f.preview(save); len(p.Blocked) != 0 {
		t.Fatal("released IP not available as conditional default", p)
	}
	f.exec(`INSERT INTO v2_entry_cooldown(host,released_at,until_at) VALUES('192.0.2.203',$1::bigint,$1::bigint+1200)`, now)
	save.Server.Values["host"] = "base.example(Uios),192.0.2.203"
	expectRouteDestinationBlock(t, f, save, "冷却")
	// Preserving a branch, including one shared with another resource, should
	// not trigger a second confirmation for a label-only edit.
	save.Server.Values["host"] = "base.example(Uios),range.example"
	save.Shared = true
	f.apply(save)
	save.Shared = false
	save.Server.Values["name"] = "renamed"
	f.apply(save)

	second := f.apply(RouteCommand{Action: "create", Address: 1, Name: "second", Host: "second.example"}).Group
	mixed := RouteCommand{Action: "host", Address: 1, Group: 405, Groups: []int64{second}, Host: "fresh.example"}
	expectRouteDestinationBlock(t, f, mixed, "共用")
	mixed.Groups = []int64{405, 405}
	f.apply(mixed)
	var cooling bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_cooldown WHERE host='range.example')`).Scan(&cooling); err != nil || cooling {
		t.Fatal("group released a host still configured as a node default", cooling, err)
	}
}

func TestPostgresRouteBatchDefaultAndCooldown(t *testing.T) {
	f := startRouteAdmin(t)
	scopedFixtureEdit(t, f.splitIntegration, `INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
  VALUES(8,'[1]','second node','unused.example','18443',443,'1','tcp',1,1,1)`)
	c := RouteCommand{Action: "nodeHost", Nodes: []string{"vmess-7", "vmess-8"}, Host: "fresh.example"}
	expectRouteDestinationBlock(t, f, c, "共用")
	c.Shared = true
	f.apply(c)
	// A host is cooling only after its last reference disappears.
	c.Nodes = []string{"vmess-8"}
	c.Host = "base.example"
	expectRouteDestinationBlock(t, f, c, "冷却")
	c.Host = "second.example"
	c.Shared = false
	f.apply(c)
	var cooling bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_cooldown WHERE host='fresh.example')`).Scan(&cooling); err != nil || cooling {
		t.Fatal("still used default was cooled", cooling, err)
	}
}

func TestPostgresRouteFallbackChecksEveryReachableClientBranch(t *testing.T) {
	f := startRouteAdmin(t)
	if err := postgres.EnsureSubscribeAccessSchema(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	ins := f.apply(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "global assignment", IDs: []string{"42"}, Host: "specified.example"}})
	assigned := f.apply(RouteCommand{Action: "move", Address: 1, Target: 405, Users: []int64{150}})
	f.pool("192.0.2.203")
	f.exec(`UPDATE v2_dispatch_check_binding SET success=false`)
	now, _ := addressClock()
	f.exec(`INSERT INTO v2_subscribe_access_log(user_id,user_agent,accessed_at,created_at)
  SELECT id,'ios',$1,$1 FROM unnest(ARRAY[5,42,150]) id`, now-2)
	// The most recent client for #5 sees exactly the same host before and after
	// release. #15 has no sample. Both can switch to a failing desktop route.
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_server_vmess SET host='range.example(Uios),192.0.2.203' WHERE id=7`)
	for _, c := range []RouteCommand{
		{Action: "release", Address: 1, Group: 405, Users: []int64{5}},
		{Action: "release", Address: 1, Group: 405, Users: []int64{15}},
		{Action: "bind", Nodes: []string{"vmess-7"}},
		{Action: "insiderDelete", Group: ins.Group},
		{Action: "restore", Event: assigned.ID},
	} {
		expectRouteDestinationBlock(t, f, c, "192.0.2.203")
	}
	// The failed branch applies to a different plan. Do not block this account.
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_server_vmess SET host='192.0.2.203(P2-9),base.example' WHERE id=7`)
	f.apply(RouteCommand{Action: "release", Address: 1, Group: 405, Users: []int64{5}})
	f.check(5, "vmess-7", "default", "base.example")
}

func TestPostgresRouteDeferredAssignmentChecksDestination(t *testing.T) {
	f := startRouteAdmin(t)
	f.apply(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "covered", IDs: []string{"42"}, Host: "specified.example"}})
	f.exec(`UPDATE v2_user SET expired_at=1 WHERE id=150`)
	f.pool("192.0.2.204")
	f.exec(`UPDATE v2_dispatch_check_binding SET success=false`)
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_dispatch_investigation_group SET host='192.0.2.204' WHERE id=405`)
	for _, uid := range []int64{42, 150} {
		expectRouteDestinationBlock(t, f, RouteCommand{Action: "move", Address: 1, Target: 405, Users: []int64{uid}}, "192.0.2.204")
	}
}

func TestPostgresRouteGlobalReferencesWithoutSubscribers(t *testing.T) {
	f := startRouteAdmin(t)
	scopedFixtureEdit(t, f.splitIntegration, `INSERT INTO v2_insider_rule(id,host,match_user_ids,extra_nodes,extra_nodes_position,enabled,created_at,updated_at) VALUES
  (901,'disabled.example','["99991"]','["trojan://example@unused.example:18443#test"]','before',0,1,1),
  (902,'future.example','["99992"]','["trojan://example@added.example:18443#test"]','before',1,1,1)`)
	expected := map[string]int64{"disabled.example": 901, "future.example": 902, "added.example": 902}
	for _, ref := range f.board(1).References {
		if ref.Rule != 901 && ref.Rule != 902 {
			continue
		}
		if ref.Rule != expected[ref.Host] || ref.Users != 0 || ref.Actual != 0 || !ref.Configured ||
			(ref.Source == "extra") != (ref.Host == "added.example") {
			t.Fatal("incorrect reservation", ref)
		}
		delete(expected, ref.Host)
	}
	if len(expected) != 0 {
		t.Fatal("missing configured references", expected)
	}
	for _, host := range []string{"disabled.example", "future.example", "added.example"} {
		expectRouteDestinationBlock(t, f, RouteCommand{Action: "nodeHost", Nodes: []string{"vmess-7"}, Host: host}, "共用")
	}
}
