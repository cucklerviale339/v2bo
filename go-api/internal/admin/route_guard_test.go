package admin

import (
	u "forest/go-api/internal/user"
	"strings"
	"testing"
)

func TestRoutePreviewCountsAdditionalPortsAndContent(t *testing.T) {
	for _, tc := range []struct{ port, name, profile, reason string }{
		{"443,9443", "name", "A", "端口变化"},
		{"443,8443", "other", "A", "名称或协议"},
		{"443,8443", "name", "B", "名称或协议"},
	} {
		makeView := func(port, name, profile string) *routeSnapshot {
			return &routeSnapshot{nodes: map[string]*RouteNode{"hysteria-4": {Key: "hysteria-4", Name: name, Port: port, profile: profile}},
				users: map[int64]routeAccount{5: {id: 5, valid: true}, 6: {id: 6, valid: true}, 7: {id: 7}},
				results: map[int64][]u.RouteDecision{
					5: {{Source: "group", Group: 45, Node: "hysteria-4", Host: "ordinary.example", Port: 443}},
					6: {{Source: "insider", Rule: 5, Node: "hysteria-4", Host: "special.example", Port: 443}},
				}}
		}
		e := routeEdit{pre: makeView("443,8443", "name", "A"), command: RouteCommand{Action: "serverSave"}, selected: map[int64]bool{}, affectedNodes: map[string]bool{"hysteria-4": true}}
		if err := e.compare(makeView(tc.port, tc.name, tc.profile)); err != nil || e.result.Changed != 2 || !strings.Contains(e.result.Items[0].Reason, tc.reason) {
			t.Fatal(tc, err, e.result)
		}
		if tc.port == "443,9443" && !strings.Contains(e.result.Items[0].After, "9443") {
			t.Fatal(e.result)
		}
	}
}

func TestPostgresRouteInvisibleClientFallbackHealth(t *testing.T) {
	f := startRouteAdmin(t)
	now, _ := addressClock()
	f.pool("192.0.2.208")
	f.exec(`UPDATE v2_dispatch_check_binding SET success=false`)
	f.exec(`INSERT INTO v2_entry_client_sample(user_id,epoch,channel,user_agent,delivered_at,receipt_id,completed_ns)
  VALUES(5,1,'app','desktop',$1,45,1)`, now-1)
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_server_vmess SET host='192.0.2.208(Uios)' WHERE id=7`)
	// This account's latest client cannot see the node. The next iOS
	// request could receive it, so releasing the user still requires checks.
	if m := f.members(RouteQuery{User: 5}); len(m.Items) != 1 || len(m.Items[0].Routes) != 0 {
		t.Fatal(m)
	}
	expectRouteDestinationBlock(t, f, RouteCommand{Action: "release", Address: 1, Group: 405, Users: []int64{5}}, "192.0.2.208")
}

func TestPostgresScopedAccessLogAloneCannotCauseSplit(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	addScopedClientNode(t, f, at)
	f.exec(`DELETE FROM v2_entry_receipt WHERE group_id=405;DELETE FROM v2_entry_client_sample`)
	f.exec(`INSERT INTO v2_subscribe_access_log(user_id,user_agent,accessed_at,created_at) VALUES(15,'ios',$1,$1)`, at-720)
	c := scopedAutoPlan(t, f, true)
	if c != nil && (c.Action != "temporary" || len(c.Users) > 0) {
		t.Fatal("access log used as delivery proof", c)
	}
}
