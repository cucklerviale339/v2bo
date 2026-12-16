package admin

import (
	"reflect"
	"testing"
	"time"
)

func TestScopedPrimaryHealthRequiresOneTargetAndEveryProbe(t *testing.T) {
	healthy := routeEndpoint{dispatchSplitCandidate: dispatchSplitCandidate{ProbeID: 1, Success: true}, Port: 443, Source: "entry", Known: true}
	backup := healthy
	backup.Port = 8443
	backup.Source = "pool"
	backup.Streak = 2
	failed := healthy
	failed.Success = false
	unverified := healthy
	unverified.Known = false
	waiting := backup
	waiting.Streak = 1
	other := healthy
	other.ID++
	for _, tt := range []struct {
		name string
		rows []routeEndpoint
		want string
	}{
		{"no monitor", nil, "unknown"},
		{"one primary", []routeEndpoint{healthy}, "healthy"},
		{"mixed ports", []routeEndpoint{healthy, backup}, "unknown"},
		{"mixed targets", []routeEndpoint{healthy, other}, "unknown"},
		{"backup provisional", []routeEndpoint{waiting}, "unknown"},
		{"backup ready", []routeEndpoint{backup}, "healthy"},
		{"one offline", []routeEndpoint{healthy, unverified}, "unknown"},
		{"one offline and one failed", []routeEndpoint{unverified, failed}, "unhealthy"},
		{"failure before stale", []routeEndpoint{failed, unverified}, "unhealthy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := primaryHealth(tt.rows); got.Status != tt.want {
				t.Fatal(got)
			}
		})
	}
	if allPrimaryProbesFailed(nil) || allPrimaryProbesFailed([]routeEndpoint{failed, unverified}) ||
		allPrimaryProbesFailed([]routeEndpoint{failed, healthy}) || !allPrimaryProbesFailed([]routeEndpoint{failed}) {
		t.Fatal("a partial or uncertain failure must not trigger an automatic switch")
	}
}

func TestScopedMonitorPortValidation(t *testing.T) {
	for _, ports := range [][]int64{{443}, {-1}, {0}, {65536}, {80, 80}, make([]int64, 65)} {
		if normalizeAdditionalPorts(&DispatchMonitorSaveRequest{CheckPort: 443, AdditionalPorts: ports}) == nil {
			t.Fatal(ports)
		}
	}
	valid := &DispatchMonitorSaveRequest{CheckPort: 443, AdditionalPorts: []int64{8443, 80}}
	if err := normalizeAdditionalPorts(valid); err != nil || !reflect.DeepEqual(valid.AdditionalPorts, []int64{80, 8443}) {
		t.Fatal(valid, err)
	}
	var omitted DispatchMonitorSaveRequest
	if err := normalizeAdditionalPorts(&omitted); err != nil || omitted.AdditionalPorts != nil {
		t.Fatal("missing field must not erase probes")
	}
	yes, no := true, false
	if extraPortHealth(nil) != "unknown" ||
		extraPortHealth([]DispatchMonitorState{{Success: &yes, Online: true, Stale: true}}) != "unknown" ||
		extraPortHealth([]DispatchMonitorState{{Success: &yes, Online: true}}) != "healthy" ||
		extraPortHealth([]DispatchMonitorState{{Success: &yes, Online: false}, {Success: &no, Online: true}}) != "unhealthy" {
		t.Fatal("invalid extra-port health")
	}
}

func TestPostgresScopedAdditionalPortKeepsPrimaryProbeAndRejectsDelayedReports(t *testing.T) {
	f := newDispatchDeleteIntegration(t)
	pid := f.probe("extra port")
	f.save("range.example", pid)
	primary := f.tasks(pid)["range.example"]
	f.report(pid, primary, 1, 1, 0)
	req := DispatchMonitorSaveRequest{Host: "range.example", CheckPort: 18443, Enabled: true, CheckIntervalSec: 30, TCPTimeoutMS: 500,
		ProbeIDs: []int64{pid}, AdditionalPorts: []int64{443}}
	if f.s.SaveDispatchMonitor(f.ctx, req) == nil {
		t.Fatal("legacy mode accepted new port")
	}
	f.exec(`UPDATE v2_entry_routing SET enabled=true,switched_at=1 WHERE id=1`)
	before := f.snapshot("v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_monitor_state")
	if err := f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_monitor_state")) {
		t.Fatal("adding an extra port erased the primary sample or reset its version")
	}
	tasks, err := f.s.ListDispatchProbeTasks(f.ctx, pid)
	if err != nil || len(tasks) != 2 {
		t.Fatal(tasks, err)
	}
	var extra DNSProbeTask
	for _, task := range tasks {
		if task.CheckPort == 443 {
			extra = task
		}
	}
	if extra.TargetID > -dispatchPortOffset || extra.TargetID <= -dispatchCheckOffset {
		t.Fatal("invalid extra target", extra)
	}
	check := func(want string) {
		t.Helper()
		tx, e := f.db.BeginTx(f.ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		got, e := f.s.routeHealth(f.ctx, tx, req.Host, time.Now().Unix())
		if e != nil || got.Port != 18443 || got.Status != want {
			t.Fatal(got, want, e)
		}
		lookup, e := f.s.routeHealthLookup(f.ctx, tx, time.Now().Unix())
		if e != nil {
			t.Fatal(e)
		}
		if lookup(req.Host) != got || lookup("missing.example").Status != "unknown" {
			t.Fatal("board health disagreed with transactional validation")
		}
	}
	check("healthy")
	f.report(pid, extra, 1, 1, 0)
	check("healthy")
	req.AdditionalPorts = nil
	if err = f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	check("healthy")
	m := f.monitors(false)[req.Host]
	if len(m.Ports) != 1 || m.Ports[0].Port != 443 || m.Ports[0].Health != "healthy" {
		t.Fatal(m.Ports)
	}
	f.exec(`UPDATE v2_dispatch_monitor_port_state SET success=false`)
	check("healthy")
	if f.monitors(false)[req.Host].Ports[0].Health != "unhealthy" {
		t.Fatal("extra diagnostic failure disappeared")
	}
	run, err := f.s.StartDispatchRun(f.ctx, DispatchRunRequest{Hosts: []string{req.Host}})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.db.QueryRow(`SELECT count(DISTINCT port) FROM v2_dispatch_check_target WHERE run_id=$1`, run).Scan(&count); err != nil || count != 2 {
		t.Fatal("one-shot check missed an additional port", count, err)
	}
	req.CheckPort = 9443
	if f.s.SaveDispatchMonitor(f.ctx, req) == nil {
		t.Fatal("changing a live primary port was allowed")
	}
	req.CheckPort = 18443
	req.AdditionalPorts = []int64{}
	if err = f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	check("healthy")
	req.AdditionalPorts = []int64{443}
	if err = f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	f.report(pid, extra, 2, 0, 1)
	check("healthy")
	f.report(pid, primary, 2, 1, 0)
	f.exec(`UPDATE v2_dispatch_monitor_state SET success=false`)
	check("unhealthy")
	f.exec(`UPDATE v2_dispatch_monitor_state SET reported_at=1`)
	check("unknown")
}
