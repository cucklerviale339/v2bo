package admin

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func checkReleasedPool(t *testing.T, f *managementFixture, host string, available bool) {
	t.Helper()
	items, err := f.s.ListDispatchPool(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range items {
		if item.IP != host {
			continue
		}
		found = true
		if item.Available != available || item.Used == available {
			t.Fatalf("unexpected pool status for %s: %+v", host, item)
		}
	}
	if !found {
		t.Fatal("pool row disappeared", host)
	}
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	at, _ := addressClock()
	candidates, err := f.s.autoAvailable(f.ctx, tx, 18443, at, 100)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, candidate := range candidates {
		if candidate.Host == host {
			found = true
		}
	}
	if found != available {
		t.Fatalf("worker and list disagree for %s", host)
	}
}

func TestPostgresRoutePoolReleaseIsAtomicAndImmediate(t *testing.T) {
	f := startRouteAdmin(t)
	const host = "192.0.2.211"
	f.pool(host)
	f.poolAtPort(443, host)
	f.apply(RouteCommand{Action: "host", Address: 1, Group: 405, Host: host})
	old := poolReuseOldMonitor(f.splitIntegration, host, true, false)
	scopedFixtureEdit(t, f.splitIntegration, `UPDATE v2_dispatch_investigation_group SET monitor_id=$1 WHERE id=405`, old)
	f.exec(`UPDATE v2_dispatch_check_target SET scope=jsonb_build_object('kept',1,'route_check_port',port) WHERE host=$1 AND port=443`, host)
	f.exec(`INSERT INTO v2_dispatch_monitor_restart VALUES($1,$2,7,3,4,1)`, old, f.pid)
	f.exec(`INSERT INTO v2_dispatch_monitor_port(monitor_id,port) VALUES($1,8443)`, old)
	f.exec(`INSERT INTO v2_dispatch_monitor_port_state(target_id,monitor_id,probe_id,version,sequence,success,reported_at)
 SELECT id,monitor_id,$2,7,99,false,1 FROM v2_dispatch_monitor_port WHERE monitor_id=$1`, old, f.pid)
	f.exec(`INSERT INTO v2_dispatch_history(source,target_id,probe_id,version,run_id,sequence,kind,host,port,success,payload,created_at)
 SELECT 'entry',id,$2,7,4,99,'event',$3,port,false,'{}',1 FROM v2_dispatch_monitor_port WHERE monitor_id=$1`, old, f.pid, host)
	// Deliberately overlap target IDs across the two history namespaces.
	f.exec(`INSERT INTO v2_dispatch_history(source,target_id,probe_id,version,run_id,sequence,kind,host,port,success,payload,created_at)
 VALUES('pool',$1,$2,7,4,99,'sample',$3,443,true,'{}',1)`, old, f.pid, host)
	at, _ := addressClock()
	f.exec(`INSERT INTO v2_entry_receipt(user_id,epoch,host,port,delivered_at) VALUES(15,1,$1,443,$2)`, host, at-2)
	checkReleasedPool(t, f, host, false)
	cmd := RouteCommand{Action: "host", Address: 1, Group: 405, Host: "new.example", Note: "release", AcceptUnknown: true}
	tables := []string{"v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_monitor_state", "v2_dispatch_monitor_port", "v2_dispatch_monitor_port_state", "v2_dispatch_monitor_restart", "v2_dispatch_history", "v2_dispatch_check_target", "v2_dispatch_check_binding", "v2_entry_cooldown"}
	before := f.snapshot(tables...)
	if p := f.preview(cmd); len(p.Blocked) != 0 {
		t.Fatal(p)
	}
	rejected := cmd
	rejected.Mode, rejected.Request, rejected.Revision = "apply", "invalid-preview-release", strings.Repeat("0", 64)
	if _, err := f.s.ManageRoutes(f.ctx, rejected); err == nil || !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("preview or stale command changed the pool", err)
	}
	unchanged := f.snapshot("v2_dispatch_check_binding", "v2_entry_receipt", "v2_entry_assignment")
	change := f.apply(cmd)
	if !reflect.DeepEqual(unchanged, f.snapshot("v2_dispatch_check_binding", "v2_entry_receipt", "v2_entry_assignment")) {
		t.Fatal("pool success streak, delivery evidence or members changed")
	}
	var cleared bool
	if err := f.db.QueryRow(`SELECT
 NOT EXISTS(SELECT FROM v2_dispatch_monitor WHERE id=$1 OR host=$2)
 AND NOT EXISTS(SELECT FROM v2_dispatch_monitor_probe WHERE monitor_id=$1)
 AND NOT EXISTS(SELECT FROM v2_dispatch_monitor_state WHERE monitor_id=$1)
 AND NOT EXISTS(SELECT FROM v2_dispatch_monitor_port WHERE monitor_id=$1)
 AND NOT EXISTS(SELECT FROM v2_dispatch_monitor_port_state WHERE monitor_id=$1)
 AND NOT EXISTS(SELECT FROM v2_dispatch_monitor_restart WHERE monitor_id=$1)
 AND NOT EXISTS(SELECT FROM v2_dispatch_history WHERE source='entry' AND host=$2)
 AND EXISTS(SELECT FROM v2_dispatch_history WHERE source='pool' AND host=$2 AND target_id=$1)
 AND NOT EXISTS(SELECT FROM v2_dispatch_check_target WHERE host=$2 AND scope ? 'route_check_port')
 AND EXISTS(SELECT FROM v2_dispatch_check_target WHERE host=$2 AND scope='{"kept":1}'::jsonb)
 AND NOT EXISTS(SELECT FROM v2_entry_cooldown WHERE host=$2)
 AND EXISTS(SELECT FROM v2_entry_change WHERE id=$3 AND summary->>'from'=$2)`, old, host, change.ID).Scan(&cleared); err != nil || !cleared {
		t.Fatal("incomplete or excessive release", err)
	}
	yes, latency := true, int64(12)
	res, err := f.s.ReportDispatchProbeResults(f.ctx, f.pid, DNSProbeResultsRequest{Results: []DNSProbeResult{
		{ResultID: "late-100", TargetID: -old, TargetVersion: 7, RunID: 4, Success: &yes, LatencyMS: &latency},
	}})
	if err != nil || res.Skipped != 1 || res.Accepted != 0 {
		t.Fatal("late monitor report accepted", res, err)
	}
	f.exec(`INSERT INTO v2_entry_receipt(user_id,epoch,host,port,delivered_at) VALUES(5,1,$1,443,$2)`, host, at)
	checkReleasedPool(t, f, host, true)
	// No clock advance or extra success sample is needed.
	reuse := RouteCommand{Action: "host", Address: 1, Group: 405, Host: host}
	if p := f.preview(reuse); len(p.Blocked) > 0 || len(p.Warnings) > 0 {
		t.Fatal("released host required an override", p)
	}
	f.apply(reuse)
	if g := f.board(1).Groups[0]; g.CheckPort != 18443 || g.Health != "healthy" {
		t.Fatal("previous port leaked into new allocation", g)
	}
}

func TestPostgresRoutePoolLastReference(t *testing.T) {
	f := startRouteAdmin(t)
	const host = "192.0.2.210"
	f.pool(host)
	g := f.apply(RouteCommand{Action: "create", Address: 1, Host: host, Name: "empty"}).Group
	other := f.apply(RouteCommand{Action: "feedbackCreate", Host: host, Shared: true, Name: "manual"}).Group
	f.apply(RouteCommand{Action: "nodeHost", Nodes: []string{"vmess-7"}, Host: host, Shared: true})
	rule := f.apply(RouteCommand{Action: "insider", Shared: true, Insider: &RouteInsider{Name: "global", IDs: []string{"5"}, Host: host}})
	id := poolReuseOldMonitor(f.splitIntegration, host, true, false)
	f.exec(`UPDATE v2_dispatch_monitor_state SET success=true WHERE monitor_id=$1`, id)
	for _, cmd := range []RouteCommand{
		{Action: "deleteEmpty", Address: 1, Groups: []int64{g}},
		{Action: "deleteEmpty", Groups: []int64{other}},
		{Action: "nodeHost", Nodes: []string{"vmess-7"}, Host: "next.example"},
		{Action: "insiderDelete", Group: rule.Group},
	} {
		checkReleasedPool(t, f, host, false)
		var n int
		if err := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_monitor WHERE id=$1 AND host=$2`, id, host).Scan(&n); err != nil || n != 1 {
			t.Fatal("lost still referenced monitor before", cmd.Action, err)
		}
		f.apply(cmd)
	}
	checkReleasedPool(t, f, host, true)
	var remaining bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_dispatch_monitor WHERE id=$1)`, id).Scan(&remaining); err != nil || remaining {
		t.Fatal("last reference failed to release", err)
	}
}

func TestPostgresRoutePoolMaintenanceAndDNS(t *testing.T) {
	f := startRouteAdmin(t)
	const normal, temporary, replacement, alias = "192.0.2.210", "192.0.2.211", "192.0.2.212", "192.0.2.42"
	f.pool(normal, temporary, replacement, alias)
	f.report(f.pid, f.tasks(f.pid)["base.example"], 2, 1, 0)
	aliasID := poolReuseOldMonitor(f.splitIntegration, alias, true, false)
	f.apply(RouteCommand{Action: "host", Address: 1, Group: 405, Host: normal})
	f.apply(RouteCommand{Action: "temporary", Address: 1, Group: 405, Host: temporary, Hours: 1})
	checkReleasedPool(t, f, normal, false)
	checkReleasedPool(t, f, temporary, false)
	checkReleasedPool(t, f, alias, false)
	f.apply(RouteCommand{Action: "temporary", Address: 1, Group: 405, Host: replacement, Hours: 1})
	checkReleasedPool(t, f, temporary, true)
	checkReleasedPool(t, f, normal, false)
	f.apply(RouteCommand{Action: "return", Address: 1, Group: 405})
	checkReleasedPool(t, f, replacement, true)
	checkReleasedPool(t, f, normal, false)
	f.apply(RouteCommand{Action: "temporary", Address: 1, Group: 405, Host: temporary, Hours: 1})
	f.apply(RouteCommand{Action: "keep", Address: 1, Group: 405})
	checkReleasedPool(t, f, normal, true)
	checkReleasedPool(t, f, temporary, false)
	var preserved bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_dispatch_monitor WHERE id=$1)`, aliasID).Scan(&preserved); err != nil || !preserved {
		t.Fatal("monitor on a live DNS alias was removed", err)
	}
}

func TestPostgresRoutePoolUpgradeInventory(t *testing.T) {
	for _, tc := range []struct {
		port         int64
		total, inUse int
	}{{23130, 15, 5}, {42822, 9, 0}} {
		t.Run(fmt.Sprint(tc.port), func(t *testing.T) {
			f := startRouteAdmin(t)
			var hosts []string
			for i := 1; i <= tc.total; i++ {
				hosts = append(hosts, fmt.Sprintf("192.0.2.%d", 100+i))
			}
			f.poolAtPort(tc.port, hosts...)
			for i, host := range hosts {
				id := poolReuseOldMonitor(f.splitIntegration, host, true, false)
				f.exec(`UPDATE v2_dispatch_monitor SET check_port=$1 WHERE id=$2`, tc.port, id)
				f.exec(`DELETE FROM v2_dispatch_monitor_state WHERE monitor_id=$1`, id)
				if i < tc.inUse {
					scopedFixtureEdit(t, f.splitIntegration, `INSERT INTO v2_dispatch_investigation_group
 (root_id,name,kind,host,monitor_id,epoch_at,created_at,address_id,policy)
 VALUES(405,'busy','observation',$1,$2,1,1,1,'fixed')`, host, id)
				}
			}
			f.exec(`INSERT INTO v2_entry_cooldown(host,released_at,until_at)
 SELECT host,1,4102444800 FROM v2_dispatch_check_target WHERE kind='pool' AND host=$1`, hosts[tc.total-1])
			before := f.snapshot("v2_dispatch_check_binding")
			for i := 0; i < 2; i++ {
				if err := f.s.InitializeDispatchMonitorSchema(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_check_binding")) {
				t.Fatal("reconciliation reset probe streaks")
			}
			var retained int
			if err := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_monitor WHERE host=ANY($1::text[])`, hosts).Scan(&retained); err != nil || retained != tc.inUse {
				t.Fatal("wrong remaining duplicate count", retained, err)
			}
			items, err := f.s.ListDispatchPool(f.ctx)
			if err != nil || len(items) != tc.total {
				t.Fatal(items, err)
			}
			n := 0
			for _, item := range items {
				if item.Available {
					n++
				}
			}
			if n != tc.total-tc.inUse {
				t.Fatal("unexpected available count", n)
			}
			t.Logf("synthetic pool port=%d total=%d used=%d available=%d", tc.port, tc.total, retained, n)
		})
	}
}

func TestPostgresRoutePoolMigrationAndRollback(t *testing.T) {
	f := roleFixture(t)
	const stage, idle = "192.0.2.220", "192.0.2.221"
	f.pool(stage, idle)
	original := poolReuseOldMonitor(f, stage, true, false)
	leftover := poolReuseOldMonitor(f, idle, true, false)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,
 route_scope,lifecycle_role,policy,manual_only,roster_frozen,ordinary_host,ordinary_address_group_id)
 VALUES(92,92,'stable','observation',$1,$2,1,1,'business','stable','smart',false,true,'stable.example',1)`, stage, original)
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(92,'range.example',15,92)`)
	// Exercise the standalone upgrade path on a pre-additional-port schema.
	f.exec(`DROP TABLE v2_dispatch_monitor_port_state, v2_dispatch_monitor_port, v2_dispatch_monitor_restart`)
	tables := []string{"v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_history", "v2_dispatch_check_binding"}
	before := f.snapshot(tables...)
	audit, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1})
	if err != nil || audit.Applied || audit.StageEntries != 1 || !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("migration preview touched live state", err, audit)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, Confirm: strings.Repeat("0", 64)}); err == nil || !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("rejected migration cleared a monitor")
	}
	applied, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1, Confirm: audit.Revision})
	if err != nil || !applied.Applied {
		t.Fatal("migration failed", err)
	}
	var ok bool
	if err = f.db.QueryRow(`SELECT NOT EXISTS(SELECT FROM v2_dispatch_monitor WHERE id=$1)
 AND NOT EXISTS(SELECT FROM v2_dispatch_history WHERE source='entry' AND host=$2)
 AND EXISTS(SELECT FROM v2_dispatch_monitor WHERE id=$3 AND host=$4)
 AND EXISTS(SELECT FROM v2_dispatch_investigation_group WHERE id=92 AND host='stable.example')`, leftover, idle, original, stage).Scan(&ok); err != nil || !ok {
		t.Fatal("migration failed to distinguish idle and rollback monitors", err)
	}
	rollback, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = MigrateRoutes(f.ctx, f.db, RouteMigration{Rollback: true, Confirm: rollback.Revision}); err != nil {
		t.Fatal(err)
	}
	if err = f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_dispatch_investigation_group g
 JOIN v2_dispatch_monitor m ON m.id=g.monitor_id AND g.host=m.host
 WHERE g.id=92 AND m.id=$1 AND g.host=$2 AND g.ordinary_host='stable.example')`, original, stage).Scan(&ok); err != nil || !ok {
		t.Fatal("rollback lost the original stage monitor", err)
	}
}

func TestPostgresRoutePoolStaleMonitorEditor(t *testing.T) {
	f := startRouteAdmin(t)
	const host = "192.0.2.230"
	poolReuseOldMonitor(f.splitIntegration, host, true, false)
	f.pool(host)
	// Return an outdated catalog as if the edit had already read it while
	// waiting for the previous owner to finish releasing this address.
	f.catalog.entries[0].Host = host
	f.s.dispatchCatalog = f.catalog
	err := f.s.SaveDispatchMonitor(f.ctx, DispatchMonitorSaveRequest{
		Host: host, CheckPort: 18443, Enabled: true, ProbeIDs: []int64{f.pid}, CheckIntervalSec: 30, TCPTimeoutMS: 500,
	})
	if err == nil || !strings.Contains(err.Error(), "已回到备用池") {
		t.Fatal("stale monitor edit was not rejected", err)
	}
	var n int
	if err = f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_monitor WHERE host=$1`, host).Scan(&n); err != nil || n != 0 {
		t.Fatal("old monitor reappeared", n, err)
	}
}

func TestPostgresRoutePoolRestartKeepsLiveDNSAlias(t *testing.T) {
	f := startRouteAdmin(t)
	const alias = "192.0.2.42"
	f.pool(alias)
	id := poolReuseOldMonitor(f.splitIntegration, alias, true, false)
	task := f.tasks(f.pid)["base.example"]
	f.report(f.pid, task, 2, 1, 0)
	f.s.dispatchSchemaOK = false
	if err := f.s.InitializeDispatchMonitorSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_dispatch_monitor WHERE id=$1)`, id).Scan(&kept); err != nil || !kept {
		t.Fatal("restart released an IP still backing a live node default", err)
	}
	list, err := f.s.ListDispatchPool(f.ctx)
	if err != nil || len(list) != 1 || !list[0].Used || list[0].Available {
		t.Fatal("lost the DNS alias before the first new reading", list, err)
	}
}
