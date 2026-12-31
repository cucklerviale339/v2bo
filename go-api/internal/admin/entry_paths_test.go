package admin

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	u "forest/go-api/internal/user"
)

func releasePathFixture(t *testing.T, ctx context.Context, f *investigationIntegration) {
	t.Helper()
	r, err := UpgradeEntryRouting(ctx, f.db)
	if err != nil || !r.Committed || r.Paths == nil || r.Paths.Nodes == 0 {
		t.Fatalf("publish paths: %+v %v", r, err)
	}
	again, err := UpgradeEntryRouting(ctx, f.db)
	if err != nil || again.Committed || again.Digest != "" || again.Paths == nil {
		t.Fatal("repeat update changed routing", again, err)
	}
}

func TestPostgresEntryPathConditionalTransitionAndOverlap(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	other := f.group("base.example")
	const now = int64(1800000000)
	f.exec("UPDATE v2_user SET created_at=$1 WHERE id=5", now-30*86400)
	f.exec("UPDATE v2_server_vmess SET host='base.example(D30),range.example' WHERE id=7")
	f.exec("UPDATE v2_dispatch_investigation_group SET host='junior.example' WHERE id=$1", other.ID)
	f.exec("UPDATE v2_dispatch_investigation_group SET host='senior.example' WHERE id=$1", g.ID)
	f.exec("INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES($1,'range.example',5,$2)", g.RootID, g.ID)
	want := func(at int64, host string, group int64) {
		t.Helper()
		routes, e := u.EntryRoutesForUsers(ctx, f.db, at, nil, []int64{5})
		if e != nil || len(routes) != 1 || routes[0].Host != host || routes[0].Group != group {
			t.Fatalf("%d %v %v", at, routes, e)
		}
	}
	want(now, "junior.example", other.ID)
	want(now+86400, "senior.example", g.ID)
	releasePathFixture(t, ctx, f)
	want(now, "junior.example", other.ID)
	want(now+86400, "senior.example", g.ID)
	r, e := u.AddressGroupReport(ctx, f.db, 1, -1, now, true, false)
	if e != nil || !r.PathMode || r.Conditional != 1 || r.Unmatched != 1 {
		t.Fatalf("conditional count %v %v", r, e)
	}
	for _, m := range r.All {
		if m.ID == 5 && (!matchMember(m, AddressQuery{Filter: "按条件下发", Host: "junior.example"}, nil) || matchesView(m, "未命中", nil)) {
			t.Fatal("branch drilldown")
		}
	}
	f.exec("UPDATE v2_dispatch_investigation_group SET host='moved.example' WHERE id=$1", g.ID)
	want(now+86400, "moved.example", g.ID)
	f.exec("DELETE FROM v2_dispatch_investigation_member WHERE group_id=$1 AND user_id=5", g.ID)
	want(now+86400, "range.example", 0)
	want(now, "junior.example", other.ID)
}

func TestPostgresEntryPathSameHostNodeAndScopedRollback(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	other := f.group("base.example")
	f.exec("UPDATE v2_dispatch_investigation_group SET host='changed.example' WHERE id=$1", other.ID)
	releasePathFixture(t, ctx, f)
	f.assertUserHosts(5, "changed.example")
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','unrelated','base.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(1,'vmess',8,1,1)`)
	f.assertUserHosts(5, "changed.example", "base.example")
	f.assertUserHosts(11, g.Host)
	routes, err := u.EntryRoutesForUsers(ctx, f.db, time.Now().Unix(), nil, []int64{5})
	if err != nil || len(routes) != 2 || routes[0].Group != other.ID || routes[1].Group != 0 {
		t.Fatal("new node inherited unrelated membership", routes, err)
	}
	monitor, err := u.MonitorDispatchEntriesFrom(ctx, f.db)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range monitor {
		if u.DispatchEntryContains(entry, 5) {
			seen[entry.Host] = true
		}
	}
	if !seen["base.example"] || !seen["changed.example"] {
		t.Fatal("new node missing from inventory", seen)
	}
	if r, err := UpgradeEntryRouting(ctx, f.db); err != nil || r.Committed {
		t.Fatalf("second upgrade reattached a node %+v %v", r, err)
	}
	f.assertUserHosts(5, "changed.example", "base.example")
	if _, err = ReviewEntryMembers(ctx, f.db, EntryMemberOptions{Paths: true, Rollback: true}); err == nil || !strings.Contains(err.Error(), "禁止回退") {
		t.Fatal("non-equivalent rollback", err)
	}
	f.exec("DELETE FROM v2_node_address_binding WHERE server_id=8;DELETE FROM v2_server_vmess WHERE id=8")
	opt := EntryMemberOptions{Paths: true, Rollback: true}
	plan, err := ReviewEntryMembers(ctx, f.db, opt)
	if err != nil || plan.Digest == "" {
		t.Fatal(plan, err)
	}
	opt.Confirm = plan.Digest
	if r, err := ReviewEntryMembers(ctx, f.db, opt); err != nil || !r.Committed {
		t.Fatal("rollback", r, err)
	}
	if r, err := UpgradeEntryRouting(ctx, f.db); err != nil || r.Committed || !strings.Contains(r.Paths.Status, "手动") {
		t.Fatal("automatic reactivation", r, err)
	}
	f.assertUserHosts(5, "changed.example")
	f.assertUserHosts(11, g.Host)
	plan, err = ReviewEntryMembers(ctx, f.db, EntryMemberOptions{Paths: true})
	if err != nil || plan.Digest == "" {
		t.Fatal("manual republish", plan, err)
	}
	if r, e := ReviewEntryMembers(ctx, f.db, EntryMemberOptions{Paths: true, Confirm: plan.Digest}); e != nil || !r.Committed {
		t.Fatal("manual republish", r, e)
	}
}

func removePathFixture(f *investigationIntegration) {
	f.t.Helper()
	f.exec(`DROP TRIGGER entry_source_batch ON v2_dispatch_investigation_member; DROP TRIGGER entry_source_identity ON v2_dispatch_investigation_member;
 ALTER TABLE v2_dispatch_investigation_member DROP COLUMN source_id;
 DROP FUNCTION maintain_entry_branches() CASCADE;DROP TABLE v2_entry_branch;DROP TABLE v2_entry_source;`)
}

func TestPostgresEntryPathAtomicityAndPreColumnReview(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	removePathFixture(f)
	const pristine = `SELECT to_regclass('v2_entry_source') IS NULL
 AND NOT EXISTS(SELECT FROM pg_attribute WHERE attrelid='v2_dispatch_investigation_member'::regclass
 AND attname='source_id' AND NOT attisdropped)`
	f.exec("UPDATE v2_entry_routing SET enabled=true WHERE id=1")
	if r, e := UpgradeEntryRouting(ctx, f.db); e != nil || r.Committed || !strings.Contains(r.Status, "独立路由") {
		t.Fatal("other mode", r, e)
	}
	f.exec("UPDATE v2_entry_routing SET enabled=false WHERE id=1")
	opt := EntryMemberOptions{Paths: true}
	prior, e := ReviewEntryMembers(ctx, f.db, opt)
	if e != nil || prior.Digest == "" || prior.Committed {
		t.Fatal("old schema preflight", prior, e)
	}
	var unchanged bool
	if e = f.db.QueryRow(pristine).Scan(&unchanged); e != nil || !unchanged {
		t.Fatal("schema mutation on read or independent mode", e)
	}
	f.exec("UPDATE v2_server_vmess SET host='different.example' WHERE id=7")
	opt.Confirm = prior.Digest
	if _, e = ReviewEntryMembers(ctx, f.db, opt); e == nil || !strings.Contains(e.Error(), "变化") {
		t.Fatal("stale preview", e)
	}
	if e = f.db.QueryRow(pristine).Scan(&unchanged); e != nil || !unchanged {
		t.Fatal("schema mutation on stale confirmation", e)
	}
	f.exec("UPDATE v2_server_vmess SET host='base.example' WHERE id=7")
	f.exec(`CREATE OR REPLACE FUNCTION reject_path_publish() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.name='member_paths_v1' THEN RAISE EXCEPTION 'abort path publication'; END IF;
 RETURN NEW;END $$;CREATE TRIGGER reject_publish BEFORE INSERT ON v2_entry_migrations FOR EACH ROW EXECUTE FUNCTION reject_path_publish()`)
	if _, e = UpgradeEntryRouting(ctx, f.db); e == nil || !strings.Contains(e.Error(), "abort path publication") {
		t.Fatal("failed to inject abort", e)
	}
	// Only the compatible empty schema may survive a rejected publication.
	if e = f.db.QueryRow(`SELECT NOT EXISTS (SELECT FROM v2_entry_scope) AND NOT EXISTS(SELECT FROM v2_entry_source)
 AND NOT EXISTS(SELECT FROM v2_entry_branch) AND (SELECT count(*) FROM v2_node_address_rule)=1
 AND NOT EXISTS(SELECT FROM v2_entry_scope_member) AND NOT EXISTS(SELECT FROM v2_address_audit)
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_member WHERE source_id IS NOT NULL)
 AND NOT EXISTS(SELECT FROM v2_entry_migrations WHERE name='member_paths_v1')`).Scan(&unchanged); e != nil || !unchanged {
		t.Fatal("partial change despite abort", e)
	}
	f.exec("DROP TRIGGER reject_publish ON v2_entry_migrations")
	releasePathFixture(t, ctx, f)
}

func TestPostgresEntryPathReadersDuringFirstUpgrade(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	removePathFixture(f)
	// Hold the writer just before publication. A separate reader must see
	// the complete old state while the filled rows remain uncommitted.
	f.exec(`CREATE FUNCTION pause_entry_publish() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  IF NEW.name='member_paths_v1' THEN
   PERFORM pg_advisory_xact_lock(11921,current_schema::regnamespace::oid::int);
  END IF;
  RETURN NEW;
 END $$;
 CREATE TRIGGER pause_entry_publish BEFORE INSERT ON v2_entry_migrations
 FOR EACH ROW EXECUTE FUNCTION pause_entry_publish()`)
	gate, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	if _, err = gate.ExecContext(ctx, "SELECT pg_advisory_xact_lock(11921,current_schema::regnamespace::oid::int)"); err != nil {
		t.Fatal(err)
	}
	var result EntryMemberReport
	var upgradeErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		result, upgradeErr = UpgradeEntryRouting(ctx, f.db)
	}()
	defer func() { gate.Rollback(); <-done }()
	for {
		var waiting bool
		if err = gate.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks
 WHERE locktype='advisory' AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-done:
			t.Fatal("publication gate was bypassed", result, upgradeErr)
		case <-time.After(10 * time.Millisecond):
		}
	}
	read, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var old bool
	if err = f.db.QueryRowContext(read, `SELECT count(*)>0 AND count(source_id)=0
 AND NOT EXISTS(SELECT FROM v2_entry_migrations WHERE name='member_paths_v1')
 AND NOT EXISTS(SELECT FROM v2_entry_scope) FROM v2_dispatch_investigation_member`).Scan(&old); err != nil || !old {
		t.Fatal("reader blocked or saw a partial conversion", old, err)
	}
	at := time.Now().Unix()
	before, err := u.LegacyRouteDecisions(read, f.db, at, []int64{11}, nil)
	if err != nil || len(before) != 1 {
		t.Fatal("subscription read during upgrade", before, err)
	}
	if err = gate.Rollback(); err != nil {
		t.Fatal(err)
	}
	<-done
	if upgradeErr != nil || !result.Committed {
		t.Fatal("publication failed", result, upgradeErr)
	}
	after, err := u.LegacyRouteDecisions(ctx, f.db, at, []int64{11}, nil)
	if err != nil || len(after) != 1 || before[0].Node != after[0].Node || before[0].Group != after[0].Group ||
		before[0].Host != after[0].Host || before[0].Port != after[0].Port {
		t.Fatal("inconsistent reader results", before, after, err)
	}
}

func TestPostgresEntryPathEmptyManifestStaysPublished(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	f.exec("DELETE FROM v2_dispatch_investigation_member")
	r, err := UpgradeEntryRouting(ctx, f.db)
	if err != nil || !r.Committed || r.Paths == nil || r.Paths.Members != 0 {
		t.Fatal("empty site", r, err)
	}
	rep, err := u.AddressGroupReport(ctx, f.db, 1, -1, time.Now().Unix(), true, false)
	if err != nil || !rep.PathMode || rep.Conditional != 0 {
		t.Fatal("empty map interpreted as legacy", err)
	}
}

func TestPostgresEntryPathEditsDoNotResurrectRetiredSelectors(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	base := f.group("base.example")
	f.exec("UPDATE v2_dispatch_investigation_group SET host='managed.example' WHERE id=$1", base.ID)
	f.exec("UPDATE v2_server_vmess SET host='other.example(1-3),base.example' WHERE id=7")
	releasePathFixture(t, ctx, f)
	f.assertUserHosts(5, "managed.example")
	// Inserting and reordering unrelated alternatives preserves the surviving
	// original. Replacing it, then writing the old text again, does not.
	f.exec("UPDATE v2_server_vmess SET host='base.example,other.example(1-3),more.example(6-9)' WHERE id=7")
	f.assertUserHosts(5, "managed.example")
	f.exec("UPDATE v2_server_vmess SET host='direct.example' WHERE id=7")
	f.assertUserHosts(5, "direct.example")
	f.assertUserHosts(11, g.Host)
	f.exec("UPDATE v2_server_vmess SET host='other.example(1-3),base.example' WHERE id=7")
	f.assertUserHosts(5, "base.example")
	f.exec("DELETE FROM v2_node_address_rule")
	var cnt int
	if err := f.db.QueryRow("SELECT count(*) FROM v2_entry_branch").Scan(&cnt); err != nil || cnt != 0 {
		t.Fatal("retired links", cnt, err)
	}
	f.assertUserHosts(11, g.Host)
}

func TestPostgresEntryPathSourceBatchIntegrity(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	releasePathFixture(t, ctx, f)
	// Older writers may complete one final batch for an existing source.
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id)
 SELECT $1,'range.example',id,$2 FROM generate_series(1100,1199) id`, g.RootID, g.ID)
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_investigation_member m JOIN v2_entry_source s ON m.source_id=s.id AND m.origin_host=s.origin
 WHERE m.user_id BETWEEN 1100 AND 1199`).Scan(&count); err != nil || count != 100 {
		t.Fatal("unlinked legacy insert", count, err)
	}
	_, err := f.db.ExecContext(ctx, `INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id,source_id)
 SELECT $1,v.host,v.id,$2,s.id FROM (VALUES ('range.example',1200),('wrong.example',1201)) v(host,id)
 CROSS JOIN v2_entry_source s WHERE s.origin='range.example'`, g.RootID, g.ID)
	if err == nil {
		t.Fatal("mismatched source accepted")
	}
	if e := f.db.QueryRow("SELECT count(*) FROM v2_dispatch_investigation_member WHERE user_id IN (1200,1201)").Scan(&count); e != nil || count != 0 {
		t.Fatal("partial batch", count, e)
	}
	if _, err = f.db.ExecContext(ctx, "UPDATE v2_dispatch_investigation_member SET source_id=NULL WHERE user_id=1100"); err == nil {
		t.Fatal("orphaned a published member")
	}
}

func TestPostgresEntryPathAdmissionDoesNotAdoptUnrelatedNode(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	f.enableLifecycle()
	releasePathFixture(t, ctx, f)
	// Remove the existing default from the address scope. A new node with
	// matching text outside the scope must not qualify new ID 151 for it.
	f.exec(`UPDATE v2_server_vmess SET host='direct.example' WHERE id=7;
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(9,'[1]','brand new','base.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 VALUES(151,'fresh@example.test','hash',lpad('151',36,'0'),lpad('151',32,'0'),1,1,1000000,1,1)`)
	if err := f.s.admitInvestigationMembers(ctx); err != nil {
		t.Fatal(err)
	}
	var attached bool
	if err := f.db.QueryRow("SELECT EXISTS(SELECT FROM v2_dispatch_investigation_member WHERE user_id=151)").Scan(&attached); err != nil || attached {
		t.Fatal("unrelated new node adopted member", err)
	}
	f.assertUserHosts(151, "direct.example", "base.example")
	possible, err := u.DispatchEntriesForHostsFrom(ctx, f.db, []string{"base.example"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range possible {
		if u.DispatchEntryContains(e, 151) {
			t.Fatal("unrelated node became discovery candidate")
		}
	}
}

func TestPostgresEntryPathGuardRepairWithoutReassignment(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	releasePathFixture(t, ctx, f)
	f.exec(`DROP TRIGGER entry_source_batch ON v2_dispatch_investigation_member; DROP TRIGGER entry_branch_editor ON v2_server_vmess;
 ALTER TABLE v2_dispatch_investigation_member DROP CONSTRAINT v2_dispatch_investigation_member_source_id_fkey`)
	before := f.snapshot("v2_dispatch_investigation_member")
	if r, e := UpgradeEntryRouting(ctx, f.db); e != nil || r.Committed || r.Digest != "" {
		t.Fatal("schema-only update changed routing", r, e)
	}
	var n int
	if e := f.db.QueryRow(`SELECT count(*) FROM pg_trigger WHERE (tgrelid,tgname) IN
 (('v2_dispatch_investigation_member'::regclass,'entry_source_batch'),('v2_server_vmess'::regclass,'entry_branch_editor'))`).Scan(&n); e != nil || n != 2 {
		t.Fatal("missing guards after no-op upgrade", e, n)
	}
	if e := f.db.QueryRow(`SELECT count(*) FROM pg_constraint WHERE contype='f' AND convalidated
 AND conrelid='v2_dispatch_investigation_member'::regclass AND confrelid='v2_entry_source'::regclass`).Scan(&n); e != nil || n != 1 {
		t.Fatal("missing or duplicated source constraint", e, n)
	}
	f.exec("ALTER TABLE v2_server_vmess DISABLE TRIGGER entry_branch_editor")
	if _, e := UpgradeEntryRouting(ctx, f.db); e == nil || !strings.Contains(e.Error(), "保护未启用") {
		t.Fatal("disabled guard not detected", e)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_member")) {
		t.Fatal("repair changed members")
	}
}

func TestPostgresEntryPathBatchKeepsRouteModeLock(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	releasePathFixture(t, ctx, f)
	insert := `INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id,source_id)
 SELECT $1,'range.example',id,$2,(SELECT id FROM v2_entry_source WHERE origin='range.example') FROM generate_series(3300,3399) id`
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, insert, g.RootID, g.ID); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM v2_entry_timeline WHERE user_id BETWEEN 3300 AND 3399 AND kind='加入'").Scan(&rows); err != nil || rows != 100 {
		t.Fatal("incomplete timeline", rows, err)
	}
	// A second connection cannot publish an independent mode mid-batch.
	if _, err = f.db.ExecContext(ctx, "SELECT id FROM v2_entry_routing WHERE id=1 FOR UPDATE NOWAIT"); err == nil || !strings.Contains(err.Error(), "55P03") {
		t.Fatal("missing mode lock", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE v2_entry_routing SET enabled=true WHERE id=1")
	for _, stmt := range []string{insert,
		"UPDATE v2_dispatch_investigation_member SET group_id=$2 WHERE root_id=$1",
		"DELETE FROM v2_dispatch_investigation_member WHERE root_id=$1 AND group_id=$2"} {
		if _, err = f.db.ExecContext(ctx, stmt, g.RootID, g.ID); err == nil || !strings.Contains(err.Error(), "旧分配已归档") {
			t.Fatal("legacy write accepted", err)
		}
	}
}
