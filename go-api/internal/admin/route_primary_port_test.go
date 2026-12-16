package admin

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	u "forest/go-api/internal/user"
)

// A single entry serves distinct client ports, a list, and a wide range.
// None of the client ports are the configured primary check (18443).
func scopedServicePorts(t *testing.T, f *splitIntegration) {
	t.Helper()
	scopedFixtureEdit(t, f, `UPDATE v2_server_vmess SET port='8443,9443' WHERE id=7;
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','range node','base.example','60000-65535',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
 VALUES(1,'vmess',8,1,1)`)
}

func expectServicePorts(t *testing.T, f *managementFixture, user int64, host string) {
	t.Helper()
	m := f.members(RouteQuery{User: user})
	if len(m.Items) != 1 || len(m.Items[0].Routes) != 2 {
		t.Fatal("unexpected subscription", m)
	}
	want := map[string]int64{"vmess-7": 8443, "vmess-8": 60000}
	for _, r := range m.Items[0].Routes {
		if r.Host != host || r.Port != want[r.Node] || r.Unknown {
			t.Fatal("entry selection rewrote service port or host", r)
		}
		delete(want, r.Node)
	}
	if len(want) != 0 {
		t.Fatal("missing service node", want)
	}
	// Exercise the subscription renderer as well as the administrative
	// projection. A random range may render anywhere inside the range.
	s := u.NewDBService(f.s.cfg, f.db)
	request := u.WithAddressTrace(f.ctx)
	servers, err := s.Servers(request, user, "test")
	if err != nil || len(servers) != 2 {
		t.Fatal("rendered subscription", len(servers), err)
	}
	var receipts []u.RouteReceipt
	for _, server := range servers {
		d, ok := u.RouteTraceOf(request, server)
		if !ok || d.Host != host || fmt.Sprint(server["host"]) != host || d.Port != server["port"] ||
			!(d.Node == "vmess-7" && d.Port == 8443 || d.Node == "vmess-8" && d.Port >= 60000 && d.Port <= 65535) {
			t.Fatal("unexpected port in rendered subscription", d)
		}
		receipts = append(receipts, d.Receipt(true))
	}
	if err = s.RecordRouteDelivery(request, user, receipts); err != nil {
		t.Fatal(err)
	}
	for _, r := range receipts {
		var port int64
		if err = f.db.QueryRow(`SELECT port FROM v2_entry_receipt
 WHERE user_id=$1 AND node=$2 AND host=$3 AND precise ORDER BY id DESC LIMIT 1`, user, r.Node, host).Scan(&port); err != nil || port != r.Port {
			t.Fatal("receipt lost rendered port", r.Node, port, r.Port, err)
		}
	}
}

func TestPostgresScopedPrimaryPortManualPreviewBindsPort(t *testing.T) {
	f := startRouteAdmin(t)
	f.poolAtPort(23130, "192.0.2.231")
	f.poolAtPort(23135, "192.0.2.231")
	c := RouteCommand{Action: "host", Address: 1, Group: 405, Host: "192.0.2.231"}
	preview := f.preview(c)
	if len(preview.Blocked) != 0 || len(preview.Revision) != 64 {
		t.Fatal(preview)
	}
	f.exec(`UPDATE v2_dispatch_check_binding SET sequence=sequence+1,streak=streak+1`)
	if again := f.preview(c); again.Revision != preview.Revision {
		t.Fatal("new healthy samples invalidated the preview")
	}
	f.exec(`UPDATE v2_dispatch_check_target SET sort=10 WHERE port=23130 AND kind='pool'`)
	c.Mode, c.Revision, c.Request = "apply", preview.Revision, "manual-port-drift-test"
	if _, err := f.s.ManageRoutes(f.ctx, c); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatal("primary check changed after preview", err)
	}
	f.check(15, "vmess-7", "group", "range.example")
}

func TestPostgresScopedPrimaryPortManualAndBoard(t *testing.T) {
	f := startRouteAdmin(t)
	scopedServicePorts(t, f.splitIntegration)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.poolAtPort(23135, "192.0.2.231")
	b := f.board(1)
	if len(b.Groups) != 1 || b.Groups[0].Health != "healthy" || b.Groups[0].CheckPort != 18443 {
		t.Fatal("group required service port coverage", b.Groups)
	}
	var found bool
	for _, r := range b.References {
		if r.Group == 405 && r.Host == "range.example" {
			found = r.CheckPort == 18443 && r.Health == "healthy" && r.Nodes == 2
		}
	}
	if !found {
		t.Fatal("missing primary or node count in address references", b.References)
	}
	for _, c := range []RouteCommand{
		{Action: "host", Address: 1, Group: 405, Host: "192.0.2.231"},
		{Action: "move", Address: 1, Target: 405, Users: []int64{42}},
		{Action: "release", Address: 1, Group: 405, Users: []int64{15}},
		{Action: "nodeHost", Nodes: []string{"vmess-7"}, Host: "192.0.2.231"},
		{Action: "feedbackCreate", Name: "feedback", Host: "192.0.2.231"},
		{Action: "insider", Insider: &RouteInsider{Name: "global", IDs: []string{"15"}, Host: "192.0.2.231"}},
	} {
		if p := f.preview(c); len(p.Blocked) != 0 || len(p.Revision) != 64 || strings.Contains(strings.Join(p.Warnings, " "), "证据不足") {
			t.Fatal("a healthy primary should not require a manual override", c.Action, p)
		}
	}
	f.apply(RouteCommand{Action: "host", Address: 1, Group: 405, Host: "192.0.2.231"})
	expectServicePorts(t, f, 15, "192.0.2.231")
	if g := f.board(1).Groups[0]; g.Health != "healthy" || g.CheckPort != 23135 {
		t.Fatal("new primary missing on board", g)
	}
}

func TestPostgresScopedPrimaryPortNoSubstitute(t *testing.T) {
	f := startRouteAdmin(t)
	f.poolAtPort(8443, "192.0.2.231")
	f.poolAtPort(18443, "192.0.2.231")
	f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms)
 VALUES('192.0.2.231',18443,true,30,500)`)
	f.exec(`INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id)
 SELECT id,$1 FROM v2_dispatch_monitor WHERE host='192.0.2.231'`, f.pid)
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_dispatch_investigation_group SET host='192.0.2.231' WHERE id=405`)
	assertHealth := func(want string) {
		t.Helper()
		g := f.board(1).Groups[0]
		if g.CheckPort != 18443 || g.Health != want {
			t.Fatal("healthy pool masked the primary", want, g)
		}
	}
	assertHealth("unknown")
	at, _ := addressClock()
	f.exec(`INSERT INTO v2_dispatch_monitor_state(monitor_id,probe_id,version,sequence,success,reported_at)
 SELECT id,$1,version,1,false,$2 FROM v2_dispatch_monitor WHERE host='192.0.2.231'`, f.pid, at)
	assertHealth("unhealthy")
	expectRouteDestinationBlock(t, f, RouteCommand{Action: "move", Address: 1, Target: 405, Users: []int64{42}}, "192.0.2.231")
	f.exec(`UPDATE v2_dispatch_monitor_state SET success=true,reported_at=1`)
	assertHealth("unknown")
	f.exec(`UPDATE v2_dispatch_monitor_state SET reported_at=$1`, at)
	assertHealth("healthy")
	f.exec(`UPDATE v2_dispatch_monitor SET enabled=false WHERE host='192.0.2.231'`)
	assertHealth("unknown")
	f.deny(RouteCommand{Action: "move", Address: 1, Target: 405, Users: []int64{42}})
}

func TestPostgresScopedPrimaryPortOutageAndPin(t *testing.T) {
	f := startRouteAdmin(t)
	scopedServicePorts(t, f.splitIntegration)
	f.poolAtPort(8443, "192.0.2.230", "192.0.2.231")
	f.confirmedTimeout("range.example")
	if got := scopedAutoPlan(t, f.splitIntegration, true); got != nil {
		t.Fatal("used a node service port for failover", got)
	}
	if g := f.board(1).Groups[0]; g.Health != "unhealthy" || !strings.Contains(g.AutoReason, "同检测端口") {
		t.Fatal("did not explain missing matching target", g)
	}
	f.poolAtPort(18443, "192.0.2.231")
	c := scopedAutoPlan(t, f.splitIntegration, true)
	if c == nil || c.Action != "temporary" || c.Host != "192.0.2.231" || c.autoPoolPort != 18443 {
		t.Fatal("wrong target for same-port failover", c)
	}
	before := f.snapshot("v2_dispatch_check_target", "v2_entry_assignment")
	rev, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil || !reflect.DeepEqual(before, f.snapshot("v2_dispatch_check_target", "v2_entry_assignment")) {
		t.Fatal("preview persisted a target change", err)
	}
	c.Revision = rev
	f.exec(`UPDATE v2_dispatch_check_target SET port=23135 WHERE kind='pool' AND port=18443`)
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("committed a selection whose check port changed")
	}
	f.exec(`UPDATE v2_dispatch_check_target SET port=18443 WHERE kind='pool' AND port=23135`)
	scopedAutoApply(t, f.splitIntegration, scopedAutoPlan(t, f.splitIntegration, true))
	expectServicePorts(t, f, 15, "192.0.2.231")
	if g := f.board(1).Groups[0]; g.CheckPort != 18443 || g.Health != "healthy" {
		t.Fatal("wrong primary after automatic switch", g)
	}
	if m := f.monitors(false)[c.Host]; m.ID != 0 || m.CheckPort != 18443 || m.PoolHealth != "healthy" {
		t.Fatal("entry monitor displayed a default or created a duplicate check", m)
	}
	f.exec(`UPDATE v2_dispatch_check_binding b SET success=false FROM v2_dispatch_check_target t
 WHERE t.id=b.target_id AND t.port=18443`)
	if g := f.board(1).Groups[0]; g.CheckPort != 18443 || g.Health != "unhealthy" {
		t.Fatal("another port masked the selected port's failure", g)
	}
	f.exec(`UPDATE v2_dispatch_check_target SET enabled=false WHERE kind='pool' AND port=18443`)
	if g := f.board(1).Groups[0]; g.CheckPort != 18443 || g.Health != "unknown" {
		t.Fatal("disabled target silently changed ports", g)
	}
	if m := f.monitors(false)[c.Host]; m.CheckPort != 18443 || m.PoolHealth != "unknown" {
		t.Fatal("monitor and board disagree on disabled pool target", m)
	}
}

func TestPostgresScopedPrimaryPortPoolEditRestartsEvidence(t *testing.T) {
	f := startRouteAdmin(t)
	const host = "192.0.2.231"
	f.poolAtPort(443, host)
	f.poolAtPort(18443, host)
	f.confirmedTimeout("range.example")
	scopedAutoApply(t, f.splitIntegration, scopedAutoPlan(t, f.splitIntegration, true))
	var id int64
	if err := f.db.QueryRow(`SELECT id FROM v2_dispatch_check_target WHERE kind='pool' AND host=$1 AND port=18443`, host).Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, err := f.s.SaveDispatchPool(f.ctx, []DispatchPoolSave{{
		ID: id, IP: host, Port: 23135, Enabled: true, CheckIntervalSec: 30, TCPTimeoutMS: 500, Sort: 10,
	}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(status string) {
		t.Helper()
		if g := f.board(1).Groups[0]; g.CheckPort != 23135 || g.Health != status {
			t.Fatalf("expected %s on edited port, got %+v", status, g)
		}
	}
	check("unknown")
	tasks, err := f.s.ListDispatchCheckTasks(f.ctx, f.pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if task.CheckHost != host || task.CheckPort != 23135 {
			continue
		}
		yes, latency := true, int64(12)
		for seq, status := range []string{"unknown", "healthy"} {
			r := DNSProbeResult{ResultID: fmt.Sprintf("qa-%d", seq+1), TargetID: task.TargetID, TargetVersion: task.TargetVersion, RunID: task.RunID, Success: &yes, LatencyMS: &latency}
			res, err := f.s.ReportDispatchCheckResults(f.ctx, f.pid, DNSProbeResultsRequest{Results: []DNSProbeResult{r}})
			if err != nil || res.Accepted != 1 {
				t.Fatal(res, err)
			}
			check(status)
		}
		return
	}
	t.Fatal("missing task on edited port")
}

func TestPostgresScopedPrimaryPortRecyclesOnlyIdleChecks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		port    int64
		reuse   bool
	}{
		{"disabled", false, 18443, true},
		{"retired port", true, 443, true},
		{"failed on matching port", true, 18443, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startRouteAdmin(t)
			const host = "192.0.2.231"
			f.pool(host)
			old := poolReuseOldMonitor(f.splitIntegration, host, tc.enabled, false)
			f.exec(`UPDATE v2_dispatch_monitor SET check_port=$1 WHERE id=$2`, tc.port, old)
			f.confirmedTimeout("range.example")
			list, err := f.s.ListDispatchPool(f.ctx)
			if err != nil || len(list) != 1 || list[0].Available != tc.reuse {
				t.Fatal("standby status", list, err)
			}
			cmd := scopedAutoPlan(t, f.splitIntegration, true)
			if !tc.reuse {
				if cmd != nil {
					t.Fatal("reused an entry failing on the selected check port", cmd)
				}
				return
			}
			if cmd == nil || cmd.Action != "temporary" || cmd.Host != host || cmd.autoPoolPort != 18443 {
				t.Fatal("old monitor blocked a compatible idle target", cmd)
			}
			before := f.snapshot("v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_check_target")
			if _, err = f.s.previewAutomaticRoute(f.ctx, *cmd); err != nil || !reflect.DeepEqual(before, f.snapshot("v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_check_target")) {
				t.Fatal("preview affected an old monitor", err)
			}
			scopedAutoApply(t, f.splitIntegration, cmd)
			var kept bool
			if err = f.db.QueryRow(`SELECT deleted AND NOT enabled AND host<>$2
 AND EXISTS(SELECT FROM v2_dispatch_history WHERE source='entry' AND target_id=$1 AND host=$2)
 FROM v2_dispatch_monitor WHERE id=$1`, old, host).Scan(&kept); err != nil || !kept {
				t.Fatal("old monitoring identity or history lost", err)
			}
			if g := f.board(1).Groups[0]; g.Health != "healthy" || g.CheckPort != 18443 {
				t.Fatal("recycled a historical port", g)
			}
		})
	}
}

func TestPostgresScopedPrimaryPortSplitUsesTwoMatchingAddresses(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	scopedServicePorts(t, f)
	f.exec(`DELETE FROM v2_entry_receipt WHERE group_id=405`)
	recordScopedWitness(t, f, 15, 7, at-720)
	f.exec(`UPDATE v2_entry_receipt SET port=8443 WHERE group_id=405`)
	f.exec(`UPDATE v2_dispatch_check_target SET port=8443 WHERE kind='pool' AND host='192.0.2.232'`)
	if c := scopedAutoPlan(t, f, false); c == nil || c.Action != "temporary" || c.Host != "192.0.2.231" || c.ReserveHost != "" {
		t.Fatal("one matching IP cannot support a split", c)
	}
	f.exec(`UPDATE v2_dispatch_check_target SET port=18443 WHERE kind='pool' AND host='192.0.2.232'`)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "split" || c.autoPoolPort != 18443 || c.Host == c.ReserveHost || !reflect.DeepEqual(c.Users, []int64{15}) {
		t.Fatal("verified split still required all node ports", c)
	}
	scopedAutoApply(t, f, c)
	admin := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 888)}
	expectServicePorts(t, admin, 15, c.Host)
	expectServicePorts(t, admin, 5, c.ReserveHost)
}

func TestPostgresScopedPrimaryPortPromotionKeepsReceiptPort(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	scopedServicePorts(t, f)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.poolAtPort(23135, "192.0.2.231")
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal(c)
	}
	start := at - stableObserveSeconds - 200
	f.exec(`UPDATE v2_entry_auto_checkpoint SET from_at=$1 WHERE group_id=405`, start)
	recordScopedWitness(t, f, 15, 7, start+10)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("monitor port used as a delivery witness", c)
	}
	f.exec(`UPDATE v2_entry_receipt SET port=8443 WHERE user_id=15`)
	c := expectScopedStage(t, f, "promote", "stable")
	if c.Host != "192.0.2.231" || c.autoPoolPort != 23135 {
		t.Fatal("stage creation inherited the wrong port", c)
	}
	scopedAutoApply(t, f, c)
	admin := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 888)}
	expectServicePorts(t, admin, 15, c.Host)
	for _, g := range admin.board(1).Groups {
		if g.Role == "stable" && g.Host == c.Host && g.CheckPort == 23135 && g.Health == "healthy" {
			return
		}
	}
	t.Fatal("new stage lost its own check port")
}

func TestPostgresScopedPrimaryPortRandomRangeReceipts(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	scopedServicePorts(t, f)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.poolAtPort(23135, "192.0.2.231")
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal(c)
	}
	start := at - stableObserveSeconds - 300
	f.exec(`UPDATE v2_entry_auto_checkpoint SET from_at=$1 WHERE group_id=405`, start)
	recordScopedWitness(t, f, 15, 8, start+10)
	setPort := func(port int64) {
		t.Helper()
		f.exec(`UPDATE v2_entry_receipt SET port=$1 WHERE user_id=15 AND node='vmess-8'`, port)
	}
	for _, port := range []int64{18443, 59999} {
		setPort(port)
		if ids := scopedWitnessIDs(t, f, at, start, at-stableObserveSeconds); len(ids) != 0 {
			t.Fatal("a check port or out-of-range receipt counted", port, ids)
		}
	}
	for _, port := range []int64{60000, 61234, 65535} {
		setPort(port)
		if ids := scopedWitnessIDs(t, f, at, start, at-stableObserveSeconds); !reflect.DeepEqual(ids, []int64{15}) {
			t.Fatal("valid randomized delivery was lost", port, ids)
		}
	}
	// The first delivery on node 7 has a list. It never randomly sends
	// its second value. Only the later, in-range delivery is eligible.
	recordScopedWitness(t, f, 15, 7, start+1)
	f.exec(`UPDATE v2_entry_receipt SET port=9443 WHERE user_id=15 AND node='vmess-7'`)
	if ids := scopedWitnessIDs(t, f, at, start, start+5); len(ids) != 0 {
		t.Fatal("list treated as a random range", ids)
	}
	c := expectScopedStage(t, f, "promote", "stable")
	rev, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil {
		t.Fatal(err)
	}
	c.Revision = rev
	setPort(60001)
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("the exact receipt port was lost from promotion proof")
	}
	f.exec(`UPDATE v2_entry_receipt SET binding_version=binding_version+1 WHERE user_id=15 AND node='vmess-8'`)
	if ids := scopedWitnessIDs(t, f, at, start, at-stableObserveSeconds); len(ids) != 0 {
		t.Fatal("stale binding accepted for random port", ids)
	}
	f.exec(`UPDATE v2_entry_receipt SET binding_version=binding_version-1 WHERE user_id=15 AND node='vmess-8'`)
	scopedAutoApply(t, f, expectScopedStage(t, f, "promote", "stable"))
}

func TestPostgresScopedPrimaryPortPromotionExistingStage(t *testing.T) {
	f, _, _ := readyScopedPromotion(t, "stable")
	scopedFixtureEdit(t, f, `INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,address_id,policy,lifecycle_role,roster_frozen)
 VALUES(406,405,'whitelist','observation','stage.example',0,1,1,1,'smart','whitelist',true)`)
	f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms)
 VALUES('stage.example',42822,true,30,500)`)
	f.exec(`INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id)
 SELECT id,$1 FROM v2_dispatch_monitor WHERE host='stage.example'`, f.pid)
	at, _ := addressClock()
	f.exec(`INSERT INTO v2_dispatch_monitor_state(monitor_id,probe_id,version,sequence,success,reported_at)
 SELECT id,$1,version,1,true,$2 FROM v2_dispatch_monitor WHERE host='stage.example'`, f.pid, at)
	c := expectScopedStage(t, f, "move", "")
	if c.Target != 406 {
		t.Fatal("ignored healthy cross-port stage", c)
	}
	rev, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil {
		t.Fatal(err)
	}
	c.Revision = rev
	f.exec(`UPDATE v2_dispatch_monitor_state SET success=false WHERE monitor_id IN
 (SELECT id FROM v2_dispatch_monitor WHERE host='stage.example')`)
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("promotion accepted a failed target after preview")
	}
	f.exec(`UPDATE v2_dispatch_monitor_state SET success=true WHERE monitor_id IN
 (SELECT id FROM v2_dispatch_monitor WHERE host='stage.example')`)
	scopedAutoApply(t, f, expectScopedStage(t, f, "move", ""))
	admin := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 888)}
	admin.check(15, "vmess-7", "group", "stage.example")
	if g := admin.board(1).Groups[1]; g.CheckPort != 42822 || g.Health != "healthy" {
		t.Fatal("changed the existing stage monitor", g)
	}
}
