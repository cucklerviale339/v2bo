package admin

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	u "forest/go-api/internal/user"
)

func feedbackFixture(t *testing.T, ids ...string) (*investigationIntegration, context.Context, InvestigationGroup) {
	t.Helper()
	f, ctx, _, _ := entryFixture(t)
	f.enableLifecycle()
	releasePathFixture(t, ctx, f)
	g := makeManualRoster(t, f)
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(g, ids...)); err != nil {
		t.Fatal(err)
	}
	f.exec("INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) VALUES($1,$2)", g.MonitorID, f.pid)
	f.exec("UPDATE v2_dispatch_global_member SET joined_at=1 WHERE group_id=$1", g.ID)
	f.exec("UPDATE v2_dispatch_check_target SET global_compatible=true WHERE kind='pool'")
	return f, ctx, f.group(g.Host)
}

func feedbackGroupByID(t *testing.T, f *investigationIntegration, id int64) InvestigationGroup {
	t.Helper()
	for _, g := range f.groups() {
		if g.ID == id {
			return g
		}
	}
	t.Fatalf("missing active group #%d", id)
	return InvestigationGroup{}
}

func feedbackBranch(t *testing.T, f *investigationIntegration, uid int64) InvestigationGroup {
	t.Helper()
	var id int64
	if err := f.db.QueryRow("SELECT group_id FROM v2_dispatch_global_member WHERE user_id=$1", uid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	g := feedbackGroupByID(t, f, id)
	if !editableFeedbackRoster(g) || g.Kind == "confirmed" {
		t.Fatalf("branch no longer manual: %+v", g)
	}
	return g
}

func feedbackEvent(t *testing.T, f *investigationIntegration, g InvestigationGroup) int64 {
	t.Helper()
	var id int64
	if err := f.db.QueryRow("SELECT event_id FROM v2_entry_incident WHERE group_id=$1 ORDER BY event_id DESC LIMIT 1", g.ID).Scan(&id); err != nil {
		t.Fatalf("missing incident: %s (%v)", feedbackGroupByID(t, f, g.ID).Reason, err)
	}
	return id
}

func feedbackRequest(t *testing.T, ctx context.Context, f *investigationIntegration, id int64) InvestigationAction {
	t.Helper()
	v, err := f.s.GetInvestigationAllocation(ctx, id)
	if err != nil || len(v.Groups) != 1 || v.Groups[0].FeedbackSplit == nil || !v.Groups[0].FeedbackSplit.CanTrigger || v.Groups[0].FeedbackSplit.Preview == "" {
		t.Fatal("preview not available", err, v.Groups)
	}
	a := v.Groups[0]
	return InvestigationAction{ID: a.ID, Revision: a.Revision, FeedbackPreview: a.FeedbackSplit.Preview}
}

func TestFeedbackSplitBranchSummary(t *testing.T) {
	g := InvestigationGroup{Kind: "candidate"}
	ids := []int64{1, 2, 3, 4, 5}
	yes := map[int64]bool{1: true, 2: true, 3: true}
	recent := map[int64]bool{1: true, 3: true}
	check := func(n int, pulls, latest map[int64]bool, broken bool, want ...FeedbackSplitBranch) {
		t.Helper()
		got := feedbackBranches(g, ids[:n], pulls, latest, broken)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("branch summary: got %+v want %+v", got, want)
		}
	}
	check(0, nil, nil, false)
	check(5, yes, recent, false, FeedbackSplitBranch{"recent", 2, false}, FeedbackSplitBranch{"candidate", 1, false}, FeedbackSplitBranch{"observation", 2, true})
	check(3, yes, recent, false, FeedbackSplitBranch{"recent", 2, false}, FeedbackSplitBranch{"candidate", 1, true})
	check(3, yes, yes, false, FeedbackSplitBranch{"bisected", 2, true}, FeedbackSplitBranch{"bisected", 1, false})
	check(3, yes, nil, false, FeedbackSplitBranch{"bisected", 2, true}, FeedbackSplitBranch{"bisected", 1, false})
	check(5, nil, nil, false, FeedbackSplitBranch{"no_pulls", 5, true})
	check(1, yes, recent, false, FeedbackSplitBranch{"single", 1, true})
	check(5, yes, recent, true, FeedbackSplitBranch{"incomplete", 5, true})
}

func TestPostgresFeedbackSplitAutomaticAndRestore(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13", "14", "16", "17")
	f.exec("UPDATE v2_user SET expired_at=1 WHERE id=16")
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('restricted.example','["17"]',1,1)`)
	f.outage(g, []int64{11, 12, 16, 17})
	f.exec("UPDATE v2_dispatch_investigation_group SET epoch_at=epoch_at-9000 WHERE id=$1", g.ID)
	for _, table := range []string{"v2_dispatch_investigation_delivery", "v2_dispatch_investigation_delivery_recent"} {
		f.exec("UPDATE "+table+" SET delivered_at=delivered_at-8000 WHERE group_id=$1 AND user_id=12", g.ID)
	}
	v, err := f.s.GetInvestigationAllocation(ctx, g.ID)
	want := []FeedbackSplitBranch{{"recent", 1, false}, {"candidate", 1, false}, {"observation", 2, true}}
	if err != nil || len(v.Groups) != 1 || v.Groups[0].FeedbackSplit == nil || v.Groups[0].FeedbackSplit.CutoffAt <= 0 || !reflect.DeepEqual(v.Groups[0].FeedbackSplit.Branches, want) {
		t.Fatal("incorrect cutoff or hidden accounts in preview", err, v.Groups)
	}
	if err := f.s.runInvestigationCycle(ctx); err != nil {
		t.Fatal(err)
	}
	event := feedbackEvent(t, f, g)
	primary, older, recent := feedbackBranch(t, f, 13), feedbackBranch(t, f, 12), feedbackBranch(t, f, 11)
	if primary.ID != g.ID || primary.Kind != "observation" || primary.Host == g.Host || primary.Name != g.Name || primary.Generation <= g.Generation || older.Kind != "candidate" || recent.Kind != "recent" || older.RootID != g.RootID || recent.ParentID != g.ID || older.Host == recent.Host || older.Host == primary.Host || recent.Host == primary.Host {
		t.Fatal(primary, older, recent)
	}
	for _, id := range []int64{14, 16, 17} {
		if feedbackBranch(t, f, id).ID != g.ID {
			t.Fatalf("moved inactive, protected, or unpulled user %d", id)
		}
	}
	f.assertUserHosts(11, recent.Host)
	f.assertUserHosts(12, older.Host)
	f.assertUserHosts(13, primary.Host)
	f.assertUserHosts(17, "restricted.example")
	assertFeedbackLinks(t, f, []int64{11, 12, 13, 14, 16, 17}, 0)
	var visible, pulled, n int
	if err := f.db.QueryRow(`SELECT jsonb_array_length(payload->'before'->'user_ids'),jsonb_array_length(payload->'pulled_ids'),jsonb_array_length(payload->'partitions') FROM v2_dispatch_investigation_event WHERE id=$1`, event).Scan(&visible, &pulled, &n); err != nil || visible != 4 || pulled != 2 || n != 3 {
		t.Fatal(visible, pulled, n, err)
	}
	if n := f.entryApply(ctx, EntryCommand{Action: "mark", Event: event, Group: g.ID, Note: "server outage"}).Selected; n != 4 {
		t.Fatal(n)
	}
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 910, 1, 0)
	f.report(f.pid, task, 911, 1, 0)
	back := f.entryApply(ctx, EntryCommand{Action: "restore", Group: g.ID, Event: event})
	if back.Selected != 4 || back.Destination != g.ID {
		t.Fatal(back)
	}
	for _, id := range []int64{11, 12, 13, 14, 16, 17} {
		b := feedbackBranch(t, f, id)
		if b.ID != g.ID || b.Host != g.Host {
			t.Fatal(b)
		}
	}
	f.assertUserHosts(17, "restricted.example")
}

func TestPostgresFeedbackSplitManualDescendant(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13", "14")
	f.outage(g, []int64{11, 12, 13, 14})
	g = f.group(g.Host)
	request := feedbackRequest(t, ctx, f, g.ID)
	if err := f.s.TriggerInvestigation(ctx, request); err != nil {
		t.Fatal(err)
	}
	if err := f.s.TriggerInvestigation(ctx, request); err == nil {
		t.Fatal("accepted stale trigger")
	}
	a, b := feedbackBranch(t, f, 11), feedbackBranch(t, f, 14)
	if a.ID != g.ID || b.ID == g.ID || len(a.UserIDs) != 2 || len(b.UserIDs) != 2 {
		t.Fatal(a, b)
	}
	f.exec("UPDATE v2_dispatch_global_member SET joined_at=1 WHERE group_id=$1", b.ID)
	f.outage(b, []int64{13})
	b = f.group(b.Host)
	if err := f.s.TriggerInvestigation(ctx, feedbackRequest(t, ctx, f, b.ID)); err != nil {
		t.Fatal(err)
	}
	child := feedbackBranch(t, f, 13)
	if child.ID == b.ID || child.ParentID != b.ID || child.RootID != g.RootID || feedbackBranch(t, f, 14).ID != b.ID || child.Kind != "recent" {
		t.Fatal(child)
	}
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(child)); err != nil {
		t.Fatal(err)
	}
	f.assertUserHosts(13, "base.example")
	assertFeedbackLinks(t, f, []int64{11, 12, 13, 14}, 0)
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(f.group(child.Host), "13")); err != nil {
		t.Fatal(err)
	}
	f.assertUserHosts(13, child.Host)
}

func TestPostgresFeedbackSplitInsufficientPool(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12")
	f.outage(g, []int64{11})
	f.exec(`UPDATE v2_dispatch_check_target SET global_compatible=(host='192.0.2.231') WHERE kind='pool'`)
	f.poolAtPort(18444, "192.0.2.251")
	f.exec(`UPDATE v2_dispatch_check_target SET global_compatible=true WHERE host='192.0.2.251'`)
	v, err := f.s.GetInvestigationAllocation(ctx, g.ID)
	if err != nil || len(v.Groups) != 1 || v.Groups[0].FeedbackSplit == nil || v.Groups[0].FeedbackSplit.Available != 1 || v.Groups[0].FeedbackSplit.Required != 2 || v.Groups[0].FeedbackSplit.CanTrigger {
		t.Fatal(err, v.Groups)
	}
	g = f.group(g.Host)
	before := f.snapshot("v2_dispatch_global_member", "v2_dispatch_monitor", "v2_entry_incident")
	if err = f.s.TriggerInvestigation(ctx, InvestigationAction{ID: g.ID, Revision: g.Revision}); err == nil || !strings.Contains(err.Error(), "需要 2") {
		t.Fatal(err)
	}
	f.execProcess(g.ID)
	f.execProcess(g.ID)
	var alerts int
	if err = f.db.QueryRow("SELECT count(*) FROM v2_dispatch_investigation_event WHERE group_id=$1 AND kind='branch_fault'", g.ID).Scan(&alerts); err != nil || alerts != 1 || f.successfulEvents() != 0 {
		t.Fatal("incorrect fault audit", alerts, err)
	}
	if !strings.Contains(f.group(g.Host).Reason, "当前可用 1") || !reflect.DeepEqual(before, f.snapshot("v2_dispatch_global_member", "v2_dispatch_monitor", "v2_entry_incident")) {
		t.Fatal(f.group(g.Host).Reason)
	}
}

func TestPostgresFeedbackSplitNoPullAndSingle(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11")
	f.outage(g, nil)
	f.execProcess(g.ID)
	feedbackEvent(t, f, g)
	a := feedbackBranch(t, f, 11)
	if a.ID != g.ID || a.Host == g.Host || a.NoPullCount != g.NoPullCount+1 {
		t.Fatal(a)
	}
	f.outage(a, []int64{11})
	f.execProcess(a.ID)
	if !strings.Contains(f.group(a.Host).Reason, "频率限制") {
		t.Fatal(f.group(a.Host).Reason)
	}
	f.exec("UPDATE v2_dispatch_investigation_event SET created_at=1 WHERE group_id=$1", g.ID)
	f.execProcess(a.ID)
	b := feedbackBranch(t, f, 11)
	if b.ID != a.ID || b.Host == a.Host || b.Kind != "recent" {
		t.Fatal(b)
	}
	f.assertUserHosts(11, b.Host)
	if err := f.s.admitInvestigationMembers(ctx); err != nil {
		t.Fatal(err)
	}
	assertFeedbackLinks(t, f, []int64{11}, 0)
}

func TestPostgresFeedbackSplitReentryEvidence(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12")
	now := time.Now().Unix()
	f.exec("UPDATE v2_dispatch_investigation_settings SET armed_at=1")
	svc := u.NewDBService(f.s.cfg, f.db)
	record := func(at int64, version int64) {
		t.Helper()
		if err := svc.RecordInvestigationDelivery(ctx, 11, []u.InvestigationDelivery{{RootID: g.RootID, GroupID: g.ID, Generation: g.Generation, Host: g.Host, OriginHost: "*", Node: "vmess:7", RelationVersion: version}}, at); err != nil {
			t.Fatal(err)
		}
	}
	version := func() int64 {
		var v int64
		if err := f.db.QueryRow("SELECT entry_version FROM v2_dispatch_global_member WHERE user_id=11").Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	old := version()
	record(now-30, old)
	if f.group(g.Host).PulledCount != 1 {
		t.Fatal("original receipt missing")
	}
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(f.group(g.Host), "12")); err != nil {
		t.Fatal(err)
	}
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(f.group(g.Host), "11", "12")); err != nil {
		t.Fatal(err)
	}
	record(now+1, old)
	if f.group(g.Host).PulledCount != 0 {
		t.Fatal("old receipt crossed roster edit")
	}
	record(now+2, version())
	if f.group(g.Host).PulledCount != 1 {
		t.Fatal("new receipt lost on re-entry")
	}
}

func TestPostgresFeedbackSplitConfirmationAndGuards(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12")
	status := func() *FeedbackSplitStatus {
		t.Helper()
		v, err := f.s.GetInvestigationAllocation(ctx, g.ID)
		if err != nil || len(v.Groups) != 1 || v.Groups[0].FeedbackSplit == nil {
			t.Fatal(err, v.Groups)
		}
		return v.Groups[0].FeedbackSplit
	}
	checkBlocked := func(reason string) {
		t.Helper()
		current := feedbackGroupByID(t, f, g.ID)
		req := InvestigationAction{ID: g.ID, Revision: current.Revision}
		if st := status(); st.CanTrigger || st.CanConfirm || !strings.Contains(st.Reason, reason) {
			t.Fatal(reason, st)
		}
		if err := f.s.TriggerInvestigation(ctx, req); err == nil {
			t.Fatal("trigger accepted", reason)
		}
		if err := f.s.ConfirmInvestigation(ctx, req); err == nil {
			t.Fatal("confirmation accepted", reason)
		}
		f.execProcess(g.ID)
		if f.successfulEvents() != 0 {
			t.Fatal("unexpected automatic action", reason)
		}
	}
	f.exec("UPDATE v2_dispatch_investigation_settings SET enabled=false")
	checkBlocked("总开关")
	f.exec("UPDATE v2_dispatch_investigation_settings SET enabled=true")
	f.exec("UPDATE v2_user SET expired_at=1 WHERE id IN(11,12)")
	checkBlocked("有效下发")
	f.exec("UPDATE v2_user SET expired_at=NULL WHERE id IN(11,12)")
	f.exec("UPDATE v2_dispatch_monitor SET enabled=false WHERE id=$1", g.MonitorID)
	checkBlocked("入口监控")
	f.exec("UPDATE v2_dispatch_monitor SET enabled=true WHERE id=$1", g.MonitorID)
	f.exec("DELETE FROM v2_dispatch_monitor_probe WHERE monitor_id=$1", g.MonitorID)
	checkBlocked("绑定")
	f.exec("INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) VALUES($1,$2)", g.MonitorID, f.pid)
	f.report(f.pid, f.tasks(f.pid)[g.Host], 121, 1, 0)
	if st := status(); !st.CanConfirm || !st.CanTrigger || st.Required != 1 || st.Available != 4 {
		t.Fatal(st)
	}
	g = f.group(g.Host)
	if err := f.s.ConfirmInvestigation(ctx, InvestigationAction{ID: g.ID, Revision: g.Revision}); err != nil {
		t.Fatal(err)
	}
	confirmed := f.group(g.Host)
	if confirmed.Generation != g.Generation+1 || confirmed.ReadyAt == 0 || !editableFeedbackRoster(confirmed) {
		t.Fatal(confirmed)
	}
	ready := f.readyToPromote(confirmed, []int64{11, 12})
	f.execProcess(g.ID)
	after := f.group(g.Host)
	if after.ID != g.ID || after.Kind == "confirmed" || after.LifecycleRole != "ordinary" || !editableFeedbackRoster(after) || ready.NormalSince != after.NormalSince || after.Generation != ready.Generation {
		t.Fatal("feedback promoted or clock advanced", after)
	}
}

func TestPostgresFeedbackSplitCorrelatedOutage(t *testing.T) {
	f, _, g := feedbackFixture(t, "11", "12")
	f.outage(g, []int64{11})
	f.exec("UPDATE v2_dispatch_monitor_state SET resolved_ip='192.0.2.210',success=false WHERE monitor_id=$1 OR monitor_id IN(SELECT id FROM v2_dispatch_monitor WHERE host='base.example')", g.MonitorID)
	f.execProcess(g.ID)
	if !strings.Contains(f.groupReason(g.ID), "共同故障") || f.successfulEvents() != 0 {
		t.Fatal(f.groupReason(g.ID))
	}
}

func TestPostgresFeedbackSplitIncompleteAndReturn(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13")
	f.exec("UPDATE v2_user SET expired_at=1 WHERE id=13")
	f.outage(g, []int64{11})
	f.exec("UPDATE v2_dispatch_investigation_health SET delivery_failure_at=$1", time.Now().Unix()-100)
	v, err := f.s.GetInvestigationAllocation(ctx, g.ID)
	if err != nil || len(v.Groups) != 1 || v.Groups[0].FeedbackSplit == nil || !v.Groups[0].FeedbackSplit.Whole || v.Groups[0].FeedbackSplit.Required != 1 {
		t.Fatal("missing whole-only guard", err)
	}
	original := f.snapshot("v2_dispatch_global_member")
	f.execProcess(g.ID)
	event := feedbackEvent(t, f, g)
	var hold bool
	if err = f.db.QueryRow("SELECT automatic_hold FROM v2_entry_incident WHERE event_id=$1", event).Scan(&hold); err != nil || !hold {
		t.Fatal(err, hold)
	}
	next := feedbackBranch(t, f, 11)
	if next.Host == g.Host || next.ID != g.ID || !reflect.DeepEqual(original, f.snapshot("v2_dispatch_global_member")) {
		t.Fatal("temporary split changed membership")
	}
	if err = f.s.TriggerInvestigation(ctx, InvestigationAction{ID: g.ID, Revision: next.Revision}); err == nil {
		t.Fatal("trigger during maintenance")
	}
	if err = f.s.EditInvestigation(ctx, lifecycleEditRequest(next, "11")); err == nil {
		t.Fatal("editor bypassed hold")
	}
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 901, 1, 0)
	f.report(f.pid, task, 902, 1, 0)
	f.entryApply(ctx, EntryCommand{Action: "return", Group: g.ID})
	if feedbackBranch(t, f, 11).Host != g.Host || !reflect.DeepEqual(original, f.snapshot("v2_dispatch_global_member")) {
		t.Fatal("hold lost accounts")
	}
}

func TestPostgresFeedbackSplitContinuousChain(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13", "14")
	f.outage(g, []int64{11, 12})
	f.execProcess(g.ID)
	first := feedbackEvent(t, f, g)
	current := feedbackBranch(t, f, 13)
	f.exec("UPDATE v2_dispatch_investigation_event SET created_at=created_at-1500 WHERE id=$1", first)
	f.outage(current, []int64{13})
	f.execProcess(g.ID)
	second := feedbackEvent(t, f, g)
	if second == first {
		t.Fatal("missing second incident", f.groupReason(g.ID))
	}
	mark := f.entryApply(ctx, EntryCommand{Action: "mark", Event: first, Group: g.ID, Note: "server incident", Chain: true})
	if len(mark.Linked) != 1 || mark.Linked[0] != second || mark.Selected != 4 {
		t.Fatal(mark)
	}
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 910, 1, 0)
	f.report(f.pid, task, 911, 1, 0)
	back := f.entryApply(ctx, EntryCommand{Action: "restore", Group: g.ID, Event: first})
	if back.Destination != g.ID || back.Selected != 4 || back.Pending != 0 {
		t.Fatal(back)
	}
	for _, uid := range []int64{11, 12, 13, 14} {
		if feedbackBranch(t, f, uid).Host != g.Host {
			t.Fatal("lost continuity")
		}
	}
}

func TestPostgresFeedbackSplitNoOverwriteAndRollback(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13")
	f.outage(g, []int64{11})
	g = f.group(g.Host)
	before := f.snapshot("v2_dispatch_global_member", "v2_dispatch_monitor", "v2_entry_incident", "v2_dispatch_investigation_group", "v2_dispatch_investigation_event")
	f.exec("ALTER TABLE v2_entry_incident ADD CONSTRAINT simulate_rollback CHECK(group_id<0)")
	if err := f.s.TriggerInvestigation(ctx, feedbackRequest(t, ctx, f, g.ID)); err == nil || !strings.Contains(err.Error(), "simulate_rollback") {
		t.Fatal("expected injected failure", err)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_global_member", "v2_dispatch_monitor", "v2_entry_incident", "v2_dispatch_investigation_group", "v2_dispatch_investigation_event")) {
		t.Fatal("partially applied split")
	}
	f.exec("ALTER TABLE v2_entry_incident DROP CONSTRAINT simulate_rollback")
	f.execProcess(g.ID)
	event := feedbackEvent(t, f, g)
	base := feedbackBranch(t, f, 13)
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(base, "12", "13", "14")); err != nil {
		t.Fatal(err)
	}
	f.entryApply(ctx, EntryCommand{Action: "mark", Event: event, Group: g.ID, Note: "server outage"})
	if v := f.entryPlan(ctx, EntryCommand{Action: "restore", Group: g.ID, Event: event, Partial: true}); !strings.Contains(v.Blocked, "名单变化") {
		t.Fatal("overwrote manual change", v)
	}
	if feedbackBranch(t, f, 14).ID != g.ID {
		t.Fatal("new member lost")
	}
}

func TestFeedbackSplitPolicyIsolation(t *testing.T) {
	g := InvestigationGroup{ID: 1, UserIDs: []string{"1"}, Kind: "observation", RouteScope: "global", LifecycleRole: "ordinary", Policy: "fixed", ManualOnly: true, RosterFrozen: true}
	if !investigationCanProcess(g) {
		t.Fatal("valid feedback group blocked")
	}
	for _, mutate := range []func(*InvestigationGroup){
		func(v *InvestigationGroup) { v.ManualOnly = false }, func(v *InvestigationGroup) { v.Kind = "confirmed" },
		func(v *InvestigationGroup) { v.Policy = "smart" }, func(v *InvestigationGroup) { v.RouteScope = "business" },
		func(v *InvestigationGroup) { v.LifecycleRole = "stable" }, func(v *InvestigationGroup) { v.RosterFrozen = false },
		func(v *InvestigationGroup) { v.UserIDs = nil }, func(v *InvestigationGroup) { v.OrdinaryEntry = &InvestigationOrdinaryEntry{} },
	} {
		v := g
		mutate(&v)
		if investigationCanProcess(v) {
			t.Fatal("expanded eligibility", v)
		}
	}
}

func TestPostgresFeedbackSplitRejectsStalePreview(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13")
	f.outage(g, []int64{11})
	original := f.snapshot("v2_dispatch_global_member", "v2_dispatch_monitor", "v2_dispatch_investigation_incident", "v2_entry_incident")
	old := feedbackRequest(t, ctx, f, g.ID)
	empty := old
	empty.FeedbackPreview = ""
	if err := f.s.TriggerInvestigation(ctx, empty); err == nil || !strings.Contains(err.Error(), "预览") {
		t.Fatal("manual split accepted without preview", err)
	}
	// Same group revision and same number of addresses but another recipient now has a valid receipt.
	f.exec("INSERT INTO v2_dispatch_investigation_delivery SELECT group_id,generation,12,delivered_at FROM v2_dispatch_investigation_delivery WHERE group_id=$1 AND user_id=11", g.ID)
	if err := f.s.TriggerInvestigation(ctx, old); err == nil || !strings.Contains(err.Error(), "重新核对") {
		t.Fatal("stale preview accepted", err)
	}
	if !reflect.DeepEqual(original, f.snapshot("v2_dispatch_global_member", "v2_dispatch_monitor", "v2_dispatch_investigation_incident", "v2_entry_incident")) {
		t.Fatal("cancelled preview wrote state")
	}
	latest := feedbackRequest(t, ctx, f, g.ID)
	if latest.Revision != old.Revision || latest.FeedbackPreview == old.FeedbackPreview {
		t.Fatal("preview did not reflect new receipt")
	}
	if err := f.s.TriggerInvestigation(ctx, latest); err != nil {
		t.Fatal(err)
	}
	if feedbackBranch(t, f, 11).ID != feedbackBranch(t, f, 12).ID || feedbackBranch(t, f, 13).ID != g.ID {
		t.Fatal("wrong feedback assignment")
	}
}

func TestPostgresFeedbackSplitManualWithoutFailure(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12")
	f.exec("UPDATE v2_dispatch_investigation_settings SET armed_at=1")
	if err := u.NewDBService(f.s.cfg, f.db).RecordInvestigationDelivery(ctx, 11, []u.InvestigationDelivery{{GroupID: g.ID, Generation: g.Generation, Host: g.Host}}, time.Now().Unix()-60); err != nil {
		t.Fatal(err)
	}
	v, err := f.s.GetInvestigationAllocation(ctx, g.ID)
	if err != nil || len(v.Groups) != 1 || v.Groups[0].FeedbackSplit == nil || v.Groups[0].FeedbackSplit.CutoffAt != 0 || v.Groups[0].FeedbackSplit.Required != 2 || !v.Groups[0].FeedbackSplit.CanTrigger || v.Groups[0].FeedbackSplit.CanConfirm {
		t.Fatal("manual preview without fresh probe", err)
	}
	if err = f.s.TriggerInvestigation(ctx, InvestigationAction{ID: g.ID, Revision: g.Revision, FeedbackPreview: v.Groups[0].FeedbackSplit.Preview}); err != nil {
		t.Fatal(err)
	}
	if feedbackBranch(t, f, 11).ID == g.ID || feedbackBranch(t, f, 12).ID != g.ID {
		t.Fatal("manual cutoff not applied")
	}
}

func TestPostgresFeedbackSplitExactReceiptBoundary(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13", "14", "16", "17")
	first := time.Now().Unix() - 20
	f.exec("UPDATE v2_dispatch_investigation_settings SET armed_at=1")
	svc := u.NewDBService(f.s.cfg, f.db)
	for _, sample := range [][2]int64{{11, -7200}, {12, -7201}, {13, 0}, {14, -8000}, {14, -1}, {16, 1}, {17, -700}} {
		if err := svc.RecordInvestigationDelivery(ctx, sample[0], []u.InvestigationDelivery{{GroupID: g.ID, Generation: g.Generation, Host: g.Host}}, first+sample[1]); err != nil {
			t.Fatal(err)
		}
	}
	f.exec("UPDATE v2_dispatch_global_member SET joined_at=$1 WHERE group_id=$2 AND user_id=17", first-500, g.ID)
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	pulled, recent, err := investigationPullsBefore(ctx, tx, g, investigationGroupIDs(g), first)
	if err != nil || len(pulled) != 3 || !recent[11] || recent[12] || !recent[14] || !pulled[12] {
		t.Fatal(pulled, recent, err)
	}
}

func TestPostgresFeedbackSplitConcurrency(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12", "13", "14")
	f.outage(g, []int64{11, 12})
	g = f.group(g.Host)
	req := feedbackRequest(t, ctx, f, g.ID)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- f.s.TriggerInvestigation(ctx, req) }()
	}
	first, second := <-results, <-results
	if (first == nil) == (second == nil) || f.successfulEvents() != 1 {
		t.Fatal(first, second, f.successfulEvents())
	}
	var n, total int
	if err := f.db.QueryRow("SELECT count(distinct group_id),count(*) FROM v2_dispatch_global_member").Scan(&n, &total); err != nil || n != 2 || total != 4 {
		t.Fatal(n, total, err)
	}
}

func TestPostgresFeedbackSplitWithoutPromotionService(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12")
	f.exec("UPDATE v2_dispatch_investigation_settings SET lifecycle_enabled=false,scope='multi_range'")
	f.outage(g, []int64{11})
	if err := f.s.runInvestigationCycle(ctx); err != nil {
		t.Fatal(err)
	}
	feedbackEvent(t, f, g)
	if feedbackBranch(t, f, 11).ID == g.ID || feedbackBranch(t, f, 12).ID != g.ID {
		t.Fatal("promotion setting disabled feedback screening")
	}
	assertFeedbackLinks(t, f, []int64{11, 12}, 0)
}

func TestPostgresFeedbackSplitStandbyRequirements(t *testing.T) {
	f, ctx, g := feedbackFixture(t, "11", "12")
	f.exec("DELETE FROM v2_dispatch_monitor_probe WHERE monitor_id=$1", g.MonitorID)
	f.exec("UPDATE v2_dispatch_check_target SET global_compatible=false")
	v, err := f.s.GetInvestigationAllocation(ctx, g.ID)
	if err != nil || len(v.Groups) != 1 || v.Groups[0].FeedbackSplit == nil {
		t.Fatal("no standby status", err)
	}
	st := v.Groups[0].FeedbackSplit
	if st.CanTrigger || st.CanConfirm || st.Available != 0 || !strings.Contains(st.Reason, "探针") || !strings.Contains(st.Reason, "18443") {
		t.Fatal(st)
	}
	f.exec("INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) VALUES($1,$2)", g.MonitorID, f.pid)
	f.exec("UPDATE v2_dispatch_check_target SET global_compatible=true")
	f.exec("UPDATE v2_dispatch_check_binding SET success=false,streak=0")
	f.outage(g, []int64{11})
	f.execProcess(g.ID)
	if !strings.Contains(f.groupReason(g.ID), "当前可用 0") || f.successfulEvents() != 0 {
		t.Fatal(f.groupReason(g.ID))
	}
}
