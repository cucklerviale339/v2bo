package admin

import (
	"context"
	usersvc "forest/go-api/internal/user"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPostgresEntryTemporaryDoesNotRewritePermanentOrMembers(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	initial, err := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if err != nil || initial.Changes == nil || len(initial.Changes) != 0 {
		t.Fatal("empty change history must be a JSON list", err)
	}
	before := f.snapshot("v2_dispatch_investigation_member")
	result := f.entryApply(ctx, EntryCommand{Action: "maintain", Group: g.ID, Pool: pool, Note: "server", Hours: 2})
	var original, temp string
	var monitor, tmp int64
	if e := f.db.QueryRow("SELECT host,temporary_host,monitor_id,temporary_monitor_id FROM v2_dispatch_investigation_group WHERE id=$1", g.ID).Scan(&original, &temp, &monitor, &tmp); e != nil || original != g.Host || temp != result.To || monitor != g.MonitorID || tmp == monitor || tmp == 0 {
		t.Fatal("wrong normal/temporary destination", e)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_member")) {
		t.Fatal("membership changed")
	}
	b, e := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if e != nil || len(b.Groups) != 1 || b.Groups[0].Temporary != result.To || b.Groups[0].Usual != g.Host || b.Temporary != 8 || b.Groups[0].ReadyToReturn {
		t.Fatal("wrong temporary summary", e)
	}
	f.assertUserHosts(11, temp)
	if e = f.s.DeleteDispatchMonitors(ctx, []string{temp}); e == nil {
		t.Fatal("temporary monitor not protected")
	}
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 901, 1, 0)
	f.report(f.pid, task, 902, 1, 0)
	b, e = f.s.EntryBoard(ctx, 1, g.ID, 0)
	if e != nil || !b.Groups[0].ReadyToReturn {
		t.Fatal("return review not offered", e)
	}
	f.entryApply(ctx, EntryCommand{Action: "return", Group: g.ID})
	f.assertUserHosts(11, original)
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_member")) {
		t.Fatal("return modified membership")
	}
	var count int
	if e = f.db.QueryRow("SELECT count(*) FROM v2_entry_timeline WHERE user_id=11 AND kind IN('临时切换','恢复常用')").Scan(&count); e != nil || count != 2 {
		t.Fatal("timeline", count, e)
	}
	if _, e = f.s.addressPath(ctx, 11); e != nil {
		t.Fatal("path", e)
	}
}

func TestPostgresEntryRequiresAllNodeReceipts(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at) VALUES(8,'[1]','second','range.example','443',443,'1','tcp',1,1,1)`)
	f.exec(`INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(1,'vmess',8,1,1)`)
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES($1,'other.example',11,$1)`, g.ID)
	result := f.entryApply(ctx, EntryCommand{Action: "whole", Group: g.ID, Pool: pool})
	next := f.group(result.To)
	var v int64
	if err := f.db.QueryRow("SELECT entry_version FROM v2_dispatch_investigation_member WHERE user_id=11 AND origin_host=$1", g.Host).Scan(&v); err != nil {
		t.Fatal(err)
	}
	d := usersvc.InvestigationDelivery{GroupID: g.ID, Generation: next.Generation, Host: result.To}
	send := func(d usersvc.InvestigationDelivery) {
		t.Helper()
		if e := usersvc.NewDBService(f.s.cfg, f.db).RecordInvestigationDelivery(ctx, 11, []usersvc.InvestigationDelivery{d}, time.Now().Unix()); e != nil {
			t.Fatal(e)
		}
	}
	check := func(done, partial int) {
		t.Helper()
		b, e := f.s.EntryBoard(ctx, 1, 0, 0)
		if e != nil || len(b.Changes) != 1 {
			t.Fatal(e)
		}
		x := b.Changes[0]
		if x.Responded != done || x.Partial != partial || x.Waiting != 8-done-partial {
			t.Fatal("bad receipt counts", x.Responded, x.Partial, x.Waiting)
		}
	}
	send(d)
	check(0, 0)
	d.AddressID, d.OriginHost, d.RootID, d.Node, d.RelationVersion = 1, g.Host, g.RootID, "vmess-7", v+1
	send(d)
	check(0, 0)
	d.RelationVersion = v
	send(d)
	check(0, 1)
	d.Node = "vmess-8"
	send(d)
	check(1, 0)
	var n int
	if e := f.db.QueryRow("SELECT count(*) FROM v2_dispatch_stability_receipt WHERE origin_host='other.example' AND user_id=11").Scan(&n); e != nil || n != 0 {
		t.Fatal("unrelated origin received a stability stamp", e, n)
	}
}

func TestPostgresEntryOldIssueCannotDisappear(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	p := f.entryApply(ctx, EntryCommand{Action: "whole", Group: g.ID, Pool: pool})
	f.exec(`INSERT INTO v2_entry_change(actor,request_id,request_hash,command,group_id,created_at,summary,detail)
 SELECT 7,'unrelated-'||i,'x','mark',123,1,'{}','{}' FROM generate_series(1,16) i`)
	f.exec("UPDATE v2_user SET banned=1 WHERE id=11")
	b, e := f.s.EntryBoard(ctx, 1, 0, 0)
	if e != nil {
		t.Fatal(e)
	}
	found, issue := false, false
	for _, c := range b.Changes {
		if c.ID == p.ID && c.Drift == 1 {
			found = true
		}
	}
	for _, v := range b.Issues {
		if strings.Contains(v.Reason, "偏差") && v.Count == 1 {
			issue = true
		}
	}
	if !found || !issue {
		t.Fatal("old discrepancy hidden by newer changes")
	}
	f.exec("UPDATE v2_user SET banned=0 WHERE id=11")
	b, e = f.s.EntryBoard(ctx, 1, 0, 0)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range b.Issues {
		if strings.Contains(v.Reason, "偏差") {
			t.Fatal("resolved issue retained")
		}
	}
}

func TestPostgresEntryReviewScopeAndSearch(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	c := EntryCommand{Action: "whole", Group: g.ID, Pool: pool}
	p := f.entryPlan(ctx, c)
	f.exec("UPDATE v2_user SET banned=1 WHERE id=5")
	if f.entryPlan(ctx, c).Revision != p.Revision {
		t.Fatal("unrelated expiration invalidated review")
	}
	f.exec(`INSERT INTO v2_dispatch_investigation_event(group_id,root_id,kind,created_at,payload)
 SELECT 11000+i,501,'filtered',1797165715+i,'{"before":{"host":"history.example"}}' FROM generate_series(1,44) i`)
	for _, q := range []string{"#11001", "2026-12-13", "history.example", "#501"} {
		b, e := f.s.EntryBoard(WithEntrySearch(ctx, q), 1, 0, 0)
		if e != nil || len(b.Events) == 0 {
			t.Fatal(q, e)
		}
		fast, err := f.s.EntryBoard(WithEventsOnly(WithEntrySearch(ctx, q)), 1, 0, 0)
		if err != nil || !reflect.DeepEqual(fast.Events, b.Events) || len(fast.Groups) != 0 {
			t.Fatal("event-only page mismatch", err)
		}
		if q == "#11001" && (len(b.Events) != 1 || b.Events[0].Group != 11001) {
			t.Fatal("search scoped to current page")
		}
		if q == "#501" {
			if len(b.Events) != 30 || !b.More {
				t.Fatal("first page")
			}
			b, e = f.s.EntryBoard(WithEntrySearch(ctx, q), 1, 0, b.Events[29].ID)
			if e != nil || len(b.Events) != 14 || b.More {
				t.Fatal("pagination", e)
			}
		}
	}
	if _, e := f.s.EntryBoard(WithEntrySearch(ctx, "#x"), 1, 0, 0); e == nil {
		t.Fatal("invalid query accepted")
	}
}

func TestEntryCoverageAndFlags(t *testing.T) {
	routes := map[int64][]usersvc.EntryRoute{1: {{Group: 3, Host: "test.example", Origin: "*"}, {Group: 3, Host: "test.example", Origin: "*"}}, 2: {{Reason: "统一入口", Host: "fixed.example"}}}
	rows := coverageRows(map[int64]bool{1: true, 2: true, 3: true, 4: false, 5: true}, map[int64]bool{5: true}, routes, nil)
	n := 0
	for _, r := range rows {
		n += r.Count
	}
	if len(rows) != 3 || n != 3 {
		t.Fatal(rows)
	}
	if _, _, _, e := entrySearch(WithEntrySearch(context.Background(), "#1")); e != nil {
		t.Fatal(e)
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "0")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	t.Setenv("FOREST_ENTRY_OPERATIONS", "")
	if entryOperationsAllowed() {
		t.Fatal("implicit enablement")
	}
	t.Setenv("FOREST_ENTRY_OPERATIONS", "1")
	if !entryOperationsAllowed() || addressPreviewAllowed() {
		t.Fatal("production flag enabled preview")
	}
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "1000")
	if entryOperationsAllowed() {
		t.Fatal("snapshot mixed into normal operations")
	}
}

func TestPostgresEntryAutomaticFailoverStaysTemporary(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec("UPDATE v2_dispatch_investigation_group SET policy='failover' WHERE id=$1", g.ID)
	f.outage(g, []int64{11, 12})
	original := f.snapshot("v2_dispatch_investigation_member")
	f.execProcess(g.ID)
	b, e := f.s.EntryBoard(ctx, 1, 0, 0)
	if e != nil || len(b.Changes) != 1 || b.Changes[0].Action != "temporary" || b.Temporary != 8 || len(b.Events) == 0 || !b.Events[0].Temporary {
		t.Fatal("automatic hold", len(b.Changes), b.Temporary, e, f.groupReason(g.ID))
	}
	if !reflect.DeepEqual(original, f.snapshot("v2_dispatch_investigation_member")) {
		t.Fatal("members moved")
	}
	f.assertUserHosts(11, b.Changes[0].To)
	f.execProcess(g.ID)
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 901, 1, 0)
	f.report(f.pid, task, 902, 1, 0)
	f.entryApply(ctx, EntryCommand{Action: "return", Group: g.ID})
	f.assertUserHosts(11, g.Host)
	b, e = f.s.EntryBoard(ctx, 1, 0, 0)
	if e != nil || b.Temporary != 0 || len(b.Events) == 0 || b.Events[0].Closed == 0 || b.Changes[1].Superseded != 8 {
		t.Fatal("unclosed automatic hold", e)
	}
}
func (f *investigationIntegration) groupReason(id int64) string {
	var s string
	_ = f.db.QueryRow("SELECT reason FROM v2_dispatch_investigation_group WHERE id=$1", id).Scan(&s)
	return s
}
func TestPostgresEntrySharedNetworkOnlyHoldsFreshReports(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.outage(g, []int64{11, 12})
	f.exec("UPDATE v2_dispatch_monitor_state SET resolved_ip='192.0.2.210' WHERE monitor_id=$1", g.MonitorID)
	for _, pair := range [][2]string{{"shared1.example", "192.0.2.211"}, {"shared2.example", "192.0.2.212"}} {
		f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms)
   SELECT $2,check_port,true,check_interval_sec,tcp_timeout_ms FROM v2_dispatch_monitor WHERE id=$1`, g.MonitorID, pair[0])
		f.exec("INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) SELECT id,$1 FROM v2_dispatch_monitor WHERE host=$2", f.pid, pair[0])
		f.exec("INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,epoch_at,created_at) SELECT 992,'common','candidate',host,id,1,1 FROM v2_dispatch_monitor WHERE host=$1", pair[0])
		f.exec(`INSERT INTO v2_dispatch_monitor_state(monitor_id,probe_id,version,sequence,success,resolved_ip,reported_at)
   SELECT m.id,s.probe_id,m.version,s.sequence,false,$3,s.reported_at FROM v2_dispatch_monitor_state s JOIN v2_dispatch_monitor m ON m.host=$2 WHERE s.monitor_id=$1`, g.MonitorID, pair[0], pair[1])
	}
	f.execProcess(g.ID)
	if !strings.Contains(f.groupReason(g.ID), "共同故障") || f.successfulEvents() != 0 {
		t.Fatal("network-wide failure classified as a member failure", f.groupReason(g.ID))
	}
	f.exec("UPDATE v2_dispatch_monitor_state SET reported_at=1 WHERE monitor_id IN(SELECT id FROM v2_dispatch_monitor WHERE host LIKE 'shared%')")
	tx, e := f.db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	_, p, fresh, e := investigationProbeConfig(ctx, tx, g.MonitorID)
	if e != nil || !fresh {
		t.Fatal(e)
	}
	shared, e := f.s.relatedEntryFailure(ctx, tx, g.MonitorID, p)
	if e != nil || shared {
		t.Fatal("stale peer evidence", e)
	}
}

func TestPostgresEntryChainRestoreDisjointAndContinuous(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.pool("192.0.2.245", "192.0.2.246")
	f.outage(g, []int64{11, 12, 13, 14})
	f.execProcess(g.ID)
	var branch InvestigationGroup
	for _, v := range f.groups() {
		if v.ParentID == g.ID && v.Kind == "recent" {
			branch = v
		}
	}
	if len(branch.UserIDs) != 4 {
		t.Fatal("no first partition", f.groupReason(g.ID))
	}
	var first, second int64
	if e := f.db.QueryRow("SELECT event_id FROM v2_entry_incident WHERE group_id=$1", g.ID).Scan(&first); e != nil {
		t.Fatal(e)
	}
	f.exec("UPDATE v2_dispatch_investigation_event SET created_at=created_at-1500 WHERE id=$1", first)
	f.outage(branch, []int64{11, 12})
	f.execProcess(branch.ID)
	if e := f.db.QueryRow("SELECT event_id FROM v2_entry_incident WHERE group_id=$1", branch.ID).Scan(&second); e != nil {
		t.Fatal("no second partition", e, f.groupReason(branch.ID))
	}
	c := EntryCommand{Action: "mark", Group: g.ID, Event: first, Note: "confirmed service outage", Chain: true}
	// No automation may cross an unsourced change, even if the account is back.
	f.exec(`UPDATE v2_entry_incident SET snapshot=jsonb_set(snapshot,'{Relations,0,ver}','9999999') WHERE event_id=$1`, second)
	if _, e := f.s.ManageEntry(ctx, EntryCommand{Mode: "preview", Action: c.Action, Event: first, Group: g.ID, Note: c.Note, Chain: true}); e == nil {
		t.Fatal("broken chain accepted")
	}
	f.exec(`UPDATE v2_entry_incident i SET snapshot=jsonb_set(i.snapshot,'{Relations,0,ver}',(
 SELECT x->'ver' FROM v2_entry_incident p CROSS JOIN LATERAL jsonb_array_elements(p.snapshot->'After') x WHERE p.event_id=$2
 AND x->'usr'=i.snapshot#>'{Relations,0,usr}' AND x->'origin'=i.snapshot#>'{Relations,0,origin}')) WHERE i.event_id=$1`, second, first)
	p := f.entryApply(ctx, c)
	if len(p.Linked) != 1 || p.Linked[0] != second || p.Selected != 8 {
		t.Fatal("invalid linked set", p.Linked, p.Selected)
	}
	if p = f.entryPlan(ctx, EntryCommand{Group: branch.ID, Action: "dismiss", Event: second, Note: "not allowed"}); p.Blocked == "" {
		t.Fatal("child processed independently")
	}
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 1010, 1, 0)
	f.report(f.pid, task, 1011, 1, 0)
	f.exec("UPDATE v2_user SET banned=1 WHERE id=11")
	restore := EntryCommand{Action: "restore", Group: g.ID, Event: first, Partial: true}
	p = f.entryApply(ctx, restore)
	if p.Pending != 1 || p.Selected != 7 {
		t.Fatal("unexpected partial restore", p)
	}
	f.exec("UPDATE v2_user SET banned=0 WHERE id=11")
	p = f.entryApply(ctx, restore)
	if p.Selected != 1 || p.Skipped != 7 || p.Pending != 0 {
		t.Fatal("unexpected remainder", p)
	}
	var closed, audits int
	if e := f.db.QueryRow("SELECT count(*),(SELECT count(*) FROM v2_dispatch_investigation_event WHERE kind='server_restored') FROM v2_entry_incident WHERE closed_at>0").Scan(&closed, &audits); e != nil || closed != 2 || audits != 2 {
		t.Fatal(e, closed, audits)
	}
	for _, id := range investigationGroupIDs(g) {
		f.assertUserHosts(id, g.Host)
	}
	f.assertUserHosts(5, "base.example")
}

func TestPostgresEntryRebindDoesNotBypassHealth(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.entryApply(ctx, EntryCommand{Action: "maintain", Group: g.ID, Pool: pool, Note: "service", Hours: 2})
	f.exec("UPDATE v2_dispatch_monitor SET enabled=false,version=version+1 WHERE id=$1", g.MonitorID)
	list, e := f.s.ListDispatchMonitorsIncludingDeleted(ctx)
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, m := range list {
		if m.Host == g.Host {
			found = true
		}
	}
	if !found {
		t.Fatal("missing retained host")
	}
	c := EntryCommand{Action: "return", Group: g.ID, Rebind: true, Note: "replacement probes verified"}
	if p := f.entryPlan(ctx, c); p.Blocked == "" {
		t.Fatal("disabled monitor accepted")
	}
	if e = f.s.SaveDispatchMonitor(ctx, DispatchMonitorSaveRequest{Host: g.Host, Enabled: true, CheckPort: 18443, CheckIntervalSec: 30, TCPTimeoutMS: 3000, ProbeIDs: []int64{f.pid}}); e != nil {
		t.Fatal(e)
	}
	if p := f.entryPlan(ctx, c); p.Blocked == "" {
		t.Fatal("stale measurements accepted")
	}
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 981, 1, 0)
	f.report(f.pid, task, 982, 1, 0)
	if p := f.entryPlan(ctx, EntryCommand{Action: "return", Group: g.ID}); p.Blocked == "" {
		t.Fatal("silent rebind")
	}
	v := f.entryApply(ctx, c)
	if v.MonitorBefore >= v.MonitorAfter {
		t.Fatal("missing monitor evidence")
	}
	f.assertUserHosts(11, g.Host)
}

func TestPostgresEntryScopedProjectionMatchesFull(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	compare := func() {
		t.Helper()
		_, all, e := usersvc.DispatchEntriesWithInvestigationMembersFrom(ctx, f.db)
		if e != nil {
			t.Fatal(e)
		}
		for _, x := range f.groups() {
			one, e := usersvc.InvestigationMembersForGroup(ctx, f.db, x.ID)
			if e != nil || len(one) > 1 || !reflect.DeepEqual(one[x.ID], all[x.ID]) {
				t.Fatal("scoped projection differs", x.ID, e)
			}
		}
	}
	compare()
	f.exec("INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,route_scope,epoch_at,created_at) VALUES(777,'global','candidate','global.example',$1,'global',1,1)", g.MonitorID)
	f.exec("INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) SELECT 12,id,1 FROM v2_dispatch_investigation_group WHERE route_scope='global'")
	compare()
	f.exec("UPDATE v2_node_address_rule SET enabled=0")
	compare()
}

func TestEntryRecoverySamplesRespectProbeContinuity(t *testing.T) {
	c, pair := timestampEvidence(true)
	newer, older := pair[0], pair[1]
	if !consecutiveEntrySamples(newer, older, c) {
		t.Fatal("regular timestamp results not recognized")
	}
	for _, change := range []func(*DispatchHistorySample){
		func(v *DispatchHistorySample) { v.RecordedRestartBefore = true },
		func(v *DispatchHistorySample) { v.UnverifiedRestartBefore = true },
		func(v *DispatchHistorySample) { v.RunID++ },
		func(v *DispatchHistorySample) { v.Version++ },
		func(v *DispatchHistorySample) { v.Sequence += int64(time.Minute) },
		func(v *DispatchHistorySample) { v.ReportedAt += 60 },
		func(v *DispatchHistorySample) { v.Sequence = older.Sequence },
	} {
		n := newer
		change(&n)
		if consecutiveEntrySamples(n, older, c) {
			t.Fatal("discontinuous reports accepted")
		}
	}
	newer.Sequence, older.Sequence = 101, 100
	if !consecutiveEntrySamples(newer, older, c) {
		t.Fatal("legacy counters rejected")
	}
	newer.Sequence++
	if consecutiveEntrySamples(newer, older, c) {
		t.Fatal("counter gap accepted")
	}
}

func TestPostgresEntryRecoveryWithTimestampProbe(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	temp := f.entryApply(ctx, EntryCommand{Action: "maintain", Group: g.ID, Pool: pool, Note: "test outage", Hours: 2})
	f.exec("UPDATE v2_entry_maintenance SET started_at=started_at-210 WHERE group_id=$1", g.ID)
	task := f.tasks(f.pid)[g.Host]
	back := EntryCommand{Action: "return", Group: g.ID}
	now := time.Now().UnixNano()
	f.report(f.pid, task, now-int64(145*time.Second), 1, 0)
	f.report(f.pid, task, now-int64(30*time.Second), 1, 0)
	if p := f.entryPlan(ctx, back); p.Blocked == "" {
		t.Fatal("incomplete evidence allowed a return")
	}
	f.assertUserHosts(11, temp.To)
	f.report(f.pid, task, now, 1, 0)
	if r := f.entryApply(ctx, back); r.Selected != 8 || r.To != g.Host {
		t.Fatal("invalid return scope")
	}
	f.assertUserHosts(11, g.Host)
}

func TestPostgresEntryOwnershipRoundTripInvalidatesReview(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	c := EntryCommand{Action: "whole", Group: g.ID, Pool: pool}
	before := f.entryPlan(ctx, c)
	f.exec("UPDATE v2_dispatch_investigation_member SET origin_host=origin_host WHERE user_id=11 AND group_id=$1", g.ID)
	if f.entryPlan(ctx, c).Revision != before.Revision {
		t.Fatal("no-op invalidated review")
	}
	f.exec("UPDATE v2_dispatch_investigation_member SET origin_host='detour.example' WHERE user_id=11 AND group_id=$1", g.ID)
	f.exec("UPDATE v2_dispatch_investigation_member SET origin_host=$2 WHERE user_id=11 AND group_id=$1", g.ID, g.Host)
	if f.entryPlan(ctx, c).Revision == before.Revision {
		t.Fatal("source left and returned without a new version")
	}
	f.exec("INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(11,$1,1)", g.ID)
	var v, w int64
	if err := f.db.QueryRow("SELECT entry_version FROM v2_dispatch_global_member WHERE user_id=11").Scan(&v); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE v2_dispatch_global_member SET joined_at=joined_at+1 WHERE user_id=11")
	if err := f.db.QueryRow("SELECT entry_version FROM v2_dispatch_global_member WHERE user_id=11").Scan(&w); err != nil || w <= v {
		t.Fatal("global rejoin reused an old version", err)
	}
}
