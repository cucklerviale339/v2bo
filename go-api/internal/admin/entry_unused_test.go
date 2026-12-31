package admin

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestEntryUnusedAcceptsOnlyAnExplicitSelection(t *testing.T) {
	valid := EntryCommand{Action: "deleteUnused", Group: 2, Targets: []int64{2, 9}}
	if err := validateRemoval(valid); err != nil {
		t.Fatal(err)
	}
	for _, c := range []EntryCommand{
		{Group: 1}, {Group: 2, Targets: []int64{9}}, {Group: 0, Targets: []int64{0}},
		{Group: 2, Targets: []int64{2, 2}}, {Group: 3, Targets: []int64{3, 2}},
		{Group: 2, Targets: []int64{2}, Address: 3}, {Group: 2, Targets: []int64{2}, Pool: 4},
		{Group: 2, Targets: []int64{2}, Event: 4}, {Group: 2, Targets: []int64{2}, Partial: true},
		{Group: 2, Targets: []int64{2}, Note: "unreviewed"},
	} {
		if err := validateRemoval(c); err == nil {
			t.Fatal("accepted an implicit or ambiguous selection", c)
		}
	}
	for i := int64(10); i <= 208; i++ {
		valid.Targets = append(valid.Targets, i)
	}
	if err := validateRemoval(valid); err == nil {
		t.Fatal("oversize batch accepted")
	}
}

func TestPostgresEntryUnusedNoLossOnMixedOrStaleSelection(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	base := f.group("base.example")
	ids := []int64{g.ID, base.ID}
	slices.Sort(ids)
	c := EntryCommand{Action: "deleteUnused", Group: ids[0], Targets: ids}
	assertBlocked := func(reason string) {
		t.Helper()
		v := f.entryPlan(ctx, c)
		if v.Blocked == "" || !strings.Contains(v.Blocked, reason) || v.Revision != "" || v.Removal != nil {
			t.Fatalf("unsafe preflight %+v", v)
		}
	}
	assertBlocked("全站下发")
	f.exec("UPDATE v2_user SET banned=1 WHERE id BETWEEN 10 AND 100")
	assertBlocked("全站下发")
	f.exec("UPDATE v2_user SET banned=1 WHERE id IN (5,150)")
	f.exec("UPDATE v2_dispatch_investigation_group SET lifecycle_role='stable' WHERE id=$1", base.ID)
	assertBlocked("晋级")
	f.exec("UPDATE v2_dispatch_investigation_group SET lifecycle_role='ordinary', observation_repair_pending=true WHERE id=$1", base.ID)
	assertBlocked("补发")
	f.exec("UPDATE v2_dispatch_investigation_group SET observation_repair_pending=false WHERE id=$1", base.ID)
	f.exec(`INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,source_event,note)
	 SELECT id,7,host,monitor_id,'{}',1,2,0,'hold' FROM v2_dispatch_investigation_group WHERE id=$1`, base.ID)
	assertBlocked("维护")
	f.exec("DELETE FROM v2_entry_maintenance WHERE group_id=$1", base.ID)
	p := f.entryPlan(ctx, c)
	if p.Blocked != "" || p.Removal == nil || p.Revision == "" || p.Relationships != 10 {
		t.Fatal(p)
	}
	write := c
	write.Mode = "apply"
	write.Request = "review-unused-123456"
	write.Revision = p.Revision
	f.exec("UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1", ids[1])
	if _, err := f.s.ManageEntry(ctx, write); err == nil || !strings.Contains(err.Error(), "版本") {
		t.Fatal("stale batch accepted", err)
	}
	write.Revision = f.entryPlan(ctx, c).Revision
	f.exec("UPDATE v2_user SET banned=0 WHERE id=11")
	if _, err := f.s.ManageEntry(ctx, write); err == nil || !strings.Contains(err.Error(), "下发") {
		t.Fatal("new delivery was ignored", err)
	}
	f.exec("UPDATE v2_user SET banned=1 WHERE id=11")
	tables := []string{"v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_monitor", "v2_entry_change", "v2_dispatch_investigation_event"}
	before := f.snapshot(tables...)
	f.exec(`CREATE FUNCTION fail_removal_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	 IF NEW.kind='entry_deleteUnused' THEN RAISE EXCEPTION 'simulated audit failure'; END IF;RETURN NEW;END $$;
	 CREATE TRIGGER fail_removal_audit BEFORE INSERT ON v2_dispatch_investigation_event FOR EACH ROW EXECUTE FUNCTION fail_removal_audit()`)
	write.Revision = f.entryPlan(ctx, c).Revision
	if _, err := f.s.ManageEntry(ctx, write); err == nil || !strings.Contains(err.Error(), "simulated audit failure") {
		t.Fatal("audit guard", err)
	}
	if !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("partial batch after audit failure")
	}
	f.exec("DROP TRIGGER fail_removal_audit ON v2_dispatch_investigation_event")
	v := f.entryApply(ctx, c)
	if v.Removal == nil || !slices.Equal(ids, v.Removal.Groups) || v.Tracked != 0 || len(f.groups()) != 0 {
		t.Fatal("incomplete cleanup", v)
	}
	f.exec("UPDATE v2_user SET banned=0")
	if e := f.s.bootstrapInvestigation(ctx); e != nil || len(f.groups()) != 0 {
		t.Fatal("unchanged monitor recreated a dissolved group", e)
	}
	f.exec("UPDATE v2_dispatch_monitor SET version=version+1 WHERE id=$1", g.MonitorID)
	if e := f.s.bootstrapInvestigation(ctx); e != nil || len(f.groups()) != 1 || f.groups()[0].Host != g.Host {
		t.Fatal("reconfigured monitor not rediscovered", e)
	}
}

func TestPostgresEntryUnusedChecksDownloadableConfigurations(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec("UPDATE v2_user SET u=transfer_enable WHERE id BETWEEN 10 AND 100")
	c := EntryCommand{Action: "deleteUnused", Group: g.ID, Targets: []int64{g.ID}}
	b, err := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if err != nil || len(b.Groups) != 1 || b.Groups[0].Effective != 0 || b.Groups[0].Removable || !strings.Contains(b.Groups[0].RemovalBlock, "可下载") {
		t.Fatal("download-only recipients not protected", err, b.Groups)
	}
	if !strings.Contains(f.entryPlan(ctx, c).Blocked, "可下载") {
		t.Fatal("download-only recipients not protected on write")
	}
	f.exec("UPDATE v2_user SET expired_at=1 WHERE id BETWEEN 10 AND 100")
	if got := f.entryApply(ctx, c); got.Relationships != 8 || got.Removal == nil {
		t.Fatal("expired historical roster", got)
	}
}

func TestPostgresEntryUnusedKeepsOverridesAndActiveOrigin(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	releaseEntryFixture(t, ctx, f)
	f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms) VALUES('old.example',18443,FALSE,30,500)`)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,parent_id,name,kind,host,monitor_id,route_scope,policy,epoch_at,created_at,observation_repair_pending)
	 SELECT $1,$1,'past','candidate',host,id,'business','smart',1,1,true FROM v2_dispatch_monitor WHERE host='old.example'`, g.ID)
	child := f.group("old.example")
	f.exec("UPDATE v2_dispatch_investigation_member SET group_id=$1 WHERE group_id=$2 AND user_id=11", child.ID, g.ID)
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('limited.example','["11"]',1,1)`)
	c := EntryCommand{Action: "deleteUnused", Group: child.ID, Targets: []int64{child.ID}}
	tables := []string{"v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_node_address_group", "v2_node_address_binding", "v2_node_address_rule", "v2_dispatch_global_member", "v2_user", "v2_insider_rule"}
	unmodified := f.snapshot(tables...)
	got := f.entryApply(ctx, c)
	if got.Relationships != 1 || got.Removal == nil || got.Removal.Links != 1 || !got.Removal.Protected || !slices.Equal(got.Removal.Repair, []int64{child.ID}) {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(unmodified, f.snapshot(tables...)) {
		t.Fatal("configuration changed")
	}
	f.assertUserHosts(11, "limited.example")
	f.assertUserHosts(12, g.Host)
	var n, x int
	if err := f.db.QueryRow(`SELECT (SELECT count(*) FROM v2_entry_scope_member WHERE address_id=1),
	 (SELECT count(*) FROM v2_entry_exit WHERE user_id=11 AND root_id=$1)`, g.ID).Scan(&n, &x); err != nil || n != 7 || x != 1 {
		t.Fatal("link/exit mismatch", n, x, err)
	}
	f.exec("DELETE FROM v2_insider_rule")
	f.assertUserHosts(11, "base.example")
	if err := f.s.bootstrapInvestigation(ctx); err != nil {
		t.Fatal(err)
	}
	f.assertUserHosts(11, "base.example")
}
