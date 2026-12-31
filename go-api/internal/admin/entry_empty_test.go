package admin

import (
	"reflect"
	"strings"
	"testing"

	u "forest/go-api/internal/user"
)

func TestPostgresEntryEmptyReviewPreservesHistory(t *testing.T) {
	f, ctx, root, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms)
 VALUES('empty.example',18443,FALSE,30,500),('child.example',18443,FALSE,30,500)`)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,parent_id,name,kind,host,monitor_id,route_scope,policy,epoch_at,created_at)
 SELECT $1,$1,'空组','observation',host,id,'business','smart',1,1 FROM v2_dispatch_monitor WHERE host='empty.example'`, root.ID)
	var id int64
	if e := f.db.QueryRow("SELECT id FROM v2_dispatch_investigation_group WHERE host='empty.example'").Scan(&id); e != nil {
		t.Fatal(e)
	}
	c := EntryCommand{Action: "deleteEmpty", Group: id}
	board := func() EntryAllocation {
		t.Helper()
		b, e := f.s.EntryBoard(ctx, 1, id, 0)
		if e != nil || len(b.Groups) != 1 {
			t.Fatal("board", e)
		}
		detail, e := f.s.EntryBoard(WithEntryDetail(ctx), 1, id, 0)
		if e != nil || !reflect.DeepEqual(detail.Groups, b.Groups) {
			t.Fatal("empty and protected state differ in detail", e)
		}
		return b.Groups[0]
	}
	blocked := func() {
		t.Helper()
		b := board()
		if b.Empty && b.DeleteBlock == "" {
			t.Fatal("board incorrectly allowed deletion")
		}
		if p := f.entryPlan(ctx, c); p.Blocked != "" {
			return
		}
		t.Fatal("delete should have been blocked")
	}
	if b := board(); !b.Empty || b.DeleteBlock != "" {
		t.Fatal(b)
	}
	if p := f.entryPlan(ctx, EntryCommand{Action: "deleteEmpty", Group: root.ID}); p.Blocked == "" {
		t.Fatal("live group accepted")
	}
	if p := f.entryPlan(ctx, EntryCommand{Action: "deleteEmpty", Group: id, Address: 1}); p.Blocked == "" {
		t.Fatal("scoped delete accepted")
	}
	old := f.entryPlan(ctx, c)
	f.exec("UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1", id)
	stale := c
	stale.Mode = "apply"
	stale.Request = "test-stale-request"
	stale.Revision = old.Revision
	if _, err := f.s.ManageEntry(ctx, stale); err == nil {
		t.Fatal("accepted stale revision")
	}
	f.exec("UPDATE v2_dispatch_investigation_group SET lifecycle_role='stable' WHERE id=$1", id)
	blocked()
	f.exec("UPDATE v2_dispatch_investigation_group SET lifecycle_role='ordinary',root_id=id WHERE id=$1", id)
	blocked()
	f.exec("UPDATE v2_dispatch_investigation_group SET root_id=$1 WHERE id=$2", root.ID, id)
	f.exec(`INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,source_event,note)
 SELECT id,7,host,monitor_id,'{}',1,2,0,'maintenance' FROM v2_dispatch_investigation_group WHERE id=$1`, id)
	blocked()
	f.exec("DELETE FROM v2_entry_maintenance WHERE group_id=$1", id)
	f.exec(`INSERT INTO v2_entry_incident(event_id,group_id,host,monitor_id,created_at,snapshot)
 VALUES(9999,$1,'example.test',1,1,jsonb_build_object('Destinations',jsonb_build_array(jsonb_build_object('ID',$2::bigint))))`, root.ID, id)
	blocked()
	f.exec("UPDATE v2_entry_incident SET closed_at=1 WHERE event_id=9999")
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES($1,'inactive.example',11,$2)`, root.ID, id)
	f.exec("UPDATE v2_user SET banned=1 WHERE id=11")
	blocked()
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('other.example','["11"]',1,1)`)
	if b := board(); b.Empty || !b.Protected || b.Roster != 0 {
		t.Fatal("hidden member treated as empty", b)
	}
	blocked()
	f.exec("DELETE FROM v2_dispatch_investigation_member WHERE group_id=$1", id)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,parent_id,name,kind,host,monitor_id,route_scope,policy,epoch_at,created_at)
 SELECT $1,$2,'下级','observation',host,id,'business','smart',1,1 FROM v2_dispatch_monitor WHERE host='child.example'`, root.ID, id)
	blocked()
	f.exec("UPDATE v2_dispatch_investigation_group SET parent_id=$1 WHERE parent_id=$2", root.ID, id)
	f.exec(`INSERT INTO v2_dispatch_investigation_delivery VALUES($1,1,11,1)`, id)
	unchanged := []string{"v2_dispatch_investigation_member", "v2_dispatch_global_member", "v2_dispatch_monitor", "v2_dispatch_investigation_delivery", "v2_node_address_rule", "v2_entry_incident"}
	before := f.snapshot(unchanged...)
	result := f.entryApply(ctx, c)
	if result.Selected != 0 || result.Tracked != 0 || result.From != "empty.example" || !reflect.DeepEqual(before, f.snapshot(unchanged...)) {
		t.Fatal("collateral damage", result)
	}
	var remaining, audit int
	if e := f.db.QueryRow(`SELECT (SELECT count(*) FROM v2_dispatch_investigation_group WHERE id=$1),
 (SELECT count(*) FROM v2_dispatch_investigation_event WHERE group_id=$1 AND kind='entry_deleteEmpty')`, id).Scan(&remaining, &audit); e != nil || remaining != 0 || audit != 1 {
		t.Fatal(remaining, audit, e)
	}
	if !strings.Contains(f.entryPlan(ctx, c).Blocked, "已删除") {
		t.Fatal("missing group accepted")
	}
}

func TestPostgresEntryDetailKeepsPendingUsersAndCompetingOrigins(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec("UPDATE v2_user SET banned=1 WHERE id=11")
	change := f.entryApply(ctx, EntryCommand{Action: "batch", Group: g.ID, Address: 1, Pool: pool})
	check := func(group int64, drift int) {
		t.Helper()
		full, err := f.s.EntryBoard(ctx, 1, group, 0)
		if err != nil {
			t.Fatal(err)
		}
		narrow, err := f.s.EntryBoard(WithEntryDetail(ctx), 1, group, 0)
		if err != nil || len(narrow.Changes) != 1 || narrow.Changes[0].Expected != 7 || narrow.Changes[0].Drift != drift {
			t.Fatal("missing moved members or expected results", err, narrow.Changes)
		}
		if !reflect.DeepEqual(narrow.Groups, full.Groups) || !reflect.DeepEqual(narrow.Changes, full.Changes) ||
			!reflect.DeepEqual(narrow.Issues, full.Issues) || !reflect.DeepEqual(narrow.Pool, full.Pool) {
			t.Fatal("focused detail differed from full read", group)
		}
	}
	check(g.ID, 0)
	check(change.Destination, 0)
	f.exec("UPDATE v2_user SET banned=1 WHERE id=12")
	check(g.ID, 1)
	check(change.Destination, 1)
	if _, err := f.s.EntryBoard(WithEntryDetail(ctx), 1, 0, 0); err == nil {
		t.Fatal("missing detail group expanded to site")
	}
}

func TestPostgresEntryRouteSetsKeepDistinctNodesAndSelectors(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at) VALUES
 (8,'[1]','same','base.example','443',443,'1','tcp',1,1,1),
 (9,'[1]','unbound','base.example','443',443,'1','tcp',1,1,1),
 (10,'[1]','age','young.example(D30),older.example(D>30)','443',443,'1','tcp',1,1,1),
 (11,'[2]','hidden','base.example','443',443,'1','tcp',1,1,1),
 (12,'[1]','conditional','young.example(D30)','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
 VALUES(1,'vmess',8,1,1),(1,'vmess',11,1,1)`)
	const at = 1797165715
	all, err := u.EntryRoutes(ctx, f.db, at)
	if err != nil {
		t.Fatal(err)
	}
	var want []u.EntryRoute
	for _, r := range all {
		if r.User == 11 {
			want = append(want, r)
		}
	}
	narrow, err := u.EntryRoutesForUsers(ctx, f.db, at, nil, []int64{11, 11, 999999})
	if err != nil || len(narrow) != 4 || !reflect.DeepEqual(want, narrow) {
		t.Fatal("scoped node selection", err, narrow)
	}
	got := map[string]string{}
	for _, r := range narrow {
		got[r.Node] = r.Host
		if r.Node == "vmess-7" || r.Node == "vmess-8" {
			if r.Group != g.ID || r.Address != 1 || r.Root != g.RootID || r.Round != g.Generation {
				t.Fatal("missing lineage", r)
			}
		}
	}
	if !reflect.DeepEqual(got, map[string]string{"vmess-7": g.Host, "vmess-8": g.Host, "vmess-9": "base.example", "vmess-10": "older.example"}) {
		t.Fatal(got)
	}
	if rows, err := u.EntryRoutesForUsers(ctx, f.db, at, nil, nil); err != nil || len(rows) != 0 {
		t.Fatal("empty selection widened")
	}
}

func TestPostgresEntryFixedUseRequiresWinningNode(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec("UPDATE v2_node_address_group SET fixed_host=$1 WHERE id=1", g.Host)
	b, e := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if e != nil || len(b.Groups) != 1 {
		t.Fatal(e)
	}
	v := b.Groups[0]
	if v.Effective != 0 || v.Empty || len(v.Fixed) != 1 || v.Fixed[0].Count != 8 || v.Fixed[0].Address != 1 {
		t.Fatal("fixed use", v)
	}
	if r, e := f.s.GetInvestigationAllocation(ctx, g.ID); e != nil || r.ReadOnlyReason == "" || len(r.Groups) != 0 {
		t.Fatal("expect retained, read-only roster", e)
	}
	f.exec("UPDATE v2_node_address_group SET fixed_host='other.example' WHERE id=1")
	b, e = f.s.EntryBoard(ctx, 1, g.ID, 0)
	if e != nil || len(b.Groups) != 1 || len(b.Groups[0].Fixed) != 0 || b.Groups[0].Empty {
		t.Fatal("did not clear fixed attribution", e)
	}
}
