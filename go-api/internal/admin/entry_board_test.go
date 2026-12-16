package admin

import (
	usersvc "forest/go-api/internal/user"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEntryOriginCountKeepsAssignmentAndMemberRootsSeparate(t *testing.T) {
	st := entryState{
		Groups: map[int64]entryGroup{11: {Root: 311}, 12: {Root: 311}, 13: {Root: 401}},
		Routes: []usersvc.EntryRoute{
			{Group: 11, Root: 401, User: 1, Address: 1}, {Group: 12, Root: 401, User: 1, Address: 1},
			{Group: 13, Root: 311, User: 2, Address: 1}, {Group: 13, Root: 311, User: 2, Address: 1},
			{Group: 12, Root: 311, User: 3, Address: 2}, {Group: 12, Root: 311, User: 4, Address: 1, Origin: "*"},
		}}
	tally := entryOriginCounts(st, 1)
	if tally[311] != (EntryOriginCount{Members: 1, Groups: 2}) || tally[401] != (EntryOriginCount{Members: 1, Groups: 1}) {
		t.Fatal(tally)
	}
}
func TestPostgresEntryBoardProofAndDrift(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	b, err := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if err != nil || len(b.Groups) != 1 || b.Groups[0].Current != 8 || b.Groups[0].Roster != 8 || len(b.Pool) != 4 {
		t.Fatal("initial board", err, len(b.Groups), len(b.Pool))
	}
	result := f.entryApply(ctx, EntryCommand{Action: "whole", Group: g.ID, Pool: pool})
	next := f.group(result.To)
	var bVersion int64
	if e := f.db.QueryRow("SELECT entry_version FROM v2_dispatch_investigation_member WHERE user_id=11 AND group_id=$1 AND origin_host=$2", g.ID, g.Host).Scan(&bVersion); e != nil {
		t.Fatal(e)
	}
	record := func(round int64) {
		t.Helper()
		if e := usersvc.NewDBService(f.s.cfg, f.db).RecordInvestigationDelivery(ctx, 11, []usersvc.InvestigationDelivery{{GroupID: g.ID, Generation: round, Host: next.Host, RootID: g.RootID, OriginHost: g.Host, AddressID: 1, Node: "vmess-7", RelationVersion: bVersion}}, time.Now().Unix()); e != nil {
			t.Fatal(e)
		}
	}
	check := func(responded, drift int) {
		t.Helper()
		b, e := f.s.EntryBoard(ctx, 1, 0, 0)
		if e != nil || len(b.Changes) != 1 {
			t.Fatal("missing board", e)
		}
		v := b.Changes[0]
		if v.ID != result.ID || v.Expected != 8 || v.Responded != responded || v.Drift != drift || v.Waiting != 8-responded-drift || v.Match+v.Drift != 8 {
			t.Fatal("check", v)
		}
	}
	record(g.Generation)
	check(0, 0)
	record(next.Generation)
	check(1, 0)
	f.exec(`UPDATE v2_user SET banned=1 WHERE id=12`)
	check(1, 1)
}
func TestPostgresEntryProtectionAndExplicitExit(t *testing.T) {
	f, _, g, _ := entryFixture(t)
	f.enableLifecycle()
	g = f.readyToPromote(g, []int64{11, 12, 13})
	f.execProcess(g.ID)
	stable := f.stageGroup("stable")
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,group_id,origin_host,user_id) VALUES($1,$2,'dormant.example',11),($1,$2,'dormant.example',14)`, g.ID, stable.ID)
	fresh := f.group(stable.Host)
	request := lifecycleEditRequest(fresh, "11", "12")
	request.StopAdmission = true
	old := []string{"11", "12", "14"}
	request.VisibleBefore = &old
	if e := f.s.EditInvestigation(f.ctx, request); e == nil || !strings.Contains(e.Error(), "可编辑名单") {
		t.Fatal("stale projection accepted", e)
	}
	old = []string{"11", "12", "13"}
	if e := f.s.EditInvestigation(f.ctx, request); e != nil {
		t.Fatal("explicit exit", e)
	}
	if e := f.s.bootstrapInvestigation(f.ctx); e != nil {
		t.Fatal(e)
	}
	var hidden, back, excluded int
	if e := f.db.QueryRow(`SELECT count(*) FILTER(WHERE origin_host='dormant.example'),count(*) FILTER(WHERE user_id=13 AND origin_host='range.example'),(SELECT count(*) FROM v2_entry_exit WHERE user_id=13 AND origin_host='range.example') FROM v2_dispatch_investigation_member`).Scan(&hidden, &back, &excluded); e != nil || hidden != 2 || back != 0 || excluded != 1 {
		t.Fatal("wrong relation count", hidden, back, excluded, e)
	}
	f.assertUserHosts(13, "range.example")
}
func TestPostgresEntryMaintenanceRetainsAddressAndRejectsStaleProof(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	before := f.snapshot("v2_dispatch_investigation_member", "v2_dispatch_monitor")
	f.entryApply(ctx, EntryCommand{Group: g.ID, Action: "maintain", Hours: 1, Note: "hardware"})
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_member", "v2_dispatch_monitor")) {
		t.Fatal("maintenance modified the assignment")
	}
	f.exec(`UPDATE v2_entry_maintenance SET review_at=1`)
	b, e := f.s.EntryBoard(ctx, 1, 0, 0)
	if e != nil || len(b.Issues) != 1 || !b.Groups[0].Due {
		t.Fatal("due", e, len(b.Issues))
	}
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 840, 1, 0)
	f.report(f.pid, task, 841, 1, 0)
	f.exec(`UPDATE v2_dispatch_history SET payload=jsonb_set(payload,'{port}','443') WHERE target_id=$1 AND source='entry'`, g.MonitorID)
	if v := f.entryPlan(ctx, EntryCommand{Group: g.ID, Action: "return"}); v.Blocked == "" {
		t.Fatal("unrelated port accepted")
	}
}
