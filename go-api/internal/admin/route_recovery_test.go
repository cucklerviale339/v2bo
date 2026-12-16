package admin

import (
	"forest/go-api/internal/platform/postgres"
	"strings"
	"testing"
	"time"
)

func TestPostgresRouteUndoNestedSplitsIndependently(t *testing.T) {
	f := startRouteAdmin(t)
	a := f.apply(RouteCommand{Action: "split", Address: 1, Group: 405, Host: "first-child.example", Users: []int64{5, 15}})
	b := f.apply(RouteCommand{Action: "split", Address: 1, Group: a.Group, Host: "child.example", Users: []int64{5, 15}})
	f.apply(RouteCommand{Action: "mark", Event: b.ID})
	f.apply(RouteCommand{Action: "restore", Event: b.ID, Users: []int64{5}})
	f.apply(RouteCommand{Action: "mark", Event: a.ID})
	r := f.preview(RouteCommand{Action: "restore", Event: a.ID, AcceptUnknown: true, Note: "核对服务器故障"})
	if r.Conflicts != 1 || r.Changed != 1 {
		t.Fatal(r)
	}
	f.apply(RouteCommand{Action: "restore", Event: a.ID, Users: []int64{5}})
	f.check(5, "vmess-7", "group", "range.example")
	f.check(15, "vmess-7", "group", "child.example")
	f.apply(RouteCommand{Action: "restore", Event: b.ID, Users: []int64{15}})
	f.apply(RouteCommand{Action: "restore", Event: a.ID, Users: []int64{15}})
	f.check(15, "vmess-7", "group", "range.example")
	var restored, manual int
	if err := f.db.QueryRow(`SELECT count(*) FILTER (WHERE c.command='split' AND m.restored_by>0),
 count(*) FILTER (WHERE c.command='restore' AND m.restored_by>0) FROM v2_entry_change_member m JOIN v2_entry_change c ON c.id=m.change_id`).Scan(&restored, &manual); err != nil || restored != 4 || manual != 0 {
		t.Fatal(restored, manual, err)
	}
}
func TestRouteRejectOrphanedInverseAndManualDetour(t *testing.T) {
	a := routeRecovery{action: "split", change: 2, previous: 1, following: 2, oldVersion: 1, newVersion: 2}
	b := routeRecovery{action: "split", change: 3, previous: 2, following: 3, oldVersion: 2, newVersion: 3, restored: 5, closed: 8}
	c := routeRecovery{action: "restore", change: 5, sourceEvent: 3, previous: 3, following: 2, oldVersion: 3, newVersion: 4, actor: 111}
	current := routeAssignment{group: 2, version: 4}
	if reason := validateRouteChain([]routeRecovery{a, b, c}, current, 2); reason != "" {
		t.Fatal(reason)
	}
	for _, mutate := range []func(*routeRecovery, *routeRecovery){
		func(b, c *routeRecovery) { b.restored = 0 }, func(b, c *routeRecovery) { c.sourceEvent = 9 },
		func(b, c *routeRecovery) { b.actor = 111; b.action = "move" }, func(b, c *routeRecovery) { b.oldVersion = 0 },
		func(b, c *routeRecovery) { c.newVersion = 6 },
	} {
		x, y := b, c
		mutate(&x, &y)
		if reason := validateRouteChain([]routeRecovery{a, x, y}, current, 2); reason == "" {
			t.Fatalf("invalid inverse %+v %+v", x, y)
		}
	}
}
func TestPostgresRoutePreviewRequiresSameReturnHost(t *testing.T) {
	f := startRouteAdmin(t)
	if err := postgres.EnsureSubscribeAccessSchema(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_server_vmess SET host='ios.example(Uios),desktop.example' WHERE id=7`)
	now := time.Now().Unix()
	f.exec(`INSERT INTO v2_subscribe_access_log(user_id,user_agent,accessed_at,created_at) VALUES (5,'ios',$1,$1)`, now-12*86400)
	c := RouteCommand{Action: "release", Address: 1, Users: []int64{5}, Note: "人工核对", AcceptUnknown: true}
	p := f.preview(c)
	if len(p.Items) != 1 || !strings.Contains(p.Items[0].After, "ios.example") {
		t.Fatal(p)
	}
	f.exec(`INSERT INTO v2_entry_client_sample(user_id,epoch,channel,user_agent,delivered_at,receipt_id,completed_ns)
   VALUES(5,1,'app','desktop',$1,873,100)`, now-1)
	c.Mode, c.Revision, c.Request = "apply", p.Revision, "changed-client-test"
	if _, err := f.s.ManageRoutes(f.ctx, c); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatal("rerouted without refreshed preview", err)
	}
	f.check(5, "vmess-7", "group", "range.example")
}
func TestPostgresRouteCanPauseHeldReceiver(t *testing.T) {
	f := startRouteAdmin(t)
	f.apply(RouteCommand{Action: "hold", Address: 1, Group: 405, Hours: 4})
	f.apply(RouteCommand{Action: "settings", Address: 1, Target: 405, Enabled: false})
	if v := f.board(1).Scopes[0]; v.Enabled || v.ReceiveGroup != 405 {
		t.Fatal(v)
	}
	f.deny(RouteCommand{Action: "settings", Address: 1, Target: 405, Enabled: true})
}
