package admin

import (
	usersvc "forest/go-api/internal/user"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPostgresEntryTimeoutWaitsForRollbackAndProtectsNewerState(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	run := func(edit bool) {
		t.Helper()
		before := f.group(g.Host)
		tx, err := f.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7642309023)`); err != nil {
			t.Fatal(err)
		}
		if edit {
			if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1,reason='reviewed' WHERE id=$1`, g.ID); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan error, 1)
		go func() {
			time.Sleep(60 * time.Millisecond)
			if edit {
				done <- tx.Commit()
			} else {
				done <- tx.Rollback()
			}
		}()
		err = f.s.recordInvestigationTimeout(ctx, before)
		if release := <-done; release != nil || err != nil {
			t.Fatal("retry status", release, err)
		}
		after := f.group(g.Host)
		if !edit && (after.Reason != investigationTimeoutReason || after.Revision != before.Revision) {
			t.Fatal("missed retry status")
		}
		if edit && (after.Reason != "reviewed" || after.Revision != before.Revision+1) {
			t.Fatal("overwrote newer action")
		}
	}
	run(false)
	run(true)
}
func TestPostgresEntryDiscoveryMatchesFullCatalog(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec(`UPDATE v2_dispatch_investigation_group SET host='receiver.example' WHERE id=$1`, g.ID)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,route_scope,epoch_at,created_at) VALUES(1001,'global','candidate','global.example',$1,'global',1,1)`, g.MonitorID)
	f.exec(`INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) SELECT 12,id,1 FROM v2_dispatch_investigation_group WHERE host='global.example'`)
	all, err := usersvc.DispatchEntriesFrom(ctx, f.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"range.example", "receiver.example", "base.example", "global.example", "unknown.example"} {
		want := []usersvc.DispatchEntry{}
		for _, e := range all {
			if e.Host == host {
				want = append(want, e)
			}
		}
		actual, err := usersvc.DispatchEntriesForHostsFrom(ctx, f.db, []string{host})
		if err != nil || !reflect.DeepEqual(want, actual) {
			t.Fatal(host, "discovery mismatch", len(want), len(actual), err)
		}
	}
}

func TestPostgresEntryRosterSeparatesInactiveAndCovered(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec(`DELETE FROM v2_user WHERE id=11`)
	f.exec(`UPDATE v2_user SET banned=1 WHERE id=12`)
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES($1,'unmatched.test',5,$1)`, g.ID)
	b, e := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if e != nil || len(b.Groups) != 1 {
		t.Fatal("board", e)
	}
	v := b.Groups[0]
	if v.Roster != 8 || v.Current != 6 || v.Effective != 6 || v.Inactive != 1 || v.Covered != 1 || v.Hidden != 2 {
		t.Fatal("wrong roster", v)
	}
	p := f.entryPlan(ctx, EntryCommand{Group: g.ID, Action: "whole", Pool: pool})
	if p.Roster != v.Roster || p.Later != v.Hidden || p.Selected != v.Effective {
		t.Fatal("roster mismatch", p)
	}
}

func TestPostgresEntryConcurrentRetryAndStaleReview(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	c := EntryCommand{Group: g.ID, Pool: pool, Action: "whole", Mode: "apply", Request: "change-key-1234"}
	c.Revision = f.entryPlan(ctx, c).Revision
	f.exec(`UPDATE v2_node_address_binding SET updated_at=updated_at+1 WHERE address_group_id=1`)
	if _, e := f.s.ManageEntry(ctx, c); e == nil || !strings.Contains(e.Error(), "重新核对") {
		t.Fatal("accepted stale node binding", e)
	}
	c.Revision = f.entryPlan(ctx, c).Revision
	start := make(chan struct{})
	type result struct {
		p   EntryResult
		err error
	}
	done := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() { <-start; p, e := f.s.ManageEntry(ctx, c); done <- result{p, e} }()
	}
	close(start)
	x, y := <-done, <-done
	if x.err != nil || y.err != nil || !x.p.Committed || !y.p.Committed || x.p.ID != y.p.ID {
		t.Fatal("retry did not return one committed result", x.err, y.err, x.p.ID, y.p.ID)
	}
	var n int
	if e := f.db.QueryRow(`SELECT count(*) FROM v2_entry_change`).Scan(&n); e != nil || n != 1 {
		t.Fatal("audit", e, n)
	}
}
func TestPostgresEntryReplacementAndCheckedChange(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec(`UPDATE v2_node_address_rule SET extra_nodes='["trojan://test@extra.example:443#one"]',extra_nodes_position='replace' WHERE group_id=1`)
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at) VALUES(8,'[1]','second','range.example','443',443,'1','tcp',1,1,1)`)
	f.exec(`INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(1,'vmess',8,1,1)`)
	routes, e := usersvc.EntryRoutes(ctx, f.db, 1797165715)
	if e != nil {
		t.Fatal(e)
	}
	count := 0
	for _, r := range routes {
		if r.User == 11 && r.Address == 1 {
			if r.Group != 0 || r.Host != "extra.example" || !strings.HasPrefix(r.Node, "extra/") {
				t.Fatal("wrong extra route")
			}
			count++
		}
	}
	if count != 1 {
		t.Fatal("wrong extra count", count)
	}
	f.exec(`UPDATE v2_node_address_rule SET extra_nodes='[]' WHERE group_id=1`)
	first := f.entryApply(ctx, EntryCommand{Group: g.ID, Pool: pool, Action: "whole"})
	var other int64
	if err := f.db.QueryRow(`SELECT id FROM v2_dispatch_check_target WHERE kind='pool' AND host='192.0.2.232'`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	f.entryApply(ctx, EntryCommand{Group: g.ID, Pool: other, Action: "whole"})
	b, err := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if err != nil || len(b.Changes) != 2 {
		t.Fatal(err, len(b.Changes))
	}
	old := b.Changes[1]
	if old.ID != first.ID || old.Drift != 0 || old.Superseded != 8 || old.Expected != 0 || b.Changes[0].Match != 8 {
		t.Fatal("intentional change flagged", old)
	}
}

func TestPostgresEntryDefersOnlyRelatedFailures(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.outage(g, []int64{11, 12})
	f.exec(`UPDATE v2_dispatch_monitor_state SET resolved_ip='192.0.2.240' WHERE monitor_id=$1`, g.MonitorID)
	f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms)
 SELECT 'related.example',check_port,true,check_interval_sec,tcp_timeout_ms FROM v2_dispatch_monitor WHERE id=$1`, g.MonitorID)
	f.exec(`INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id) SELECT id,$1 FROM v2_dispatch_monitor WHERE host='related.example'`, f.pid)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,epoch_at,created_at)
 SELECT 992,'related','candidate',host,id,1,1 FROM v2_dispatch_monitor WHERE host='related.example'`)
	f.exec(`INSERT INTO v2_dispatch_monitor_state(monitor_id,probe_id,version,sequence,success,resolved_ip,reported_at)
 SELECT m.id,s.probe_id,m.version,s.sequence,false,s.resolved_ip,s.reported_at FROM v2_dispatch_monitor_state s JOIN v2_dispatch_monitor m ON m.host='related.example' WHERE s.monitor_id=$1`, g.MonitorID)
	check := func(expected bool) {
		t.Helper()
		tx, err := f.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, states, fresh, err := investigationProbeConfig(ctx, tx, g.MonitorID)
		if err != nil || !fresh {
			t.Fatal("probe", err, fresh)
		}
		got, err := f.s.relatedEntryFailure(ctx, tx, g.MonitorID, states)
		if err != nil || got != expected {
			t.Fatal("common failure", err, got)
		}
	}
	check(true)
	f.exec(`UPDATE v2_dispatch_monitor_state SET resolved_ip='192.0.2.241' WHERE monitor_id<>$1`, g.MonitorID)
	check(false)
}

func TestPostgresEntryGlobalCompatiblePoolOnly(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec(`UPDATE v2_dispatch_investigation_group SET route_scope='global' WHERE id=$1`, g.ID)
	f.exec(`INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) SELECT user_id,group_id,1 FROM v2_dispatch_investigation_member WHERE group_id=$1`, g.ID)
	f.exec(`DELETE FROM v2_dispatch_investigation_member WHERE group_id=$1`, g.ID)
	c := EntryCommand{Group: g.ID, Pool: pool, Action: "batch", Address: 1}
	if v := f.entryPlan(ctx, c); v.Blocked == "" {
		t.Fatal("accepted incompatible target", v)
	}
	f.exec(`UPDATE v2_dispatch_check_target SET global_compatible=true WHERE id=$1`, pool)
	board, e := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if e != nil || len(board.Pool) != 1 || board.Pool[0].ID != pool {
		t.Fatal("pool", e, len(board.Pool))
	}
	v := f.entryApply(ctx, c)
	if v.Selected != 8 || v.Destination == g.ID {
		t.Fatal("wrong global result", v)
	}
	f.assertUserHosts(11, v.To)
	f.assertUserHosts(5, "base.example")
}
