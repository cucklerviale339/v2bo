package admin

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	u "forest/go-api/internal/user"
)

func TestPostgresRouteSelectionRespectsCurrentRoster(t *testing.T) {
	f := startRouteAdmin(t)
	f.exec(`UPDATE v2_user SET email='Five@example.invalid' WHERE id=5;
 UPDATE v2_user SET email='expired@example.invalid',expired_at=1 WHERE id=15;
 UPDATE v2_user SET email='unassigned@example.invalid' WHERE id=42`)
	args := RouteQuery{Address: 1, Valid: true, Selection: []string{"#5", "5", "FIVE@example.invalid", "15", "expired@example.invalid", "UNASSIGNED@example.invalid", "fake", "9999999"}}
	before := f.snapshot("v2_entry_assignment", "v2_entry_change")
	lookup := func() RouteSelection {
		t.Helper()
		v, err := f.s.RoutePlanRead(f.ctx, "selection", args)
		if err != nil {
			t.Fatal(err)
		}
		return v.(RouteSelection)
	}
	if r := lookup(); !slices.Equal(r.IDs, []int64{5, 42}) || r.Assigned != 1 || !slices.Equal(r.Missing, []string{"15", "expired@example.invalid", "fake", "9999999"}) {
		t.Fatal(r)
	}
	args.Valid = false
	if r := lookup(); !slices.Equal(r.IDs, []int64{5, 15, 42}) || r.Assigned != 2 || len(r.Missing) != 2 {
		t.Fatal(r)
	}
	for _, v := range []RouteQuery{{Address: 9999, Selection: []string{"5"}}, {Address: 1, Selection: []string{""}}, {Address: 1, Selection: make([]string, 50001)}} {
		if _, err := f.s.RoutePlanRead(f.ctx, "selection", v); err == nil {
			t.Fatal("invalid roster accepted")
		}
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment", "v2_entry_change")) {
		t.Fatal("selection changed assignments")
	}
}

func TestRouteKnownGlobalResultWinsOverMissingClient(t *testing.T) {
	p := routeSnapshot{users: map[int64]routeAccount{5: {id: 5, valid: true}}, results: map[int64][]u.RouteDecision{5: {
		{Address: 1, Unknown: true}, {Address: 1, Source: "insider", Host: "specified.example", Rule: 1},
	}}}
	if status, _ := p.status(1, 5); status != "covered" {
		t.Fatal(status)
	}
	p.results[5] = p.results[5][:1]
	if status, _ := p.status(1, 5); status != "unknown" {
		t.Fatal(status)
	}
}

func TestRoutePortListValidationAndMonitorCoverage(t *testing.T) {
	for _, raw := range []string{"", "0", "90000", "443,0", "1,,2", "443,abc", "-1", "443-0", "3-4-5", "1:65536"} {
		if u.ValidRoutePorts(raw) {
			t.Fatal("invalid list accepted", raw)
		}
	}
	for _, raw := range []string{"443", "443,8443", " 443, 8443:8445 ", "60000-65535"} {
		if !u.ValidRoutePorts(raw) {
			t.Fatal("valid list rejected", raw)
		}
	}
	if got := routeServingPorts("443,445:443, 8443"); !slices.Equal(got, []int64{443, 444, 445, 8443}) {
		t.Fatal(got)
	}
	if got := routeServingPorts("60000-65535"); !slices.Equal(got, []int64{0, 60000, 65535}) {
		t.Fatal("large ranges must stay unknown", got)
	}
}

func TestPostgresRouteInvalidPortsCannotEnterCutoverOrEditor(t *testing.T) {
	f := newSplitIntegration(t)
	if err := f.s.ensureInvestigation(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE v2_server_vmess SET port='443,65536' WHERE id=7`)
	if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1}); err == nil || !strings.Contains(err.Error(), "vmess-7") || !strings.Contains(err.Error(), "端口") {
		t.Fatal(err)
	}
	x := startRouteAdmin(t)
	cmd := RouteCommand{Mode: "preview", Action: "serverSave", AcceptUnknown: true, Note: "无效端口", Server: &RouteServer{Type: "vmess", ID: 7, Values: map[string]any{
		"name": "edit", "host": "base.example", "port": "443,0", "server_port": float64(443), "rate": "1", "group_id": []any{float64(1)}, "tls": float64(0), "network": "tcp",
	}}}
	if _, err := x.s.ManageRoutes(x.ctx, cmd); err == nil || !strings.Contains(err.Error(), "端口") {
		t.Fatal(err)
	}
}

func TestPostgresRouteDownloadableOutsideReportingQuota(t *testing.T) {
	f := startRouteAdmin(t)
	ins := f.apply(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "global", IDs: []string{"5"}, Host: "specified.example"}})
	f.exec(`UPDATE v2_user SET u=transfer_enable,d=0 WHERE id=5`)
	b := f.board(1)
	if b.Breakdown.Covered != 0 || b.Breakdown.Valid != 3 || b.Groups[0].Inactive != 1 {
		t.Fatal(b.Breakdown, b.Groups)
	}
	user := f.members(RouteQuery{User: 5}).Items[0]
	if user.Valid || !user.Downloadable || user.Status != "inactive" || len(user.Routes) != 1 || user.Routes[0].Host != "specified.example" || len(user.Under) != 1 || user.Under[0].Host != "range.example" {
		t.Fatal(user)
	}
	c := RouteCommand{Action: "insiderDelete", Group: ins.Group, AcceptUnknown: true, Note: "回到分组"}
	change := f.preview(c)
	if change.Changed != 1 || change.Later != 0 || !strings.Contains(change.Items[0].Reason, "仍可获取配置") {
		t.Fatal(change)
	}
	f.pool("192.0.2.211")
	f.exec(`UPDATE v2_dispatch_check_binding SET success=false`)
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_dispatch_investigation_group SET host='192.0.2.211' WHERE id=405`)
	expectRouteDestinationBlock(t, f, c, "192.0.2.211")
	f.exec(`UPDATE v2_user SET expired_at=1 WHERE id=5`)
	user = f.members(RouteQuery{User: 5}).Items[0]
	if user.Downloadable || len(user.Routes)+len(user.Under) != 0 {
		t.Fatal(user)
	}
}

func TestPostgresRouteReplaceTemporaryDuringSecondOutage(t *testing.T) {
	f := startRouteAdmin(t)
	f.pool("192.0.2.212", "192.0.2.213", "192.0.2.214")
	f.apply(RouteCommand{Action: "hold", Address: 1, Group: 405, Hours: 1, Note: "第一轮维护"})
	snapshot := func() string {
		t.Helper()
		var state string
		if err := f.db.QueryRow(`SELECT (to_jsonb(m)-'note'-'review_at')::text FROM v2_entry_maintenance m WHERE group_id=405`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	original := snapshot()
	start := f.apply(RouteCommand{Action: "temporary", Address: 1, Group: 405, Host: "192.0.2.212", Hours: 2})
	f.apply(RouteCommand{Action: "mark", Address: 1, Event: start.ID})
	f.exec(`UPDATE v2_dispatch_check_binding SET success=false WHERE target_id IN (SELECT id FROM v2_dispatch_check_target WHERE host IN ('192.0.2.212','192.0.2.214'))`)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.exec(`UPDATE v2_dispatch_monitor_state SET success=false WHERE monitor_id IN (SELECT id FROM v2_dispatch_monitor WHERE host='range.example')`)
	f.deny(RouteCommand{Action: "keep", Address: 1, Group: 405, AcceptUnknown: true, Note: "失败不可接管"})
	f.deny(RouteCommand{Action: "return", Address: 1, Group: 405, AcceptUnknown: true, Note: "失败不可回切"})
	c := RouteCommand{Action: "temporary", Address: 1, Group: 405, Hours: 3, AcceptUnknown: true, Note: "备用再次故障"}
	for _, denied := range []string{"range.example", "192.0.2.212", "192.0.2.214"} {
		c.Host = denied
		f.deny(c)
	}
	c.Host = "192.0.2.213"
	roster := f.snapshot("v2_entry_assignment")
	change := f.apply(c)
	if !reflect.DeepEqual(roster, f.snapshot("v2_entry_assignment")) || original != snapshot() || change.Changed != 2 {
		t.Fatal("maintenance or roster lost", change)
	}
	f.check(15, "vmess-7", "group", "192.0.2.213")
	var valid bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_cooldown WHERE host='192.0.2.212')
   AND EXISTS(SELECT FROM v2_entry_change WHERE id=$1 AND marked_at>0 AND closed_at=0)
   AND EXISTS(SELECT FROM v2_entry_change WHERE id=$2 AND summary->>'from'='192.0.2.212' AND summary->>'to'='192.0.2.213')
   AND EXISTS(SELECT FROM v2_entry_maintenance WHERE group_id=405 AND note='备用再次故障' AND review_at>started_at+7200)`, start.ID, change.ID).Scan(&valid); err != nil || !valid {
		t.Fatal("incident, previous host or review lost", err)
	}
	f.report(f.pid, f.tasks(f.pid)["range.example"], 2, 1, 0)
	f.apply(RouteCommand{Action: "return", Address: 1, Group: 405})
	f.check(5, "vmess-7", "group", "range.example")
}
