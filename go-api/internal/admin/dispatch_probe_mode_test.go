package admin

import (
	"errors"
	"reflect"
	"sync"
	"testing"
)

func TestPostgresAutomaticProbeLifecycle(t *testing.T) {
	f := newDispatchDeleteIntegration(t)
	first := f.probe("one")
	f.save("range.example", first)
	req := DispatchMonitorSaveRequest{Host: "inside.example", CheckPort: 23451, CheckIntervalSec: 10, TCPTimeoutMS: 523, Enabled: true, ProbeMode: ProbeModeAll}
	if err := f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	old := f.tasks(first)["inside.example"]
	f.report(first, old, 1, 1, 0)
	second := f.probe("two")
	verify := func(host, mode string, ids ...int64) {
		t.Helper()
		m := f.monitors(false)[host]
		if m.ProbeMode != mode || len(m.ProbeIDs) != len(ids) || len(ids) > 0 && !reflect.DeepEqual(m.ProbeIDs, ids) {
			t.Fatalf("monitor %s mode=%s probes=%v want %s %v", host, m.ProbeMode, m.ProbeIDs, mode, ids)
		}
	}
	verify("inside.example", "all", first, second)
	verify("range.example", "selected", first)
	if tasks := f.tasks(second); len(tasks) != 1 || tasks["inside.example"].Kind != "entry" {
		t.Fatal(tasks)
	}
	if _, err := f.s.SetDNSProbeEnabled(f.ctx, first, false); err != nil {
		t.Fatal(err)
	}
	verify("inside.example", "all", second)
	verify("range.example", "selected", first)
	if _, err := f.s.SetDNSProbeEnabled(f.ctx, first, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.HeartbeatDNSProbe(f.ctx, first, DNSProbeHeartbeatRequest{Version: "test", Arch: "amd64", PublicIP: "192.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	verify("inside.example", "all", first, second)
	next := f.tasks(first)["inside.example"]
	if next.RunID <= old.RunID {
		t.Fatal("reused old session", old, next)
	}
	f.report(first, old, 500, 0, 1)
	f.report(first, next, 6, 1, 0)
	if _, err := f.s.DeleteDNSProbe(f.ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DeleteDNSProbe(f.ctx, second); err != nil {
		t.Fatal(err)
	}
	verify("range.example", "selected")
	verify("inside.example", "all")
	// Allow an auto monitor to wait for the first probe without changing a
	// manually configured empty monitor.
	req.Host = "base.example"
	if err := f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	third := f.probe("replacement")
	verify("range.example", "selected")
	verify("inside.example", "all", third)
	verify("base.example", "all", third)
	if len(f.tasks(third)) != 2 {
		t.Fatal("wrong coverage after replacement")
	}
	if err := f.s.DeleteDispatchMonitors(f.ctx, []string{"base.example"}); err != nil {
		t.Fatal(err)
	}
	fourth := f.probe("four")
	if _, _, _, deleted, bindings, _ := f.persisted("base.example"); !deleted || bindings != 0 {
		t.Fatal("rebound deleted entry")
	}
	// Paused/retired parents must never be rebound on probe create or restart.
	req.Enabled = false
	req.Host = "base.example"
	if err := f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	if tasks := f.tasks(fourth); len(tasks) != 1 || tasks["inside.example"].CheckPort != 23451 {
		t.Fatal(tasks)
	}
	f.s = f.newService()
	verify("inside.example", "all", third, fourth)
	verify("base.example", "all")
	verify("range.example", "selected")
	req.Enabled = true
	req.Host = "inside.example"
	req.ProbeMode = ProbeModeSelected
	req.ProbeIDs = []int64{fourth}
	if err := f.s.SaveDispatchMonitor(f.ctx, req); err != nil {
		t.Fatal(err)
	}
	f.probe("fifth")
	verify("inside.example", "selected", fourth)
}

func TestPostgresAutomaticProbeBatchAtomicAndPreservesPorts(t *testing.T) {
	f := newDispatchDeleteIntegration(t)
	first := f.probe("one")
	f.save("base.example", first)
	f.save("range.example", first)
	f.exec(`UPDATE v2_dispatch_monitor SET check_port=23199,check_interval_sec=52,tcp_timeout_ms=830 WHERE host='base.example'`)
	f.exec(`INSERT INTO v2_dispatch_monitor_port(monitor_id,port) SELECT id,4333 FROM v2_dispatch_monitor WHERE host='base.example'`)
	before := f.monitors(false)
	base, other := before["base.example"], before["range.example"]
	a := DispatchProbeModeTarget{ID: base.ID, Host: base.Host, Version: base.Version}
	b := DispatchProbeModeTarget{ID: other.ID, Host: other.Host, Version: other.Version}
	for _, bad := range [][]DispatchProbeModeTarget{nil, {a, a}, {a, {ID: b.ID, Host: b.Host, Version: b.Version + 1}}, {a, {ID: b.ID, Host: a.Host, Version: b.Version}}} {
		if err := f.s.EnableAutomaticMonitorProbes(f.ctx, bad); !errors.Is(err, ErrDNSProbeInvalidRequest) {
			t.Fatalf("stale or invalid target accepted: %v", err)
		}
	}
	if m := f.monitors(false)["base.example"]; m.ProbeMode != "selected" || m.Version != base.Version {
		t.Fatal("partial write")
	}
	if err := f.s.EnableAutomaticMonitorProbes(f.ctx, []DispatchProbeModeTarget{b, a}); err != nil {
		t.Fatal(err)
	}
	p := f.probe("automatic")
	m := f.monitors(false)["base.example"]
	if m.ProbeMode != "all" || len(m.Ports) != 1 || m.Ports[0].Port != 4333 || m.CheckIntervalSec != 52 || m.TCPTimeoutMS != 830 || m.CheckPort != 23199 || m.Version <= base.Version {
		t.Fatal(m)
	}
	tasks, err := f.s.ListDispatchProbeTasks(f.ctx, p)
	kinds := map[string]int{}
	for _, task := range tasks {
		kinds[task.Kind]++
	}
	if err != nil || kinds["entry"] != 2 || kinds["port"] != 1 {
		t.Fatalf("assignment %v %v", tasks, err)
	}
	if err := f.s.EnableAutomaticMonitorProbes(f.ctx, []DispatchProbeModeTarget{a}); !errors.Is(err, ErrDNSProbeInvalidRequest) {
		t.Fatal("stale replay", err)
	}
}

func TestPostgresAutomaticProbeBudgetAndRace(t *testing.T) {
	f := newDispatchDeleteIntegration(t)
	f.monitors(false)
	req := DispatchMonitorSaveRequest{Host: "inside.example", CheckPort: 23451, CheckIntervalSec: 10, TCPTimeoutMS: 523, Enabled: true, ProbeMode: ProbeModeAll}
	for _, mode := range []string{"bad", "all"} {
		bad := req
		bad.ProbeMode = mode
		bad.ProbeIDs = []int64{1}
		if err := f.s.SaveDispatchMonitor(f.ctx, bad); !errors.Is(err, ErrDNSProbeInvalidRequest) {
			t.Fatalf("ambiguous/invalid mode %v %v", mode, err)
		}
	}
	f.exec(`INSERT INTO v2_dispatch_monitor(host,enabled,probe_mode,check_port,check_interval_sec,tcp_timeout_ms) SELECT 'test-'||i||'.example',true,'all',443,5,200 FROM generate_series(1,1000) i`)
	if err := f.s.SaveDispatchMonitor(f.ctx, req); !errors.Is(err, ErrDNSProbeInvalidRequest) {
		t.Fatalf("unbounded automatic coverage with no probes: %v", err)
	}
	f.exec(`DELETE FROM v2_dispatch_monitor WHERE host LIKE 'test-%.example'`)
	var wg sync.WaitGroup
	wg.Add(2)
	var saveErr, createErr error
	var p DNSProbeCreateResult
	go func() { defer wg.Done(); saveErr = f.s.SaveDispatchMonitor(f.ctx, req) }()
	go func() {
		defer wg.Done()
		p, createErr = f.s.CreateDNSProbe(f.ctx, DNSProbeCreateRequest{Name: "concurrent"})
	}()
	wg.Wait()
	if saveErr != nil || createErr != nil {
		t.Fatal(saveErr, createErr)
	}
	if m := f.monitors(false)["inside.example"]; !reflect.DeepEqual(m.ProbeIDs, []int64{p.Probe.ID}) {
		t.Fatalf("lost binding %v", m)
	}
}

func TestPostgresAutomaticProbeLegacyUpgrade(t *testing.T) {
	f := newDispatchDeleteIntegration(t)
	pid := f.probe("legacy")
	// The populated pre-change schema, not today's schema with its mode overwritten.
	f.exec(`CREATE TABLE v2_dispatch_monitor (id BIGSERIAL PRIMARY KEY,host VARCHAR(253) UNIQUE NOT NULL,
        check_port INTEGER NOT NULL,enabled BOOLEAN NOT NULL,check_interval_sec INTEGER NOT NULL,tcp_timeout_ms INTEGER NOT NULL,
        version BIGINT NOT NULL DEFAULT 1,deleted BOOLEAN NOT NULL DEFAULT FALSE);
        CREATE TABLE v2_dispatch_monitor_probe (monitor_id BIGINT REFERENCES v2_dispatch_monitor(id) ON DELETE CASCADE,
        probe_id BIGINT REFERENCES v2_dns_probe(id) ON DELETE CASCADE,run_id BIGINT NOT NULL DEFAULT 1,PRIMARY KEY(monitor_id,probe_id));
        INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms) VALUES
            ('inside.example',23456,true,10,500),('base.example',4333,true,30,800),('range.example',443,false,7,445)`)
	f.exec(`INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id,run_id) VALUES(1,$1,19)`, pid)
	for n := 0; n < 2; n++ {
		f.s = f.newService()
		if err := f.s.ensureDispatchMonitorSchema(f.ctx); err != nil {
			t.Fatal(err)
		}
		fresh := f.probe("new")
		m := f.monitors(false)
		if !reflect.DeepEqual(m["inside.example"].ProbeIDs, []int64{pid}) || m["inside.example"].CheckPort != 23456 ||
			m["inside.example"].ProbeMode != "selected" || !m["base.example"].Enabled || len(m["base.example"].ProbeIDs) > 0 ||
			m["range.example"].Enabled || len(f.tasks(fresh)) != 0 {
			t.Fatalf("legacy selection widened: %+v", m)
		}
	}
}

func TestPostgresAutomaticProbePoolInheritance(t *testing.T) {
	f := newSplitIntegration(t)
	const host = "192.0.2.207"
	f.poolAtPort(20111, host)
	a := f.monitors(false)["range.example"]
	if err := f.s.EnableAutomaticMonitorProbes(f.ctx, []DispatchProbeModeTarget{{a.ID, a.Host, a.Version}}); err != nil {
		t.Fatal(err)
	}
	tx := poolReuseTx(f)
	id, err := cloneDispatchPoolMonitorAtPort(f.ctx, tx, a.ID, host, 20111)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	next := f.probe("after-move")
	var mode string
	var port, count int
	if err = f.db.QueryRowContext(f.ctx, `SELECT probe_mode,check_port,(SELECT count(*) FROM v2_dispatch_monitor_probe WHERE monitor_id=$1 AND probe_id=$2)
        FROM v2_dispatch_monitor WHERE id=$1`, id, next).Scan(&mode, &port, &count); err != nil || mode != "all" || port != 20111 || count != 1 {
		t.Fatal("new pool monitor lost probe mode or port", err, mode, port, count)
	}
	if m := f.monitors(false)["base.example"]; len(m.ProbeIDs) != 1 || m.ProbeMode != "selected" {
		t.Fatalf("unrelated assignment changed: %v", m)
	}
}

func TestPostgresProbeActivityIndependentChannels(t *testing.T) {
	f := newDispatchDeleteIntegration(t)
	pid := f.probe("activity")
	dns := 8
	read := func() ProbeActivity {
		acts, err := f.s.ListProbeActivity(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return acts[pid]
	}
	if err := f.s.RecordProbeReceipt(f.ctx, pid, ProbeReceipt{DNS: &dns}); err != nil {
		t.Fatal(err)
	}
	if a := read(); a.DNSAt <= 0 || a.MonitorAt != 0 || a.LastResultAt != 0 {
		t.Fatal(a)
	}
	if err := f.s.RecordProbeReceipt(f.ctx, pid, ProbeReceipt{Monitor: &[4]int{112, 2, 15, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordProbeResultTime(f.ctx, pid); err != nil {
		t.Fatal(err)
	}
	if a := read(); a.DNS != 8 || a.Entries != 112 || a.Ports != 2 || a.Pool != 15 || a.Runs != 1 || a.MonitorAt <= 0 || a.LastResultAt <= 0 {
		t.Fatal(a)
	}
	if err := f.s.RecordProbeReceipt(f.ctx, pid, ProbeReceipt{Monitor: &[4]int{}}); err != nil {
		t.Fatal(err)
	}
	if a := read(); a.Entries+a.Ports+a.Pool+a.Runs != 0 || a.MonitorAt == 0 || a.DNS != 8 {
		t.Fatal(a)
	}
	if err := f.s.RecordProbeReceipt(f.ctx, pid, ProbeReceipt{DNS: &dns, Reconnected: true}); err != nil {
		t.Fatal(err)
	}
	if a := read(); a.DNSAt+a.MonitorAt != 0 || a.LastResultAt == 0 {
		t.Fatal(a)
	}
	if _, err := f.s.DeleteDNSProbe(f.ctx, pid); err != nil {
		t.Fatal(err)
	}
	if a := read(); a != (ProbeActivity{}) {
		t.Fatal("activity not removed", a)
	}
}
