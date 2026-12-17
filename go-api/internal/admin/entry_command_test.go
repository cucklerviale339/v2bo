package admin

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	usersvc "forest/go-api/internal/user"
)

func entryFixture(t *testing.T) (*investigationIntegration, context.Context, InvestigationGroup, int64) {
	t.Helper()
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	f := newInvestigationIntegration(t)
	f.pool("192.0.2.231", "192.0.2.232", "192.0.2.233", "192.0.2.234")
	var pool int64
	if e := f.db.QueryRow(`SELECT id FROM v2_dispatch_check_target WHERE host='192.0.2.231' AND kind='pool'`).Scan(&pool); e != nil {
		t.Fatal(e)
	}
	return f, WithAddressActor(f.ctx, 7), f.group("range.example"), pool
}
func (f *investigationIntegration) entryPlan(ctx context.Context, c EntryCommand) EntryResult {
	f.t.Helper()
	c.Mode = "preview"
	p, e := f.s.ManageEntry(ctx, c)
	if e != nil {
		f.t.Fatal(e)
	}
	return p
}
func (f *investigationIntegration) entryApply(ctx context.Context, c EntryCommand) EntryResult {
	f.t.Helper()
	p := f.entryPlan(ctx, c)
	if p.Blocked != "" || p.Committed || p.Revision == "" {
		f.t.Fatal("preflight", p)
	}
	c.Mode = "apply"
	c.Request = fmt.Sprintf("entry-%d", time.Now().UnixNano())
	c.Revision = p.Revision
	v, e := f.s.ManageEntry(ctx, c)
	if e != nil || !v.Committed || v.ID == 0 {
		f.t.Fatal("commit", e, v)
	}
	again, e := f.s.ManageEntry(ctx, c)
	if e != nil || again.ID != v.ID {
		f.t.Fatal("duplicate", again, e)
	}
	c.Note += " changed"
	if _, e = f.s.ManageEntry(ctx, c); e == nil {
		f.t.Fatal("reused request key")
	}
	return v
}
func TestPostgresEntryBatchPreservesOtherOrigins(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec(`UPDATE v2_user SET banned=1 WHERE id=11`)
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES($1,'unrelated.example',12,$1)`, g.ID)
	c := EntryCommand{Action: "batch", Group: g.ID, Address: 1, Pool: pool}
	p := f.entryApply(ctx, c)
	if p.Selected != 7 || p.Nodes != 7 || p.Roster != 8 || p.Later != 1 || p.Destination == g.ID {
		t.Fatal(p)
	}
	var left, live int
	if err := f.db.QueryRow(`SELECT count(*) FILTER(WHERE group_id=$1),count(*) FILTER(WHERE group_id=$2) FROM v2_dispatch_investigation_member WHERE root_id=$1`, g.ID, p.Destination).Scan(&left, &live); err != nil || left != 2 || live != 7 {
		t.Fatal(left, live, err)
	}
	f.exec(`UPDATE v2_user SET banned=0 WHERE id=11`)
	f.assertUserHosts(11, g.Host)
	f.assertUserHosts(12, p.To)
	if p = f.entryPlan(ctx, c); p.Blocked == "" {
		t.Fatal("reuse of occupied resource")
	}
}
func TestPostgresEntryChecksVersionScopeAndRollback(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec(`UPDATE v2_user SET banned=1 WHERE id=11`)
	c := EntryCommand{Mode: "preview", Action: "whole", Group: g.ID, Pool: pool}
	p := f.entryPlan(ctx, c)
	if p.Selected != 7 || p.Roster != 8 || p.Later != 1 {
		t.Fatal(p)
	}
	c.Mode = "apply"
	c.Revision = p.Revision
	c.Request = "entry-test-same-size"
	f.exec(`UPDATE v2_user SET banned=CASE WHEN id=12 THEN 1 ELSE 0 END WHERE id IN(11,12)`)
	if _, e := f.s.ManageEntry(ctx, c); e == nil || !strings.Contains(e.Error(), "重新核对") {
		t.Fatal("same size roster accepted", e)
	}
	before := f.snapshot("v2_entry_change", "v2_dispatch_investigation_group", "v2_dispatch_monitor", "v2_dispatch_investigation_member")
	f.exec(`ALTER TABLE v2_entry_change ADD CONSTRAINT fail_entry CHECK (actor<>7)`)
	c.Revision = f.entryPlan(ctx, c).Revision
	if _, e := f.s.ManageEntry(ctx, c); e == nil {
		t.Fatal("expected injected failure")
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_change", "v2_dispatch_investigation_group", "v2_dispatch_monitor", "v2_dispatch_investigation_member")) {
		t.Fatal("partial transaction")
	}
	f.exec(`ALTER TABLE v2_entry_change DROP CONSTRAINT fail_entry`)
	p = f.entryApply(ctx, c)
	if p.Destination != g.ID || p.Selected != 7 {
		t.Fatal(p)
	}
	f.exec(`UPDATE v2_user SET banned=0 WHERE id=12`)
	f.assertUserHosts(12, p.To)
}
func TestPostgresEntryCrossNodeGuard(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at) VALUES(8,'[1]','second','range.example','443',443,'1','tcp',1,1,1)`)
	c := EntryCommand{Action: "batch", Group: g.ID, Address: 1, Pool: pool}
	if p := f.entryPlan(ctx, c); !strings.Contains(p.Blocked, "其他节点") {
		t.Fatal("cross-node move", p)
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "0")
	c.Mode = "preview"
	if _, e := f.s.ManageEntry(ctx, c); e == nil {
		t.Fatal("preview outside test mode")
	}
	if _, e := f.s.ManageEntry(f.ctx, c); e == nil {
		t.Fatal("no actor")
	}
}
func TestPostgresEntryMaintenanceReviewAndPoolRelease(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	p := f.entryApply(ctx, EntryCommand{Action: "maintain", Group: g.ID, Pool: pool, Note: "planned", Hours: 2})
	f.exec(`UPDATE v2_entry_maintenance SET review_at=1 WHERE group_id=$1`, g.ID)
	f.execProcess(g.ID)
	held := f.group(p.To)
	if e := f.s.EditInvestigation(ctx, InvestigationEdit{ID: g.ID, Revision: held.Revision, Name: "blocked", Host: p.To}); e == nil {
		t.Fatal("manual edit during maintenance")
	}
	if e := f.s.processInvestigationAction(ctx, g.ID, held.Revision, true); e == nil {
		t.Fatal("manual split during maintenance")
	}
	if e := f.s.DeleteDispatchMonitors(ctx, []string{g.Host}); e == nil {
		t.Fatal("removed retained monitor")
	}
	back := EntryCommand{Action: "return", Group: g.ID}
	if check := f.entryPlan(ctx, back); check.Blocked == "" {
		t.Fatal("reverted without evidence")
	}
	f.assertUserHosts(11, p.To)
	task, ok := f.tasks(f.pid)[g.Host]
	if !ok {
		t.Fatal("missing original probe task")
	}
	f.report(f.pid, task, 900, 1, 0)
	f.report(f.pid, task, 901, 1, 0)
	result := f.entryApply(ctx, back)
	if result.To != g.Host || result.Selected != 8 {
		t.Fatal(result)
	}
	f.assertUserHosts(11, g.Host)
	refs, e := dispatchPoolReferences(ctx, f.db)
	if e != nil || len(refs[p.To]) != 0 {
		t.Fatal("released standby is still reserved", refs[p.To], e)
	}
	var n int
	if e = f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_monitor WHERE host=$1`, p.To).Scan(&n); e != nil || n != 0 {
		t.Fatal("released standby retained its previous monitor", n, e)
	}
	if e = f.db.QueryRow(`SELECT count(*) FROM v2_entry_maintenance`).Scan(&n); e != nil || n != 0 {
		t.Fatal("hold leaked", n, e)
	}
}
func TestPostgresEntryIncidentRestore(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.outage(g, []int64{11, 12, 13})
	f.execProcess(g.ID)
	var event int64
	if e := f.db.QueryRow(`SELECT event_id FROM v2_entry_incident WHERE group_id=$1`, g.ID).Scan(&event); e != nil {
		t.Fatal("no snapshot", f.successfulEvents(), e)
	}
	mark := EntryCommand{Action: "mark", Event: event, Group: g.ID, Note: "server outage"}
	if n := f.entryApply(ctx, mark).Selected; n != 8 {
		t.Fatal(n)
	}
	back := EntryCommand{Action: "restore", Group: g.ID, Event: event}
	if v := f.entryPlan(ctx, back); v.Blocked == "" {
		t.Fatal("missing health proof")
	}
	task, ok := f.tasks(f.pid)[g.Host]
	if !ok {
		t.Fatal("no original task")
	}
	f.report(f.pid, task, 910, 1, 0)
	f.report(f.pid, task, 911, 1, 0)
	f.exec(`UPDATE v2_user SET banned=1 WHERE id=11`)
	if v := f.entryPlan(ctx, back); v.Blocked == "" || v.Pending != 1 {
		t.Fatal("conflict not detected", v)
	}
	back.Partial = true
	result := f.entryApply(ctx, back)
	if result.Selected != 7 || result.Pending != 1 {
		t.Fatal(result)
	}
	f.exec(`UPDATE v2_user SET banned=0 WHERE id=11`)
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES($1,'later.example',5,$1)`, result.Destination)
	if v := f.entryPlan(ctx, back); !strings.Contains(v.Blocked, "其他成员") {
		t.Fatal("unrelated member overwritten", v)
	}
	f.exec(`DELETE FROM v2_dispatch_investigation_member WHERE user_id=5 AND origin_host='later.example'`)
	round := f.group(g.Host).Generation
	result = f.entryApply(ctx, back)
	if f.group(g.Host).Generation != round {
		t.Fatal("partial restore invalidated previous receipts")
	}
	if result.Selected != 1 || result.Skipped != 7 || result.Pending != 0 {
		t.Fatal(result)
	}
	if v := f.entryPlan(ctx, back); v.Blocked == "" {
		t.Fatal("closed event accepted")
	}
	if g2 := f.group(g.Host); g2.ID != g.ID || len(g2.UserIDs) != 8 {
		t.Fatal("wrong original group")
	}
	var count int
	if e := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_investigation_event WHERE id=$1 OR kind='server_restored'`, event).Scan(&count); e != nil || count != 2 {
		t.Fatal("lost original event", count, e)
	}
	if e := usersvc.NewDBService(f.s.cfg, f.db).RecordInvestigationDelivery(ctx, 11, []usersvc.InvestigationDelivery{{GroupID: g.ID, Generation: g.Generation, Host: g.Host}}, time.Now().Unix()); e != nil {
		t.Fatal(e)
	}
}
func TestPostgresEntryIncidentMissing(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	if v := f.entryPlan(ctx, EntryCommand{Action: "restore", Group: g.ID, Event: 999999}); !strings.Contains(v.Blocked, "待核实") {
		t.Fatal(v)
	}
}
