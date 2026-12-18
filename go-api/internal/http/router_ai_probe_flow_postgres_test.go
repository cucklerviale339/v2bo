package httpapi

import (
	"context"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
	"forest/go-api/internal/probeagent"
)

// Exercise the actual protocol on a loopback TLS server. No DNS lookup or
// outbound TCP check takes place. Use different observations for the first
// (continuous) check and the following one-shot task to detect cross-writes.
type isolatedProbeChecker struct {
	t     *testing.T
	calls atomic.Int32
}

func (c *isolatedProbeChecker) Check(_ context.Context, host string, port int, timeout time.Duration) probeagent.CheckResult {
	if host != "entry.example.test" || port != 23135 || timeout != 3*time.Second {
		c.t.Errorf("unexpected configured target %q:%d (%v)", host, port, timeout)
	}
	if c.calls.Add(1) == 1 {
		return probeagent.CheckResult{Error: "fixture continuous failure"}
	}
	ms := int64(17)
	return probeagent.CheckResult{Success: true, LatencyMS: &ms, ResolvedIP: "192.0.2.77"}
}

func newProbeLoopbackDatabase(t *testing.T) (*sql.DB, func(string, ...any)) {
	t.Helper()
	dsn := os.Getenv("DNS_FAILOVER_TEST_DSN")
	if dsn == "" {
		t.Skip("DNS_FAILOVER_TEST_DSN not set")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("expected a disposable PostgreSQL test URL")
	}
	root, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	schema := fmt.Sprintf("probe_loopback_%d", time.Now().UnixNano())
	if _, err = root.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := root.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	install, err := os.ReadFile("../../../database/install.pgsql.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(install))
	exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at) VALUES
 (77,'qa@example.test','disabled','u77','t77',1,1,50000,1,1);
 INSERT INTO v2_server_group(id,name,created_at,updated_at) VALUES(1,'test',1,1);
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(7,'[1]','fixture','entry.example.test','443',443,'1','tcp',1,1,1)`)
	return db, exec
}
func TestAIProbeQueueThroughAgentAndRouter(t *testing.T) {
	db, exec := newProbeLoopbackDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cfg := config.Config{AdminPath: "localadmin"}
	panel := admin.NewDBService(cfg, db)
	if err := panel.InitializeDispatchMonitorSchema(ctx); err != nil {
		t.Fatal(err)
	}
	created, err := panel.CreateDNSProbe(ctx, admin.DNSProbeCreateRequest{Name: "Local fixture"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO v2_dispatch_monitor(id,host,check_port,enabled,check_interval_sec,tcp_timeout_ms)
 VALUES (7,'entry.example.test',23135,true,3600,3000)`)
	exec(`INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) VALUES(7,$1)`, created.Probe.ID)
	srv := httptest.NewTLSServer(NewRouter(cfg, WithDNSProbeService(panel)))
	defer srv.Close()
	checker := &isolatedProbeChecker{t: t}
	agent, err := probeagent.New(probeagent.Config{APIURL: srv.URL, Token: created.Secret, Interval: 250 * time.Millisecond, Version: "fixture-1"}, probeagent.WithHTTPClient(srv.Client()), probeagent.WithChecker(checker))
	if err != nil {
		t.Fatal(err)
	}
	live, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- agent.Run(live) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	await := func(label, query string, args ...any) {
		t.Helper()
		until := time.Now().Add(12 * time.Second)
		for {
			var ok bool
			if err := db.QueryRowContext(ctx, query, args...).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			if time.Now().After(until) {
				t.Fatalf("missing %s after %d checks", label, checker.calls.Load())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	await("continuous failure", `SELECT EXISTS (SELECT FROM v2_dispatch_monitor_state WHERE monitor_id=7 AND probe_id=$1 AND NOT success)`, created.Probe.ID)
	await("agent acknowledged one live entry and reported a failed check", `SELECT EXISTS(SELECT FROM v2_dns_probe_activity WHERE probe_id=$1 AND dns_at>0 AND monitor_at>0 AND dns_count=0 AND entry_count=1 AND port_count+pool_count+run_count=0 AND last_result_at>0)`, created.Probe.ID)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	sel := admin.AIProbeSelection{MonitorIDs: []int64{7}}
	plan, err := panel.CaptureAIProbePlan(ctx, tx, sel)
	if err != nil {
		t.Fatal(err)
	}
	id, err := panel.QueueAIProbePlan(ctx, tx, sel, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	await("one-shot success", `SELECT EXISTS (SELECT FROM v2_dispatch_check_run r
 JOIN v2_dispatch_check_target t ON t.run_id=r.id
 JOIN v2_dispatch_check_binding b ON b.target_id=t.id
 WHERE r.id=$1 AND r.status='completed' AND b.success AND b.latency_ms=17 AND b.resolved_ip='192.0.2.77')`, id)
	var unchanged bool
	if err = db.QueryRowContext(ctx, `SELECT NOT success FROM v2_dispatch_monitor_state WHERE monitor_id=7 AND probe_id=$1`, created.Probe.ID).Scan(&unchanged); err != nil || !unchanged || checker.calls.Load() != 2 {
		t.Fatal("one-shot result changed continuous observations", err, checker.calls.Load())
	}
}
