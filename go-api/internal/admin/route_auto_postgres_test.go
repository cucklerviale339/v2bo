package admin

import (
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// Fixture edits after cutover must use the same transaction-local writer
// marker as the actual server, never weaken the database's write barriers.
func scopedFixtureEdit(t *testing.T, f *splitIntegration, query string, args ...any) {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(f.ctx, `SET LOCAL forest.route_command='on'`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(f.ctx, query, args...); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func newScopedAutoFixture(t *testing.T) (*splitIntegration, int64) {
	t.Helper()
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	f := newSplitIntegration(t)
	if err := f.s.ensureInvestigation(f.ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Unix()
	armed := at - 10*86400
	f.exec(`UPDATE v2_server_vmess SET port='18443' WHERE id=7`)
	f.exec(`INSERT INTO v2_dispatch_investigation_group
   (id,root_id,name,kind,host,monitor_id,epoch_at,created_at,address_id,policy)
   VALUES(405,405,'automatic test','observation','range.example',0,$1,$1,1,'smart')`, armed)
	f.exec(`INSERT INTO v2_entry_scope_policy(address_id,receive_group,enabled,armed_at) VALUES(1,405,true,$1)`, armed)
	f.exec(`INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
   VALUES (1,15,405,$1,'manual'),(1,5,405,$1,'manual'),(1,52,NULL,$1,'manual')`, armed)
	f.exec(`UPDATE v2_entry_routing SET enabled=true,auto_enabled=true,switched_at=$1 WHERE id=1`, armed)
	f.exec(`UPDATE v2_entry_routing SET auto_armed_at=$1 WHERE id=1`, armed)
	f.s.invalidateDispatchCatalog()
	return f, at
}

func scopedAutoPlan(t *testing.T, f *splitIntegration, record bool) *RouteCommand {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	c, err := f.s.planAutomaticRoute(f.ctx, tx, 405, time.Now().Unix(), record)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return c
}

func scopedAutoApply(t *testing.T, f *splitIntegration, c *RouteCommand) {
	t.Helper()
	if c == nil {
		t.Fatal("no automatic command")
	}
	revision, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil || len(revision) != 64 {
		t.Fatal(revision, err)
	}
	c.Revision = revision
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err != nil {
		t.Fatal(err)
	}
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err != nil {
		t.Fatalf("repeat submission was not idempotent: %v", err)
	}
}

func TestPostgresScopedAutoReceptionOnlyNewValidUsers(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
  SELECT id,'scoped-'||id||'@example.test','hash','00000000-0000-0000-0000-'||lpad(id::text,12,'0'),
  lpad(id::text,32,'0'),1,CASE WHEN id=57 THEN NULL ELSE 1 END,1000000,$1,$1
  FROM unnest(ARRAY[51,52,53,54,55,56,57]) id`, at-10)
	f.exec(`UPDATE v2_user SET expired_at=$1 WHERE id=53`, at-1)
	f.exec(`UPDATE v2_user SET u=transfer_enable WHERE id=54`)
	f.exec(`UPDATE v2_user SET plan_id=1,expired_at=$1 WHERE id=55`, at+86400)
	// The same-second unban must not revive a stale first activation. An actual
	// first purchase after registration, on the other hand, is eligible.
	f.exec(`UPDATE v2_user SET banned=1 WHERE id=56; UPDATE v2_user SET banned=0 WHERE id=56;
   UPDATE v2_user SET plan_id=1 WHERE id=57`)
	f.exec(`UPDATE v2_user SET plan_id=1 WHERE id=150`)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "move" || c.Group != 0 || c.Target != 405 || !reflect.DeepEqual(c.Users, []int64{51, 57}) {
		t.Fatal(c)
	}
	scopedAutoApply(t, f, c)
	if again := scopedAutoPlan(t, f, true); again != nil {
		t.Fatal("duplicate admission", again)
	}
	var moved, held, recorded bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_assignment WHERE address_id=1 AND user_id=51 AND group_id=405),
   EXISTS(SELECT FROM v2_entry_assignment WHERE address_id=1 AND user_id=52 AND group_id IS NULL),
   (SELECT count(*) FROM v2_entry_auto_evidence)=1`).Scan(&moved, &held, &recorded); err != nil || !moved || !held || !recorded {
		t.Fatal("missing or duplicate event", moved, held, recorded, err)
	}
	// A successful preview from the old settings must not be replayed after a pause.
	f.exec(`UPDATE v2_entry_routing SET auto_enabled=false WHERE id=1`)
	if _, err := f.s.previewAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("paused automatic action succeeded")
	}
	if err := f.s.runScopedAutomation(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresScopedObservationAndReleaseEvidence(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.pool("192.0.2.231")
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("promoted before observation", c)
	}
	f.exec(`UPDATE v2_entry_auto_checkpoint SET from_at=$1 WHERE group_id=405`, at-stableObserveSeconds-100)
	f.exec(`INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,relation_version,generation,binding_version,epoch,
   insider_version,node_version,source,host,port,delivered_at,precise)
   SELECT a.user_id,'vmess-7',a.address_id,a.group_id,a.version,g.generation,b.version,r.epoch,r.insider_version,r.node_version,
    'group',g.host,18443,CASE WHEN a.user_id=15 THEN $1::bigint ELSE $2::bigint END,true FROM v2_entry_assignment a
    JOIN v2_dispatch_investigation_group g ON g.id=a.group_id JOIN v2_entry_routing r ON r.id=1
    JOIN v2_node_address_binding b ON b.address_group_id=a.address_id WHERE a.group_id=405`, at-stableObserveSeconds-50, at-1)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "promote" || c.Policy != "stable" || c.Host != "192.0.2.231" || !reflect.DeepEqual(c.Users, []int64{15}) {
		t.Fatal(c)
	}
	revision, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil {
		t.Fatal(err)
	}
	c.Revision = revision
	f.exec(`UPDATE v2_entry_receipt_issue SET failure_at=$1 WHERE id=1`, at-100)
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("evidence gap did not invalidate preview")
	}
	if c = scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("promoted despite evidence gap", c)
	}
	f.exec(`UPDATE v2_entry_receipt_issue SET failure_at=0 WHERE id=1`)
	c = scopedAutoPlan(t, f, true)
	scopedAutoApply(t, f, c)
	var phase string
	if err = f.db.QueryRow(`SELECT g.lifecycle_role FROM v2_entry_assignment a JOIN v2_dispatch_investigation_group g
   ON g.id=a.group_id WHERE a.address_id=1 AND a.user_id=15`).Scan(&phase); err != nil || phase != "stable" {
		t.Fatal(phase, err)
	}
}

func TestPostgresScopedOutageSingleProbeTemporaryOnly(t *testing.T) {
	f, _ := newScopedAutoFixture(t)
	f.pool("192.0.2.231", "192.0.2.232")
	f.confirmedTimeout("range.example")
	f.exec(`UPDATE v2_dispatch_history SET payload=jsonb_set(payload,'{resolved_ip}',to_jsonb('192.0.2.231'::text))
    WHERE host='range.example' AND source='entry' AND kind='sample' AND success`)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "temporary" || c.Host != "192.0.2.232" || c.Hours != 24 || len(c.Users) != 0 || c.autoProof.Isolated {
		t.Fatal(c)
	}
	before := f.snapshot("v2_entry_assignment")
	scopedAutoApply(t, f, c)
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment")) {
		t.Fatal("a maintenance switch changed the membership")
	}
	var original, temp string
	if err := f.db.QueryRow(`SELECT host,temporary_host FROM v2_dispatch_investigation_group WHERE id=405`).Scan(&original, &temp); err != nil ||
		original != "range.example" || temp != c.Host {
		t.Fatal(original, temp, err)
	}
	scopedFixtureEdit(t, f, `UPDATE v2_entry_maintenance SET review_at=1 WHERE group_id=405`)
	if c = scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("maintenance expiry cannot start an automatic return", c)
	}
}

func multiProbeAutoFixture(t *testing.T) (*splitIntegration, int64) {
	t.Helper()
	f, at := newScopedAutoFixture(t)
	second := f.probe("independent line")
	f.exec(`UPDATE v2_dns_probe SET public_ip='192.0.2.8' WHERE id=$1`, second)
	f.save("range.example", f.pid, second)
	_, err := f.s.SaveDispatchPool(f.ctx, []DispatchPoolSave{
		{IP: "192.0.2.231", Port: 18443, Enabled: true, CheckIntervalSec: 30, TCPTimeoutMS: 500},
		{IP: "192.0.2.232", Port: 18443, Enabled: true, CheckIntervalSec: 30, TCPTimeoutMS: 500},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range []int64{f.pid, second} {
		task := f.tasks(pid)["range.example"]
		controls, e := f.s.ListDispatchCheckTasks(f.ctx, pid)
		if e != nil || len(controls) != 2 {
			t.Fatal(controls, e)
		}
		var results, checks []DNSProbeResult
		yes, no, lat := true, false, int64(10)
		for n := 1; n <= 26; n++ {
			r := DNSProbeResult{ResultID: fmt.Sprintf("target-%d", n), TargetID: task.TargetID, TargetVersion: task.TargetVersion,
				RunID: task.RunID, ResolvedIP: "192.0.2.100", Success: &yes, LatencyMS: &lat}
			if n > 3 {
				r.Success = &no
				r.LatencyMS = nil
				r.Error = "timeout"
			}
			results = append(results, r)
			for _, v := range controls {
				checks = append(checks, DNSProbeResult{ResultID: fmt.Sprintf("ctrl%d-%d", -v.TargetID, n), TargetID: v.TargetID, TargetVersion: v.TargetVersion,
					RunID: v.RunID, ResolvedIP: v.CheckHost, Success: &yes, LatencyMS: &lat})
			}
		}
		counts, e := f.s.ReportDispatchProbeResults(f.ctx, pid, DNSProbeResultsRequest{Results: results})
		if e != nil || counts.Accepted != len(results) {
			t.Fatal(counts, e)
		}
		counts, e = f.s.ReportDispatchCheckResults(f.ctx, pid, DNSProbeResultsRequest{Results: checks})
		if e != nil || counts.Accepted != len(checks) {
			t.Fatal(counts, e)
		}
	}
	// Change only our isolated test schema's receipt clock. A full period of
	// successful controls spans the first failure and the confirmation window.
	f.exec(`UPDATE v2_dispatch_history SET created_at=$1::bigint-(26-sequence)*30,
   payload=jsonb_set(payload,'{reported_at}',to_jsonb($1::bigint-(26-sequence)*30))
   WHERE host IN('range.example','192.0.2.231','192.0.2.232')`, at)
	f.exec(`UPDATE v2_dispatch_monitor_state SET reported_at=$1 WHERE resolved_ip='192.0.2.100'`, at)
	f.exec(`UPDATE v2_dispatch_check_binding SET reported_at=$1`, at)
	f.exec(`INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,relation_version,generation,binding_version,epoch,
   insider_version,node_version,source,host,port,delivered_at,precise)
   SELECT a.user_id,'vmess-7',a.address_id,a.group_id,a.version,g.generation,b.version,r.epoch,r.insider_version,r.node_version,
    'group',g.host,18443,$1,true FROM v2_entry_assignment a JOIN v2_dispatch_investigation_group g ON g.id=a.group_id
    JOIN v2_entry_routing r ON r.id=1 JOIN v2_node_address_binding b ON b.address_group_id=a.address_id
    WHERE a.group_id=405 AND a.user_id=15`, at-720)
	return f, at
}

func TestPostgresScopedOutageVerifiedSplitAndGaps(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "split" || c.Host == "" || c.ReserveHost == "" || c.Host == c.ReserveHost ||
		!reflect.DeepEqual(c.Users, []int64{15}) || !c.autoProof.Isolated {
		t.Fatal(c)
	}
	f.exec(`UPDATE v2_entry_receipt_issue SET failure_at=$1 WHERE id=1`, at-800)
	if next := scopedAutoPlan(t, f, true); next == nil || next.Action != "temporary" || next.autoProof.Isolated {
		t.Fatal("gap allowed split", next)
	}
	f.exec(`UPDATE v2_entry_receipt_issue SET failure_at=0 WHERE id=1`)
	f.exec(`UPDATE v2_dns_probe SET public_ip='192.0.2.7' WHERE public_ip='192.0.2.8'`)
	if next := scopedAutoPlan(t, f, true); next == nil || next.Action != "temporary" || next.autoProof.Isolated {
		t.Fatal("same network counted twice", next)
	}
	f.exec(`UPDATE v2_dns_probe SET public_ip='192.0.2.8' WHERE id<>$1`, f.pid)
	scopedAutoApply(t, f, c)
	var moved, held bool
	err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_assignment a JOIN v2_dispatch_investigation_group g ON g.id=a.group_id
    WHERE a.user_id=15 AND g.host=$1 AND g.id<>405 AND g.kind='observation' AND g.address_id=1),
   EXISTS(SELECT FROM v2_entry_assignment a JOIN v2_dispatch_investigation_group g ON g.id=a.group_id
    JOIN v2_entry_maintenance m ON m.group_id=g.id WHERE a.user_id=5 AND g.id=405 AND g.host='range.example'
    AND g.temporary_host=$2)`, c.Host, c.ReserveHost).Scan(&moved, &held)
	if err != nil || !moved || !held {
		t.Fatal(moved, held, err)
	}
}

func TestPostgresScopedWhitelistOnlyRepeatsAfterReviewedIncident(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	scopedFixtureEdit(t, f, `UPDATE v2_dispatch_investigation_group SET lifecycle_role='whitelist',epoch_at=$1 WHERE id=405`, at-11000)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "temporary" || !c.autoProof.Isolated {
		t.Fatal("first incident should preserve membership", c)
	}
	f.exec(`WITH incident AS (INSERT INTO v2_entry_change(actor,request_id,request_hash,command,group_id,created_at,summary,detail,address_id,routing_epoch)
  VALUES(0,'incident','test','temporary',405,$1,'{}','{}',1,1) RETURNING id)
  INSERT INTO v2_entry_auto_evidence(change_id,digest,checked_at,source_group,failure_at,isolated,role)
  SELECT id,'test',$1,405,$2,true,'whitelist' FROM incident`, at-12000, at-12700)
	if c = scopedAutoPlan(t, f, true); c == nil || c.Action != "temporary" {
		t.Fatal("same incident was counted twice", c)
	}
	f.exec(`INSERT INTO v2_entry_change(actor,request_id,request_hash,command,group_id,created_at,summary,detail,address_id,routing_epoch)
  VALUES(7,'return','test','return',405,$1,'{}','{}',1,1)`, at-11000)
	if c = scopedAutoPlan(t, f, true); c == nil || c.Action != "split" {
		t.Fatal("valid repeat not recognized", c)
	}
	f.exec(`UPDATE v2_entry_change SET marked_at=$1,closed_at=$1 WHERE request_id='incident'`, at-100)
	if c = scopedAutoPlan(t, f, true); c == nil || c.Action != "temporary" {
		t.Fatal("retracted fault counted", c)
	}
}

func TestPostgresScopedSchedulerRestartAndPause(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	f.exec(`UPDATE v2_dispatch_auto_split_settings SET enabled=true WHERE id=1`)
	f.exec(`UPDATE v2_dispatch_investigation_settings SET enabled=true WHERE id=1`)
	if err := f.s.SaveDispatchAutoSplit(f.ctx, DispatchAutoSplitSettings{Enabled: true, EntryWindowMinutes: 5, GlobalWindowMinutes: 10, GlobalMax: 1}); err == nil {
		t.Fatal("retired auto-split settings could still be written")
	}
	if err := f.s.SaveInvestigation(f.ctx, InvestigationSettings{Enabled: true, Revision: 1, EntryWindowMinutes: 5, GlobalWindowMinutes: 10, GlobalMax: 1}); err == nil {
		t.Fatal("retired investigation settings could still be written")
	}
	if _, err := f.s.GetInvestigation(f.ctx, 1); err == nil {
		t.Fatal("legacy investigation read remained active")
	}
	if _, err := f.s.GetDispatchAutoSplit(f.ctx); err == nil {
		t.Fatal("legacy auto-split read remained active")
	}
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
  VALUES(65,'scheduler@example.test','hash','00000000-0000-0000-0000-000000000065','00000000000000000000000000000065',1,1,1000000,$1,$1)`, at-1)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	legacy := f.snapshot("v2_dispatch_investigation_member", "v2_dispatch_global_member", "v2_node_address_rule", "v2_insider_rule")
	if err := f.s.runDispatchAutoSplitCycle(f.ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := f.s.runInvestigationCycle(f.ctx); err != nil {
			t.Fatal(err)
		}
		var moved bool
		if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_assignment WHERE address_id=1 AND group_id=405 AND user_id=65)`).Scan(&moved); err != nil {
			t.Fatal(err)
		}
		if moved {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduled reception did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !reflect.DeepEqual(legacy, f.snapshot("v2_dispatch_investigation_member", "v2_dispatch_global_member", "v2_node_address_rule", "v2_insider_rule")) {
		t.Fatal("a legacy writer still mutated assignments after cutover")
	}
	committed := f.snapshot("v2_entry_assignment", "v2_entry_change", "v2_entry_auto_evidence")
	next := f.newService()
	next.dispatchCatalog = f.s.dispatchCatalog
	f.s = next
	if err := next.runInvestigationCycle(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	if err := next.runInvestigationCycle(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE v2_entry_routing SET auto_enabled=false WHERE id=1`)
	if err := next.runInvestigationCycle(f.ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(committed, f.snapshot("v2_entry_assignment", "v2_entry_change", "v2_entry_auto_evidence")) {
		t.Fatal("restart or pause replayed a completed command")
	}
}

func TestPostgresScopedEligibilityInterruptionRejectsPastProof(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	if c := scopedAutoPlan(t, f, true); c == nil || c.Action != "split" {
		t.Fatal("missing baseline", c)
	}
	// A routine counter change is not an interruption.
	f.exec(`UPDATE v2_user SET d=d+1 WHERE id=15`)
	if c := scopedAutoPlan(t, f, true); c == nil || c.Action != "split" {
		t.Fatal("ordinary usage changed the observation clock", c)
	}
	f.exec(`UPDATE v2_user SET expired_at=$1 WHERE id=15`, at-1)
	f.exec(`UPDATE v2_user SET expired_at=$1 WHERE id=15`, at+86400)
	if c := scopedAutoPlan(t, f, true); c == nil || c.Action != "temporary" || len(c.Users) > 0 {
		t.Fatal("renewal reused pre-expiry delivery evidence", c)
	}
}

func TestPostgresScopedHoldAndBindingInterruptObservation(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal(c)
	}
	f.exec(`UPDATE v2_entry_auto_checkpoint SET from_at=$1 WHERE group_id=405`, at-stableObserveSeconds-1)
	// Intentionally leave epoch_at and generation unchanged. Even a hold and
	// release within one timestamp changes whether proof may be used.
	scopedFixtureEdit(t, f, `INSERT INTO v2_entry_maintenance
   (group_id,actor,host,monitor_id,original,started_at,review_at,note)
   VALUES (405,7,'range.example',0,'{}',1,1,'manual hold')`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("held group was processed", c)
	}
	scopedFixtureEdit(t, f, `DELETE FROM v2_entry_maintenance WHERE group_id=405`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("released group replayed old work", c)
	}
	var from int64
	if err := f.db.QueryRow(`SELECT from_at FROM v2_entry_auto_checkpoint WHERE group_id=405`).Scan(&from); err != nil || from < at {
		t.Fatal("old stability clock survived a hold", from, err)
	}
	before := f.snapshot("v2_entry_assignment")
	scopedFixtureEdit(t, f, `DELETE FROM v2_node_address_binding WHERE address_group_id=1`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("unbound group was processed", c)
	}
	if err := f.db.QueryRow(`SELECT from_at FROM v2_entry_auto_checkpoint WHERE group_id=405`).Scan(&from); err != nil || from != 0 {
		t.Fatal("unbound group retained stability credit", from, err)
	}
	scopedFixtureEdit(t, f, `INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
   VALUES(1,'vmess',7,$1,$1)`, at)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("rebind replayed earlier work", c)
	}
	f.exec(`UPDATE v2_entry_routing SET auto_enabled=false WHERE id=1; UPDATE v2_entry_routing SET auto_enabled=true WHERE id=1`)
	var present bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_auto_checkpoint WHERE group_id=405)`).Scan(&present); err != nil || present {
		t.Fatal("site pause retained earlier observations", err)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment")) {
		t.Fatal("pause, resume or rebind changed assignments")
	}
}
