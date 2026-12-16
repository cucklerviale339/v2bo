package admin

import (
	"database/sql"
	"reflect"
	"testing"

	"forest/go-api/internal/platform/postgres"
)

// Node 8 was visible on iOS, but the account's current client is desktop.
// Both nodes share the same monitoring port, group and current routing epoch.
func addScopedClientNode(t *testing.T, f *splitIntegration, at int64) {
	t.Helper()
	if err := postgres.EnsureSubscribeAccessSchema(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	scopedFixtureEdit(t, f, `INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','iOS only','ios.example(Uios)','18443',18443,'1','tcp',1,1,1)`)
	scopedFixtureEdit(t, f, `INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
 VALUES(1,'vmess',8,$1,$1)`, at-8*86400)
	f.exec(`INSERT INTO v2_entry_client_sample(user_id,epoch,user_agent,channel,delivered_at,completed_ns,receipt_id)
 SELECT id,1,'desktop','app',$1,1,id FROM unnest(ARRAY[5,15]) id`, at-1)
}

func recordScopedWitness(t *testing.T, f *splitIntegration, uid, node, at int64) {
	t.Helper()
	result, err := f.db.ExecContext(f.ctx, `INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,relation_version,generation,binding_version,
   epoch,insider_version,node_version,source,host,port,delivered_at,precise)
 SELECT a.user_id,b.server_type||'-'||b.server_id::text,a.address_id,a.group_id,a.version,g.generation,b.version,
   r.epoch,r.insider_version,r.node_version,'group',g.host,18443,$3,true
 FROM v2_entry_assignment a JOIN v2_dispatch_investigation_group g ON g.id=a.group_id
 JOIN v2_entry_routing r ON r.id=1 JOIN v2_node_address_binding b ON b.address_group_id=a.address_id
 WHERE a.group_id=405 AND a.user_id=$1 AND b.server_type='vmess' AND b.server_id=$2`, uid, node, at)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatal("no test witness", n, err)
	}
}

func scopedWitnessIDs(t *testing.T, f *splitIntegration, at, from, until int64) []int64 {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	g, err := loadAutoGroup(f.ctx, tx, 405)
	if err != nil || g.BindingKey == "" {
		t.Fatal("missing bound endpoints", g, err)
	}
	ids, _, err := autoReceiptUsers(f.ctx, tx, g, at, from, until)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestPostgresScopedOutageRechecksHiddenFirstNode(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	addScopedClientNode(t, f, at)
	// Regenerate the fixture's original witness under the new binding version.
	f.exec(`DELETE FROM v2_entry_receipt WHERE group_id=405`)
	recordScopedWitness(t, f, 15, 8, at-900)
	recordScopedWitness(t, f, 15, 7, at-720)
	if c := scopedAutoPlan(t, f, true); c == nil || c.Action != "split" || !reflect.DeepEqual(c.Users, []int64{15}) {
		t.Fatal("a later visible witness was lost", c)
	}
	recordScopedWitness(t, f, 5, 8, at-850)
	if c := scopedAutoPlan(t, f, true); c == nil || c.Action != "temporary" || c.autoProof.Isolated || len(c.Users) > 0 {
		t.Fatal("unverified second recipient turned a whole-group failure into a split", c)
	}
	recordScopedWitness(t, f, 5, 7, at-700)
	if ids := scopedWitnessIDs(t, f, at, at-7800, at-661); !reflect.DeepEqual(ids, []int64{5, 15}) {
		t.Fatal("both current users must have an eligible witness", ids)
	}
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "temporary" || c.autoProof.Isolated || len(c.Users) > 0 {
		t.Fatal("every member received it", c)
	}
	before := f.snapshot("v2_entry_assignment")
	scopedAutoApply(t, f, c)
	if !reflect.DeepEqual(before, f.snapshot("v2_entry_assignment")) {
		t.Fatal("a whole-group fault moved members")
	}
}

func TestPostgresScopedPromotionRechecksVisibleNodeWithoutReusingStaleProof(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	addScopedClientNode(t, f, at)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.pool("192.0.2.231")
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal(c)
	}
	start := at - stableObserveSeconds - 300
	f.exec(`UPDATE v2_entry_auto_checkpoint SET from_at=$1 WHERE group_id=405`, start)
	for _, id := range []int64{5, 15} {
		recordScopedWitness(t, f, id, 8, start+5)
	}
	recordScopedWitness(t, f, 5, 7, at-1)
	recordScopedWitness(t, f, 15, 7, start+20)
	if c := scopedAutoPlan(t, f, true); c == nil || c.Action != "promote" || !reflect.DeepEqual(c.Users, []int64{15}) {
		t.Fatal("a hidden node must neither mask a later eligible response nor lend it earlier credit", c)
	}
	// All passes must use the exact receipt identity, not just the same user.
	for _, field := range []string{"binding_version", "relation_version", "insider_version", "node_version", "epoch", "generation", "port", "address_id"} {
		f.exec("UPDATE v2_entry_receipt SET " + field + "=" + field + "+1 WHERE user_id=15 AND node='vmess-7'")
		if ids := scopedWitnessIDs(t, f, at, start, at-stableObserveSeconds); len(ids) != 0 {
			t.Fatal("fallback used stale proof", field, ids)
		}
		f.exec("UPDATE v2_entry_receipt SET " + field + "=" + field + "-1 WHERE user_id=15 AND node='vmess-7'")
	}
	// A configuration version change retains physical monitoring continuity.
	// It never revalidates an individual's old receipt, even for disabled rules.
	scopedFixtureEdit(t, f, `INSERT INTO v2_insider_rule(host,match_user_ids,enabled,created_at,updated_at)
 VALUES('disabled.example','["99991"]',0,1,1)`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("old global version reused", c)
	}
	var got int64
	if err := f.db.QueryRow(`SELECT from_at FROM v2_entry_auto_checkpoint WHERE group_id=405`).Scan(&got); err != nil || got != start {
		t.Fatal("unrelated global edit erased group health", got, err)
	}
	scopedFixtureEdit(t, f, `INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'other',1,1)`)
	scopedFixtureEdit(t, f, `INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(9,'[1]','unrelated','another.example','8443',8443,'1','tcp',1,1,1)`)
	scopedFixtureEdit(t, f, `INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
 VALUES(2,'vmess',9,1,1)`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("old node version reused", c)
	}
	if err := f.db.QueryRow(`SELECT from_at FROM v2_entry_auto_checkpoint WHERE group_id=405`).Scan(&got); err != nil || got != start {
		t.Fatal("unrelated binding erased this scope's health", got, err)
	}
	// A rebind to this very same group and timestamp still has a new identity.
	scopedFixtureEdit(t, f, `UPDATE v2_node_address_binding SET address_group_id=address_group_id WHERE server_type='vmess' AND server_id=8`)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal("pre-rebind proof reused", c)
	}
	if err := f.db.QueryRow(`SELECT from_at FROM v2_entry_auto_checkpoint WHERE group_id=405`).Scan(&got); err != nil || got < at {
		t.Fatal("this scope's binding change retained old health", got, err)
	}
}

func TestPostgresScopedReceiverAndObservationHaveSeparateClocks(t *testing.T) {
	f, at := newScopedAutoFixture(t)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.exec(`UPDATE v2_dispatch_monitor_state SET reported_at=$1 WHERE monitor_id IN
  (SELECT id FROM v2_dispatch_monitor WHERE host='range.example')`, at-5)
	if c := scopedAutoPlan(t, f, true); c != nil {
		t.Fatal(c)
	}
	start := at - stableObserveSeconds - 100
	f.exec(`UPDATE v2_entry_auto_checkpoint SET from_at=$1 WHERE group_id=405`, start)
	scopedFixtureEdit(t, f, `UPDATE v2_entry_scope_policy SET receive_group=0,armed_at=$1 WHERE address_id=1`, at-25)
	scopedFixtureEdit(t, f, `UPDATE v2_entry_scope_policy SET receive_group=405,armed_at=$1 WHERE address_id=1`, at-15)
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
  SELECT id,'received-'||id||'@example.test','hash','00000000-0000-0000-0000-'||lpad(id::text,12,'0'),
  lpad(id::text,32,'0'),1,1,1000000,$1::bigint-age,$1::bigint-age FROM (VALUES (61,20),(62,10)) AS new_accounts(id,age)`, at)
	if c := scopedAutoPlan(t, f, true); c == nil || c.Action != "move" || !reflect.DeepEqual(c.Users, []int64{62}) {
		t.Fatal("receiver change replayed an earlier signup", c)
	}
	var since, checked, evaluated int64
	if err := f.db.QueryRow(`SELECT from_at,checked_at,evaluated_at FROM v2_entry_auto_checkpoint WHERE group_id=405`).Scan(&since, &checked, &evaluated); err != nil || since != start || checked != at-5 || evaluated < at {
		t.Fatal("receiver setting reset health or probe time became worker time", since, checked, evaluated, err)
	}
	admin := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 888)}
	admin.deny(RouteCommand{Action: "policy", Address: 1, Group: 405, Policy: "smart"})
	scopedFixtureEdit(t, f, `UPDATE v2_entry_scope_policy SET enabled=false,armed_at=$1 WHERE address_id=1`, at)
	var pending bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM v2_entry_auto_checkpoint WHERE group_id=405)`).Scan(&pending); err != nil || pending {
		t.Fatal("a real automation pause kept old health", pending, err)
	}
}
