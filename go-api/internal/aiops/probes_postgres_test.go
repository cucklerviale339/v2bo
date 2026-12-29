package aiops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"forest/go-api/internal/admin"
)

// Runs only inside TestPostgresAIUpgradeAndOperationalFlow's disposable
// pre-upgrade schema. No DNS, public addresses, real agent or SSH is used.
func exerciseAIProbes(t *testing.T, db *sql.DB, s *Service, panel *admin.DBService) {
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	count := func(q string) int {
		t.Helper()
		var x int
		if e := db.QueryRowContext(ctx, q).Scan(&x); e != nil {
			t.Fatal(e)
		}
		return x
	}
	session, turn := sshBatchSessionTurn(t, db, 1)
	staff, _ := sshBatchSessionTurn(t, db, 2)
	seq := 0
	tool := func(name, body string) (ToolOutcome, error) {
		seq++
		return s.callTool(ctx, 1, session, ToolCall{ID: fmt.Sprintf("turn:%d:fixture:%d", turn, seq), Function: ToolFunction{Name: name, Arguments: body}})
	}
	good := func(name, body string) ToolOutcome {
		t.Helper()
		r, e := tool(name, body)
		if e != nil || strings.Contains(r.Content, "never-send") || strings.Contains(r.Content, "token_plaintext") || strings.Contains(r.Content, "install_command") {
			t.Fatal(name, e, r.Content)
		}
		return r
	}
	now := time.Now().Unix()
	exec(`INSERT INTO v2_dns_probe(id,name,token_hash,token_plaintext,enabled,public_ip,last_heartbeat_at,created_at,updated_at)
 SELECT i,'agent-'||i,lpad(i::text,64,'0'),'never-send-'||i,CASE WHEN i=4 THEN 0 ELSE 1 END,'192.0.2.20',
 CASE WHEN i=3 THEN $1::bigint-1000 WHEN i=5 THEN NULL WHEN i=6 THEN $1::bigint+1000 ELSE $1::bigint END,1,1 FROM generate_series(1,6) i`, now)
	exec(`INSERT INTO v2_dispatch_monitor(id,host,check_port,enabled,check_interval_sec,tcp_timeout_ms) VALUES (7,'base.example',23135,true,30,4000),(8,'inside.example',8443,false,30,3000);
 INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) VALUES(7,1),(7,2),(8,2);
 INSERT INTO v2_dispatch_check_target(id,kind,host,port,check_interval_sec,tcp_timeout_ms,created_at)
 VALUES(7,'pool','192.0.2.25',443,30,3000,1);
 INSERT INTO v2_dispatch_check_binding(target_id,probe_id,probe_name) VALUES(7,1,'agent-1');
 SELECT setval(pg_get_serial_sequence('v2_dispatch_check_target','id'),20,true)`)
	if _, e := s.callTool(ctx, 2, staff, ToolCall{ID: "staff", Function: ToolFunction{Name: "probes_list", Arguments: "{}"}}); !errors.Is(e, ErrForbidden) {
		t.Fatal("staff", e)
	}
	probes := good("probes_list", `{}`)
	for _, v := range []string{`"online":2`, `"offline":1`, `"known_online_exits":1`, `"never_seen":1`, `"invalid_clock":1`, `"disabled"`} {
		if !strings.Contains(probes.Content, v) {
			t.Fatal("probe overview", probes.Content)
		}
	}
	targets := good("entry_probe_targets", `{"host":"Base.Example."}`).Content
	if !strings.Contains(targets, `"monitor_id":7`) || !strings.Contains(targets, `"port":23135`) || strings.Contains(targets, "user_ids") || strings.Contains(targets, "pool_id") {
		t.Fatal(targets)
	}
	var firstPage struct {
		Revision string `json:"revision"`
	}
	if json.Unmarshal([]byte(targets), &firstPage) != nil || len(firstPage.Revision) != 64 {
		t.Fatal(targets)
	}
	exec(`UPDATE v2_dispatch_monitor SET check_port=443 WHERE id=7`)
	if _, e := tool("entry_probe_targets", fmt.Sprintf(`{"host":"Base.Example.","revision":"%s"}`, firstPage.Revision)); !errors.Is(e, ErrConflict) {
		t.Fatal("stale page", e)
	}
	exec(`UPDATE v2_dispatch_monitor SET check_port=23135 WHERE id=7`)
	if coverage := good("entry_coverage", "{}").Content; !strings.Contains(coverage, "no_fresh_sample") || !strings.Contains(coverage, "not_configured") || strings.Contains(coverage, "inside.example") {
		t.Fatal(coverage)
	}
	exec(`UPDATE v2_dispatch_monitor SET enabled=false WHERE id=7`)
	if coverage := good("entry_coverage", "{}").Content; !strings.Contains(coverage, "disabled") {
		t.Fatal(coverage)
	}
	exec(`UPDATE v2_dispatch_monitor SET enabled=true WHERE id=7`)
	if refs := good("host_references", `{"host":"base.example"}`).Content; !strings.Contains(refs, "vmess") || strings.Contains(refs, "password") {
		t.Fatal(refs)
	}
	detail := good("entry_health_detail", `{"monitor_id":7,"limit":1}`).Content
	if !strings.Contains(detail, `"next_offset":1`) || !strings.Contains(detail, `"total":2`) {
		t.Fatal(detail)
	}
	for _, query := range []string{"backup_ips_list", "entry_probe_targets"} {
		if !strings.Contains(good(query, "{}").Content, `"pool_id":7`) {
			t.Fatal("missing pool", query)
		}
	}
	if count(`SELECT count(*) FROM v2_dispatch_check_binding`) != 1 {
		t.Fatal("read added pool bindings")
	}
	for _, bad := range []string{`{"reason":"invalid"}`, `{"monitor_ids":[7],"host":"a.example","reason":"invalid"}`, `{"pool_ids":[7],"port":80,"reason":"invalid"}`, `{"monitor_ids":[7,7],"reason":"invalid"}`, `{"monitor_ids":[7],"probe_ids":[],"reason":"invalid"}`, `{"monitor_ids":[-7],"reason":"invalid"}`, `{"monitor_ids":[8],"reason":"disabled"}`, `{"monitor_ids":[7],"probe_ids":[4],"reason":"not bound"}`, `{"monitor_ids":[7],"pool_ids":[7],"probe_ids":[2],"reason":"partial membership"}`, `{"monitor_ids":[7],"probe_ids":[1,1],"reason":"repeated"}`, `{"monitor_ids":[7],"probe_ids":[0],"reason":"zero"}`} {
		if _, e := tool("entry_probe_run", bad); !errors.Is(e, ErrValidation) && !errors.Is(e, ErrConflict) {
			t.Fatal("unsafe request", bad, e)
		}
	}
	const mon = `{"monitor_ids":[7],"reason":"manual fixture"}`
	const both = `{"monitor_ids":[7],"pool_ids":[7],"probe_ids":[1],"reason":"mixed fixture"}`
	for _, change := range []struct {
		q, undo string
		want    error
	}{
		{`UPDATE v2_dispatch_monitor SET version=2,check_port=443 WHERE id=7`, `UPDATE v2_dispatch_monitor SET version=3,check_port=23135 WHERE id=7`, ErrConflict},
		{`UPDATE v2_dispatch_monitor_probe SET run_id=run_id+1 WHERE monitor_id=7`, `SELECT 1`, ErrConflict},
		{`UPDATE v2_dns_probe SET last_heartbeat_at=1 WHERE id=1`, fmt.Sprintf("UPDATE v2_dns_probe SET last_heartbeat_at=%d WHERE id=1", now), ErrConflict},
		{`UPDATE v2_user SET is_admin=0,is_staff=1 WHERE id=1`, `UPDATE v2_user SET is_admin=1,is_staff=0 WHERE id=1`, ErrForbidden},
	} {
		p := good("entry_probe_run", mon)
		if !p.Pending || p.ActionID <= 0 {
			t.Fatal("missing approval")
		}
		exec(change.q)
		if _, e := s.ApproveAction(ctx, 1, session, p.ActionID); !errors.Is(e, change.want) {
			t.Fatal("changed subject", change.q, e)
		}
		exec(change.undo)
		if _, e := s.RejectAction(ctx, 1, session, p.ActionID); e != nil {
			t.Fatal(e)
		}
	}
	if count(`SELECT count(*) FROM v2_dispatch_check_run`) != 0 {
		t.Fatal("a rejected proposal created a check")
	}
	p := good("entry_probe_run", both)
	done, e := s.ApproveAction(ctx, 1, session, p.ActionID)
	if e != nil || done.Status != "succeeded" || done.ApprovalMode != "manual" || !strings.Contains(done.Output, "run_id=") || strings.Contains(string(done.Payload), "never-send") {
		t.Fatal(done, e)
	}
	if _, e := s.ApproveAction(ctx, 1, session, p.ActionID); !errors.Is(e, ErrConflict) {
		t.Fatal("replayed action", e)
	}
	if count(`SELECT count(*) FROM v2_dispatch_check_run`) != 1 {
		t.Fatal("wrong queue length")
	}
	runID := count(`SELECT id FROM v2_dispatch_check_run`)
	read := func(id, offset int) probeRunPage {
		t.Helper()
		r := good("entry_probe_result", fmt.Sprintf(`{"run_id":%d,"limit":1,"offset":%d}`, id, offset))
		var page probeRunPage
		if json.Unmarshal([]byte(r.Content), &page) != nil || len(page.Items) != 1 {
			t.Fatal(r.Content)
		}
		return page
	}
	if first := read(runID, 0); first.Status != "running" || first.Total != 2 || first.NextOffset == nil || first.Items[0].Status != "pending" {
		t.Fatal(first)
	}
	var tasks []admin.DNSProbeTask
	tasks, e = panel.ListDispatchCheckTasks(ctx, 1)
	if e != nil || len(tasks) != 3 {
		t.Fatal("queue tasks", tasks, e)
	}
	var reports []admin.DNSProbeResult
	for _, x := range tasks {
		if x.CheckHost == "192.0.2.25" && len(reports) == 0 {
			continue
		} // continuous pool first
		success := x.CheckHost == "base.example"
		var latency *int64
		fail := ""
		if success {
			ms := int64(11)
			latency = &ms
		} else {
			fail = "never-send-raw-agent-output"
		}
		reports = append(reports, admin.DNSProbeResult{ResultID: fmt.Sprintf("fixture-%d-1", len(reports)), TargetID: x.TargetID, RunID: x.RunID, TargetVersion: x.TargetVersion, Success: &success, Error: fail, LatencyMS: latency, ResolvedIP: "192.0.2.55"})
	}
	if len(reports) != 2 {
		t.Fatal("missing run tasks", tasks)
	}
	summary, e := panel.ReportDispatchCheckResults(ctx, 1, admin.DNSProbeResultsRequest{Results: reports})
	if e != nil || summary.Accepted != 2 {
		t.Fatal("report", summary, e)
	}
	first, last := read(runID, 0), read(runID, 1)
	if first.Status != "completed" || first.Received != 2 || first.Failed != 1 || first.Items[0].Status != "passed" || last.Items[0].Status != "failed" || last.NextOffset != nil {
		t.Fatal(first, last)
	}
	if count(`SELECT count(*) FROM v2_dispatch_monitor_state`) != 0 || count(`SELECT count(*) FROM v2_dispatch_check_binding WHERE target_id=7 AND reported_at IS NOT NULL`) != 0 {
		t.Fatal("run changed continuous state")
	}
	exec(`UPDATE v2_ai_session SET access_mode='full',full_access_by=1 WHERE id=$1`, session)
	exec(`UPDATE v2_ai_turn SET access_mode='full',status='running' WHERE id=$1`, turn)
	p = good("entry_probe_run", mon)
	if _, e = s.automaticActionResult(ctx, 1, session, turn, p); e != nil {
		t.Fatal(e)
	}
	id := count(`SELECT max(id) FROM v2_dispatch_check_run`)
	if id == runID {
		t.Fatal("authorized operation did not enqueue")
	}
	exec(`UPDATE v2_dispatch_check_run SET deadline_at=1 WHERE id=$1`, id)
	if missing := read(id, 0); missing.Status != "timeout" || missing.Items[0].Status != "missing" || missing.Missing != 2 {
		t.Fatal(missing)
	}
	if count(`SELECT count(*) FROM v2_dispatch_check_run WHERE status='running'`) != 1 {
		t.Fatal("reading the result changed the queue")
	}
	// Omitting probe_ids expands bindings per target. Count distinct peers
	// across the plan, even when no individual target exceeds the limit.
	exec(`INSERT INTO v2_dns_probe(id,name,token_hash,enabled,last_heartbeat_at,created_at,updated_at)
 SELECT i,'agent-'||i,lpad(i::text,64,'0'),1,$1,1,1 FROM generate_series(101,119) i`, time.Now().Unix())
	exec(`INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) SELECT 7,i FROM generate_series(101,110) i;
 INSERT INTO v2_dispatch_check_binding(target_id,probe_id,probe_name) SELECT 7,i,'agent-'||i FROM generate_series(111,119) i`)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	all := admin.AIProbeSelection{MonitorIDs: []int64{7}, PoolIDs: []int64{7}}
	if _, err = panel.CaptureAIProbePlan(ctx, tx, all); !errors.Is(err, admin.ErrDNSProbeInvalidRequest) {
		t.Fatal("21 distinct probes must be rejected", err)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM v2_dispatch_check_binding WHERE target_id=7 AND probe_id=119`); err != nil {
		t.Fatal(err)
	}
	if targets, err := panel.CaptureAIProbePlan(ctx, tx, all); err != nil || len(targets) != 2 {
		t.Fatal("20 distinct probes with one shared binding must be accepted", err)
	}
}
