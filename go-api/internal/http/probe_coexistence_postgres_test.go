package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
)

// Two independent PostgreSQL schemas, two panels on different loopback ports,
// and two copies of the production probe CLI. No existing daemon is touched.
func TestPostgresProbeTwoPanelsRealProcesses(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("DNS_FAILOVER_TEST_DSN") == "" {
		t.Skip("needs Linux and a disposable PostgreSQL URL")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "forest-probe")
	build := exec.Command("go", "build", "-o", exe, "../../cmd/probe")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	t.Cleanup(cancel)
	type endpoint struct {
		db   *sql.DB
		id   int64
		path string
		cmd  *exec.Cmd
	}
	start := func(e *endpoint) {
		e.cmd = exec.CommandContext(ctx, exe, "-config", e.path, "-allow-local-http")
		if err := e.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmd := e.cmd
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Signal(os.Interrupt)
				_ = cmd.Wait()
			}
		})
	}
	makeSite := func(name string) *endpoint {
		t.Helper()
		db, sqlExec := newProbeLoopbackDatabase(t)
		sqlExec(`UPDATE v2_server_vmess SET host='127.0.0.1' WHERE id=7`)
		cfg := config.Config{AdminPath: "localadmin"}
		panel := admin.NewDBService(cfg, db)
		if err := panel.InitializeDispatchMonitorSchema(ctx); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(NewRouter(cfg, WithDNSProbeService(panel)))
		t.Cleanup(srv.Close)
		port := int64(srv.Listener.Addr().(*net.TCPAddr).Port)
		if err := panel.SaveDispatchMonitor(ctx, admin.DispatchMonitorSaveRequest{Host: "127.0.0.1", CheckPort: port, ProbeMode: admin.ProbeModeAll, Enabled: true, CheckIntervalSec: 1, TCPTimeoutMS: 1000}); err != nil {
			t.Fatal(err)
		}
		created, err := panel.CreateDNSProbe(ctx, admin.DNSProbeCreateRequest{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, probeInstanceID(srv.URL), "config.json")
		if err = os.Mkdir(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(map[string]any{"api_url": srv.URL, "token": created.Secret, "interval": 1})
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		e := &endpoint{db: db, id: created.Probe.ID, path: path}
		start(e)
		return e
	}
	a, b := makeSite("first"), makeSite("second")
	// Wait for an actual TCP observation and the following task receipt.
	await := func(e *endpoint, after int64) int64 {
		t.Helper()
		until := time.Now().Add(15 * time.Second)
		for time.Now().Before(until) {
			var at int64
			err := e.db.QueryRowContext(ctx, `SELECT COALESCE(max(a.last_result_at),0) FROM v2_dns_probe_activity a
         JOIN v2_dns_probe p ON p.id=a.probe_id
         JOIN v2_dispatch_monitor_state st ON st.probe_id=p.id
         WHERE p.id=$1 AND p.version='forest-probe/2' AND p.last_heartbeat_at>0 AND st.success AND st.resolved_ip='127.0.0.1'
         AND a.dns_at>0 AND a.monitor_at>0 AND a.entry_count=1 AND a.dns_count+a.port_count+a.pool_count+a.run_count=0`, e.id).Scan(&at)
			if err != nil {
				t.Fatal(err)
			}
			if at > after {
				return at
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("missing fresh receipt/observation on %s", filepath.Base(filepath.Dir(e.path)))
		return 0
	}
	first, second := await(a, 0), await(b, 0)
	if err := a.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := a.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	second = await(b, second)
	start(a)
	await(a, first)
	await(b, second)
	if a.path == b.path {
		t.Fatal("configuration collision")
	}
}
