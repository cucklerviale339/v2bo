package admin

import (
	"context"
	"reflect"
	"strings"
	"testing"

	u "forest/go-api/internal/user"
)

func makeManualRoster(t *testing.T, f *investigationIntegration) InvestigationGroup {
	t.Helper()
	f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms)
 VALUES('staff.example',18443,true,30,500)`)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,manual_only,roster_frozen,route_scope,policy,epoch_at,created_at)
 SELECT 0,'任意名称','observation',host,id,TRUE,TRUE,'global','fixed',1,1 FROM v2_dispatch_monitor WHERE host='staff.example'`)
	f.exec("UPDATE v2_dispatch_investigation_group SET root_id=id WHERE host='staff.example'")
	return f.group("staff.example")
}

func assertFeedbackLinks(t *testing.T, f *investigationIntegration, users []int64, want int) {
	t.Helper()
	var links, bindings int
	if err := f.db.QueryRow(`SELECT (SELECT count(*) FROM v2_dispatch_investigation_member WHERE user_id=ANY($1::bigint[])),
 (SELECT count(*) FROM v2_entry_scope_member WHERE user_id=ANY($1::bigint[]))`, users).Scan(&links, &bindings); err != nil || links != want || bindings != want {
		t.Fatalf("business links=%d bindings=%d want=%d error=%v", links, bindings, want, err)
	}
}

func TestPostgresManualRosterExclusiveMembership(t *testing.T) {
	f, ctx, original, _ := entryFixture(t)
	f.enableLifecycle()
	releasePathFixture(t, ctx, f)
	g := makeManualRoster(t, f)
	f.exec(`UPDATE v2_dispatch_investigation_group SET host='assigned.example' WHERE id=$1`, original.ID)
	old := f.group("assigned.example")
	before := f.snapshot("v2_node_address_rule", "v2_dispatch_monitor", "v2_insider_rule")
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(g, "11", "12", "11")); err != nil {
		t.Fatal(err)
	}
	board, err := f.s.EntryBoard(WithEntryDetail(ctx), 1, g.ID, 0)
	if err != nil || len(board.Groups) != 1 || !board.Groups[0].Feedback || board.Groups[0].Roster != 2 {
		t.Fatal("missing feedback editor", err)
	}
	assertFeedbackLinks(t, f, []int64{11, 12}, 0)
	assertFeedbackLinks(t, f, []int64{13}, 1)
	f.assertUserHosts(11, g.Host)
	f.assertUserHosts(12, g.Host)
	f.assertUserHosts(13, old.Host)
	next := f.group(old.Host)
	if next.Revision == old.Revision || next.Generation != old.Generation || next.EpochAt != old.EpochAt {
		t.Fatal("stale source revision or unrelated clocks changed")
	}
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(g, "12")); err == nil {
		t.Fatal("stale save accepted")
	}
	g = f.group(g.Host)
	bad := lifecycleEditRequest(g, "11", "12")
	bad.UserIDs = nil
	bad.Policy = "smart"
	if err := f.s.EditInvestigation(ctx, bad); err == nil {
		t.Fatal("name-only edit changed manual policy")
	}
	bad.Policy = "fixed"
	bad.ManualOnly = false
	if err := f.s.EditInvestigation(ctx, bad); err == nil {
		t.Fatal("manual roster unfrozen")
	}
	if err := f.s.ReleaseInvestigation(ctx, InvestigationRelease{ID: g.ID, Revision: g.Revision, EntryOnly: true, EffectiveOnly: true, UserIDs: []string{"11", "11"}}); err != nil {
		t.Fatal(err)
	}
	f.assertUserHosts(11, "base.example")
	f.assertUserHosts(12, g.Host)
	if f.group(g.Host).Generation != g.Generation {
		t.Fatal("release invalidated other feedback receipts")
	}
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(f.group(g.Host))); err != nil {
		t.Fatal(err)
	}
	f.assertUserHosts(12, "base.example")
	f.assertUserHosts(13, old.Host)
	assertFeedbackLinks(t, f, []int64{11, 12}, 0)
	var stopped int
	if err := f.db.QueryRow("SELECT count(*) FROM v2_entry_exit WHERE user_id IN(11,12) AND root_id=$1", original.ID).Scan(&stopped); err != nil || stopped != 2 {
		t.Fatal(stopped, err)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_node_address_rule", "v2_dispatch_monitor", "v2_insider_rule")) {
		t.Fatal("release wrote an old rule, monitor or insider")
	}
}

func TestPostgresManualRosterUpgrade(t *testing.T) {
	for _, converted := range []bool{false, true} {
		t.Run(map[bool]string{false: "first", true: "already published"}[converted], func(t *testing.T) {
			f, ctx, ordinary, _ := entryFixture(t)
			if converted {
				releasePathFixture(t, ctx, f)
			}
			g := makeManualRoster(t, f)
			f.exec("INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(11,$1,1),(12,$1,1)", g.ID)
			f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('restricted.example','["11"]',1,1)`)
			f.exec("UPDATE v2_user SET expired_at=1 WHERE id=12")
			f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,route_scope,epoch_at,created_at)
 VALUES(1001,'手动反馈','candidate','other.example',$1,'global',1,1)`, ordinary.MonitorID)
			other := f.group("other.example")
			f.exec("INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(13,$1,1)", other.ID)
			opt := EntryMemberOptions{Paths: true}
			stable := []string{"v2_dispatch_global_member", "v2_dispatch_monitor", "v2_insider_rule", "v2_user"}
			unchanged := f.snapshot(stable...)
			snapshot := []string{"v2_dispatch_investigation_member", "v2_entry_scope_member", "v2_entry_exit", "v2_dispatch_investigation_event"}
			initial := f.snapshot(snapshot...)
			r, e := ReviewEntryMembers(ctx, f.db, opt)
			want := EntryFeedbackReport{Groups: 1, Members: 2, Relations: 2, Bindings: 2}
			if e != nil || r.Committed || r.Feedback == nil || *r.Feedback != want || r.Digest == "" {
				t.Fatal(r, r.Feedback, e)
			}
			if !reflect.DeepEqual(initial, f.snapshot(snapshot...)) {
				t.Fatal("preview changed memberships")
			}
			opt.Confirm = r.Digest
			f.exec("UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1", g.ID)
			if _, e = ReviewEntryMembers(ctx, f.db, opt); e == nil || !strings.Contains(e.Error(), "预检") {
				t.Fatal("accepted stale roster", e)
			}
			if !reflect.DeepEqual(initial, f.snapshot(snapshot...)) {
				t.Fatal("failed preview wrote data")
			}
			if converted {
				opt.Confirm = ""
				r, e = ReviewEntryMembers(ctx, f.db, opt)
				if e != nil {
					t.Fatal(e)
				}
				opt.Confirm = r.Digest
				r, e = ReviewEntryMembers(ctx, f.db, opt)
			} else {
				r, e = UpgradeEntryRouting(ctx, f.db)
			}
			if e != nil || !r.Committed || r.Feedback == nil || *r.Feedback != want {
				t.Fatal(r, r.Feedback, e)
			}
			if !reflect.DeepEqual(unchanged, f.snapshot(stable...)) {
				t.Fatal("roster or protected configuration changed")
			}
			assertFeedbackLinks(t, f, []int64{11, 12}, 0)
			assertFeedbackLinks(t, f, []int64{13}, 1)
			final := f.snapshot(snapshot...)
			if r, e = UpgradeEntryRouting(ctx, f.db); e != nil || r.Committed || r.Feedback != nil || !reflect.DeepEqual(final, f.snapshot(snapshot...)) {
				t.Fatal("not idempotent", r, e)
			}
			f.assertUserHosts(11, "restricted.example")
			f.exec("UPDATE v2_user SET expired_at=NULL WHERE id=12")
			f.assertUserHosts(12, g.Host)
			f.exec("UPDATE v2_insider_rule SET enabled=0")
			f.assertUserHosts(11, g.Host)
			f.assertUserHosts(13, other.Host)
			if e = f.s.ReleaseInvestigation(ctx, InvestigationRelease{ID: other.ID, Revision: other.Revision, UserIDs: []string{"13"}}); e != nil {
				t.Fatal(e)
			}
			f.assertUserHosts(13, ordinary.Host)
		})
	}
}

func TestPostgresManualRosterNoAutomaticAdmission(t *testing.T) {
	f, ctx, root, _ := entryFixture(t)
	f.enableLifecycle()
	g := makeManualRoster(t, f)
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(g, "11", "12")); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at) VALUES(1,'new.example','["11","14"]',1,1)`)
	f.save("new.example", f.pid)
	if err := f.s.discoverInvestigationGroups(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.s.admitInvestigationMembers(ctx); err != nil {
		t.Fatal(err)
	}
	assertFeedbackLinks(t, f, []int64{11, 12}, 0)
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = enrolBusinessMembers(ctx, tx, root.ID, root.ID, root.Host, []int64{11}); err == nil || !strings.Contains(err.Error(), "手动反馈") {
		t.Fatal("writer admitted manual member", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = f.s.EditInvestigation(ctx, lifecycleEditRequest(f.group(g.Host), "11")); err != nil {
		t.Fatal(err)
	}
	if err = f.s.admitInvestigationMembers(ctx); err != nil {
		t.Fatal(err)
	}
	assertFeedbackLinks(t, f, []int64{11, 12}, 0)
	f.assertUserHosts(11, g.Host)
	f.assertUserHosts(12, root.Host)
	checkFeedbackDirectRule(t, ctx, f, 12)
}

func checkFeedbackDirectRule(t *testing.T, ctx context.Context, f *investigationIntegration, uid int64) {
	t.Helper()
	at, _ := addressClock()
	routes, err := u.LegacyRouteDecisions(ctx, f.db, at, []int64{uid}, nil)
	if err != nil || len(routes) != 1 || routes[0].Source != "rule" || routes[0].Group != 0 {
		t.Fatalf("want current direct rule without group, got %+v err=%v", routes, err)
	}
}

func TestPostgresManualRosterRollback(t *testing.T) {
	f, ctx, old, _ := entryFixture(t)
	releasePathFixture(t, ctx, f)
	g := makeManualRoster(t, f)
	f.exec(`CREATE FUNCTION deny_feedback_release() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF OLD.user_id=12 THEN RAISE EXCEPTION 'simulated detach failure'; END IF; RETURN OLD; END $$;
 CREATE TRIGGER deny_feedback_release BEFORE DELETE ON v2_dispatch_investigation_member FOR EACH ROW EXECUTE FUNCTION deny_feedback_release()`)
	snapshot := []string{"v2_dispatch_global_member", "v2_dispatch_investigation_member", "v2_entry_scope_member", "v2_entry_exit", "v2_dispatch_investigation_group", "v2_dispatch_investigation_event"}
	initial := f.snapshot(snapshot...)
	if err := f.s.EditInvestigation(ctx, lifecycleEditRequest(g, "11", "12")); err == nil || !strings.Contains(err.Error(), "simulated") {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(initial, f.snapshot(snapshot...)) {
		t.Fatal("partial edit committed")
	}
	f.exec("INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(11,$1,1),(12,$1,1)", g.ID)
	initial = f.snapshot(snapshot...)
	if _, err := UpgradeEntryRouting(ctx, f.db); err == nil || !strings.Contains(err.Error(), "simulated") {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(initial, f.snapshot(snapshot...)) {
		t.Fatal("partial upgrade committed")
	}
	f.exec("DROP TRIGGER deny_feedback_release ON v2_dispatch_investigation_member")
	f.exec("UPDATE v2_dispatch_investigation_group SET temporary_host='maintenance.example' WHERE id=$1", old.ID)
	if _, err := UpgradeEntryRouting(ctx, f.db); err == nil || !strings.Contains(err.Error(), "维护") {
		t.Fatal("maintenance overwritten", err)
	}
	assertFeedbackLinks(t, f, []int64{11, 12}, 2)
	f.exec("UPDATE v2_dispatch_investigation_group SET temporary_host='' WHERE id=$1", old.ID)
	if err := f.s.ReleaseInvestigation(ctx, InvestigationRelease{ID: g.ID, Revision: g.Revision, UserIDs: []string{"11"}}); err != nil {
		t.Fatal(err)
	}
	assertFeedbackLinks(t, f, []int64{11}, 0)
	assertFeedbackLinks(t, f, []int64{12}, 1)
	f.assertUserHosts(11, "base.example")
	f.assertUserHosts(12, g.Host)
}

func TestPostgresManualRosterHandlesMultipleSources(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	second := f.group("base.example")
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id)
 VALUES($1,'base.example',11,$1),($1,'dormant.example',11,$1)`, second.ID)
	f.exec(`UPDATE v2_dispatch_investigation_group SET host='alternate.example' WHERE id=$1`, second.ID)
	releasePathFixture(t, ctx, f)
	feedback := makeManualRoster(t, f)
	f.assertUserHosts(11, g.Host)
	if e := f.s.EditInvestigation(ctx, lifecycleEditRequest(feedback, "11")); e != nil {
		t.Fatal(e)
	}
	f.assertUserHosts(11, feedback.Host)
	assertFeedbackLinks(t, f, []int64{11}, 0)
	var stopped int
	if err := f.db.QueryRow("SELECT count(*) FROM v2_entry_exit WHERE user_id=11").Scan(&stopped); err != nil || stopped != 3 {
		t.Fatal(stopped, err)
	}
	if e := f.s.EditInvestigation(ctx, lifecycleEditRequest(f.group(feedback.Host))); e != nil {
		t.Fatal(e)
	}
	f.assertUserHosts(11, "base.example")
	f.assertUserHosts(12, g.Host)
	f.assertUserHosts(5, "alternate.example")
}

func TestPostgresManualRosterRejectsLostConditionalNode(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	releasePathFixture(t, ctx, f)
	g := makeManualRoster(t, f)
	f.exec("INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(11,$1,1)", g.ID)
	f.exec("UPDATE v2_server_vmess SET host='base.example(20-30)' WHERE id=7")
	f.assertUserHosts(11, g.Host)
	before := f.snapshot("v2_dispatch_investigation_group", "v2_entry_exit", "v2_dispatch_global_member")
	if _, err := UpgradeEntryRouting(ctx, f.db); err == nil || !strings.Contains(err.Error(), "节点或入口") {
		t.Fatal("conditional node lost", err)
	}
	assertFeedbackLinks(t, f, []int64{11}, 1)
	f.assertUserHosts(11, g.Host)
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_group", "v2_entry_exit", "v2_dispatch_global_member")) {
		t.Fatal("failed upgrade was not atomic")
	}
}
