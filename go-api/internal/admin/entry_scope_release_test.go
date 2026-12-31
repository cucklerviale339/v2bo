package admin

import (
	"context"
	"reflect"
	"strings"
	"testing"

	u "forest/go-api/internal/user"
)

func releaseEntryFixture(t *testing.T, ctx context.Context, f *investigationIntegration) {
	t.Helper()
	r, e := UpdateEntryMembers(ctx, f.db)
	if e != nil || !r.Committed || len(r.Changes) == 0 || r.Changes[0].Members != 8 {
		t.Fatalf("upgrade: %+v %v", r, e)
	}
}

func TestPostgresEntryScopeReleaseRoundTrip(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,enabled,created_at,updated_at) VALUES(1,'paused.example','["11"]',0,1,1)`)
	before, err := listAddressConfig(ctx, f.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	members := f.snapshot("v2_dispatch_investigation_member")
	groups := f.snapshot("v2_dispatch_investigation_group")
	review := func(opt EntryMemberOptions) EntryMemberReport {
		t.Helper()
		r, e := ReviewEntryMembers(ctx, f.db, opt)
		if e != nil || r.Digest == "" || r.Committed != (opt.Confirm != "") {
			t.Fatalf("review: %+v %v", r, e)
		}
		return r
	}
	plan := review(EntryMemberOptions{})
	if _, e := ReviewEntryMembers(ctx, f.db, EntryMemberOptions{Address: 1, Confirm: plan.Digest}); e == nil {
		t.Fatal("review incorrectly valid across scopes")
	}
	var n int
	if e := f.db.QueryRow("SELECT count(*) FROM v2_entry_scope").Scan(&n); e != nil || n != 0 {
		t.Fatal("preview wrote", n, e)
	}
	releaseEntryFixture(t, ctx, f)
	for i := 0; i < 2; i++ {
		if r, e := UpdateEntryMembers(ctx, f.db); e != nil || r.Committed {
			t.Fatal("duplicate", r, e)
		}
	}
	f.assertUserHosts(11, g.Host)
	restore := EntryMemberOptions{Address: 1, Rollback: true}
	restore.Confirm = review(restore).Digest
	review(restore)
	if r, e := UpdateEntryMembers(ctx, f.db); e != nil || r.Committed {
		t.Fatal("undo overwritten", r, e)
	}
	after, e := listAddressConfig(ctx, f.db, nil)
	if e != nil || !reflect.DeepEqual(before, after) || !reflect.DeepEqual(members, f.snapshot("v2_dispatch_investigation_member")) || !reflect.DeepEqual(groups, f.snapshot("v2_dispatch_investigation_group")) {
		t.Fatal("inexact restore", e)
	}
	manual := EntryMemberOptions{Address: 1}
	manual.Confirm = review(manual).Digest
	review(manual)
	f.exec("UPDATE v2_dispatch_investigation_group SET generation=generation+1 WHERE id=$1", g.ID)
	if _, e := ReviewEntryMembers(ctx, f.db, EntryMemberOptions{Address: 1, Rollback: true}); e == nil || !strings.Contains(e.Error(), "版本") {
		t.Fatal("restore overwrote moved member", e)
	}
}

func TestPostgresEntryScopeReleaseAtomicAndStale(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'second',1,1);
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','other node','base.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(2,'vmess',8,1,1);
 INSERT INTO v2_node_address_rule(group_id,host,match_user_id_ranges,created_at,updated_at) VALUES(2,'range.example','["10-100"]',1,1)`)
	preview, err := ReviewEntryMembers(ctx, f.db, EntryMemberOptions{})
	if err != nil || len(preview.Changes) != 2 || preview.Changes[1].Members != 8 {
		t.Fatal(preview, err)
	}
	f.exec("UPDATE v2_node_address_rule SET name='edited' WHERE group_id=2")
	if _, e := ReviewEntryMembers(ctx, f.db, EntryMemberOptions{Confirm: preview.Digest}); e == nil {
		t.Fatal("stale digest allowed")
	}
	before, err := listAddressConfig(ctx, f.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`CREATE FUNCTION deny_second() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.address_id=2 THEN RAISE EXCEPTION 'simulated write failure'; END IF;RETURN NEW;END $$;
 CREATE TRIGGER deny_second BEFORE INSERT ON v2_entry_scope_member FOR EACH ROW EXECUTE FUNCTION deny_second()`)
	if _, e := UpdateEntryMembers(ctx, f.db); e == nil || !strings.Contains(e.Error(), "simulated") {
		t.Fatal("missing error", e)
	}
	after, err := listAddressConfig(ctx, f.db, nil)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("partial write", err)
	}
	var n int
	if e := f.db.QueryRow("SELECT (SELECT count(*) FROM v2_entry_scope)+(SELECT count(*) FROM v2_entry_scope_member)+(SELECT count(*) FROM v2_address_audit)").Scan(&n); e != nil || n != 0 {
		t.Fatal("partial audit", n, e)
	}
	f.exec("DROP TRIGGER deny_second ON v2_entry_scope_member")
	releaseEntryFixture(t, ctx, f)
	if e := f.db.QueryRow("SELECT count(*) FROM v2_entry_scope_member").Scan(&n); e != nil || n != 16 {
		t.Fatal("wrong ownership count", n, e)
	}
}

func TestPostgresEntryScopeReleaseGates(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	expect := func(s string) {
		t.Helper()
		r, err := UpdateEntryMembers(ctx, f.db)
		if err != nil || r.Committed || !strings.Contains(entryJSON(r), s) {
			t.Fatal(r, err)
		}
	}
	f.exec("UPDATE v2_entry_routing SET enabled=true WHERE id=1")
	expect("独立路由")
	f.exec("UPDATE v2_entry_routing SET enabled=false WHERE id=1")
	f.exec("UPDATE v2_node_address_group SET fixed_host='fixed.example' WHERE id=1")
	expect("统一入口")
	f.exec("UPDATE v2_node_address_group SET fixed_host='',enabled=0 WHERE id=1")
	expect("停用")
	f.exec("UPDATE v2_node_address_group SET enabled=1 WHERE id=1")
	f.exec(`UPDATE v2_node_address_rule SET extra_nodes='["trojan://test@extra.example:443#one"]' WHERE group_id=1`)
	expect("额外节点")
	f.exec("UPDATE v2_node_address_rule SET extra_nodes='[]', archived_at=1 WHERE group_id=1")
	expect("归档规则仍启用")
	f.exec("UPDATE v2_node_address_rule SET archived_at=0 WHERE group_id=1")
	f.exec(`INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,source_event,note)
 VALUES($1,7,'range.example',$2,'{}',1,2,0,'test')`, g.ID, g.MonitorID)
	expect("维护")
	f.exec("DELETE FROM v2_entry_maintenance")
	f.exec("INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(10009,'range.example',11,$1)", g.ID)
	if _, e := UpdateEntryMembers(ctx, f.db); e == nil || !strings.Contains(e.Error(), "多个候选") {
		t.Fatal("ambiguous destination accepted", e)
	}
}

func TestPostgresEntryScopeReleaseSplitAndRecover(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	releasePathFixture(t, ctx, f)
	original := f.snapshot("v2_entry_scope_member")
	f.outage(g, []int64{11, 12, 13})
	f.execProcess(g.ID)
	var event int64
	if e := f.db.QueryRow("SELECT event_id FROM v2_entry_incident WHERE group_id=$1", g.ID).Scan(&event); e != nil {
		t.Fatal("not split", e, f.groupReason(g.ID))
	}
	bound, e := u.ScopeGroups(ctx, f.db, 1)
	if e != nil || bound[11] == bound[16] || len(bound) != 8 {
		t.Fatal("split lost links", bound, e)
	}
	f.entryApply(ctx, EntryCommand{Action: "mark", Event: event, Group: g.ID, Note: "test server incident"})
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 910, 1, 0)
	f.report(f.pid, task, 911, 1, 0)
	back := f.entryApply(ctx, EntryCommand{Action: "restore", Group: g.ID, Event: event})
	if back.Selected != 8 || back.Pending != 0 || !reflect.DeepEqual(original, f.snapshot("v2_entry_scope_member")) {
		t.Fatal("restore lost links", back)
	}
	f.assertUserHosts(11, g.Host)
	f.assertUserHosts(16, g.Host)
}

func TestPostgresEntryScopeReleaseTemporaryFailover(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec("UPDATE v2_dispatch_investigation_group SET policy='failover' WHERE id=$1", g.ID)
	releasePathFixture(t, ctx, f)
	original := f.snapshot("v2_entry_scope_member")
	f.outage(g, []int64{11, 12})
	f.execProcess(g.ID)
	b, e := f.s.EntryBoard(ctx, 1, 0, 0)
	if e != nil || len(b.Changes) != 1 || b.Changes[0].Action != "temporary" || b.Temporary != 8 {
		t.Fatal("no failover", e, f.groupReason(g.ID))
	}
	f.assertUserHosts(11, b.Changes[0].To)
	f.execProcess(g.ID)
	task := f.tasks(f.pid)[g.Host]
	f.report(f.pid, task, 901, 1, 0)
	f.report(f.pid, task, 902, 1, 0)
	f.entryApply(ctx, EntryCommand{Action: "return", Group: g.ID})
	f.assertUserHosts(11, g.Host)
	if !reflect.DeepEqual(original, f.snapshot("v2_entry_scope_member")) {
		t.Fatal("temporary host changed owner")
	}
}
