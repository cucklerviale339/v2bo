package admin

import (
	"context"
	"database/sql"
	u "forest/go-api/internal/user"
	"strings"
	"testing"
	"time"
)

func migrateFixture(t *testing.T, ctx context.Context, f *investigationIntegration) scopeEvidence {
	t.Helper()
	tx, err := f.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	e, err := migrateEntryScope(ctx, tx, 1, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if second, err := migrateEntryScope(ctx, tx, 1, e.At); err != nil || second != e {
		t.Fatal("non-idempotent", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestPostgresEntryScopePreservesRenewalsAndMoves(t *testing.T) {
	f, ctx, g, pool := entryFixture(t)
	f.exec("UPDATE v2_user SET expired_at=1 WHERE id=11")
	e := migrateFixture(t, ctx, f)
	if e.Bound != 8 || e.Valid != 9 || e.Covered != 9 || e.Direct != 0 {
		t.Fatal(e)
	}
	report := func() AddressReport {
		r, err := f.s.NodeAddressReport(ctx, 1, -1, false)
		if err != nil {
			t.Fatal(err)
		}
		if r.Scope == nil || r.Scope.Bound != 8 || len(r.Recovery[g.Host]) != 0 {
			t.Fatal("invalid summary", r.Scope, r.Recovery)
		}
		return r
	}
	r := report()
	if r.Scope.Assigned != 7 || r.Scope.Valid != 7 || r.Unmatched != 2 {
		t.Fatal("expired member", r.Scope, r.Unmatched)
	}
	f.exec("DELETE FROM v2_node_address_rule WHERE group_id=1")
	f.assertUserHosts(12, g.Host)
	p := f.entryApply(ctx, EntryCommand{Action: "batch", Group: g.ID, Address: 1, Pool: pool})
	if p.Selected != 7 || p.Roster != 8 || p.Later != 1 || p.Destination == g.ID {
		t.Fatal("incorrect roster", p)
	}
	f.exec("UPDATE v2_user SET expired_at=NULL WHERE id=11")
	f.assertUserHosts(11, g.Host)
	f.assertUserHosts(12, p.To)
	r = report()
	if r.Scope.Assigned != 8 || r.Scope.Valid != 8 || r.Hosts[p.To].Total != 7 || r.Hosts[g.Host].Total != 1 {
		t.Fatal("wrong renewal destination", r.Scope)
	}
	for _, m := range r.All {
		if m.ID == 12 && (m.BoundGroup != p.Destination || m.Rule != 0 || matchesView(m, "未命中", nil) || !matchesView(m, "按成员下发", nil)) {
			t.Fatal("wrong assignment", m.ID)
		}
	}
	members, err := u.InvestigationMembersForGroup(ctx, f.db, p.Destination)
	if err != nil || len(members[p.Destination].IDs) != 7 {
		t.Fatal("monitor roster", err)
	}
}

func TestPostgresEntryScopeGuardAndIndependentRules(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at) VALUES(1,'direct.example','["12"]',1,1)`)
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('inside.example','["11"]',1,1)`)
	e := migrateFixture(t, ctx, f)
	if e.Bound != 7 || e.Direct != 1 {
		t.Fatal(e)
	}
	r, err := f.s.NodeAddressReport(ctx, 1, -1, false)
	if err != nil || r.Scope == nil || r.Scope.Assigned != 6 || r.Scope.Overridden != 0 || r.Scope.Bound != 6 || r.MaskedBound != 1 || r.MaskedValid != 1 || r.Direct != 1 {
		t.Fatal("mask", err, r.Scope)
	}
	f.assertUserHosts(11, "inside.example")
	f.assertUserHosts(12, "direct.example")
	f.exec("DELETE FROM v2_insider_rule")
	f.assertUserHosts(11, g.Host)
	var oldVersion int64
	if err := f.db.QueryRow("SELECT id FROM v2_address_audit WHERE action='按成员归属下发'").Scan(&oldVersion); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.ManageAddress(ctx, AddressCommand{Mode: "inspect", Operation: "restore", Version: oldVersion, Group: 1})
	if err != nil || !strings.Contains(strings.Join(plan.Blocked, " "), "已由分组管理") {
		t.Fatal("unsafe restore", plan.Blocked, err)
	}
	proposed := AddressCommand{Group: 1, Mode: "inspect", Operation: "save", Value: &NodeAddressRuleRecord{Name: "override", Host: "override.example", MatchUserIDs: []string{"11"}, Enabled: 1}}
	plan, err = f.s.ManageAddress(ctx, proposed)
	if err != nil || !strings.Contains(strings.Join(plan.Blocked, " "), "1 个账号已由分组管理") {
		t.Fatal("draft allowed to replace binding", plan.Blocked, err)
	}
	proposed.Mode = "apply"
	proposed.Revision = plan.Revision
	if _, err = f.s.ManageAddress(ctx, proposed); err == nil {
		t.Fatal("unsafe write")
	}
	var directID int64
	if err = f.db.QueryRow("SELECT id FROM v2_node_address_rule WHERE host='direct.example'").Scan(&directID); err != nil {
		t.Fatal(err)
	}
	plan, err = f.s.ManageAddress(ctx, AddressCommand{Group: 1, Rule: directID, Mode: "inspect", Operation: "delete"})
	if err != nil || !strings.Contains(strings.Join(plan.Warnings, " "), "1 个账号的直发或回退地址将改变") {
		t.Fatal("missing fallback warning", plan.Warnings, err)
	}
	for _, stmt := range []string{
		"UPDATE v2_dispatch_investigation_group SET active=false WHERE id=$1",
		"DELETE FROM v2_dispatch_investigation_member WHERE user_id=11 AND group_id=$1",
		"UPDATE v2_dispatch_investigation_group SET ordinary_host='other.example', ordinary_address_group_id=2 WHERE id=$1",
	} {
		if _, err := f.db.ExecContext(ctx, stmt, g.ID); err == nil {
			t.Fatal("unsafe mutation accepted", stmt)
		}
	}
	f.exec("UPDATE v2_dispatch_investigation_group SET host='changed.example' WHERE id=$1", g.ID)
	f.assertUserHosts(11, "changed.example")
	f.assertUserHosts(12, "direct.example")
	f.exec("UPDATE v2_node_address_group SET fixed_host='fixed.example' WHERE id=1")
	f.assertUserHosts(11, "fixed.example")
	f.assertUserHosts(12, "fixed.example")
	f.exec("UPDATE v2_node_address_group SET fixed_host='',enabled=0 WHERE id=1")
	f.assertUserHosts(11, "base.example")
	f.exec("UPDATE v2_node_address_group SET enabled=1 WHERE id=1")
	f.assertUserHosts(11, "changed.example")
}

func TestPostgresEntryScopeNewAdmissionsMoveOnlyWinningIDs(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.enableLifecycle()
	releasePathFixture(t, ctx, f)
	f.exec(`INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at)
 VALUES(1,'dedicated.example','["19"]',1,1);
 INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 SELECT id,'scope-'||id||'@example.test','hash',lpad(id::text,36,'0'),lpad(id::text,32,'0'),1,1,1000000,1,1
 FROM generate_series(18,19) id`)
	for i := 0; i < 2; i++ {
		if err := f.s.admitInvestigationMembers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	bound, err := u.ScopeGroups(ctx, f.db, 1)
	if err != nil || len(bound) != 9 || bound[18] != g.ID || bound[19] != 0 {
		t.Fatal("admission", bound, err)
	}
	id := int64(1)
	cfg, err := listAddressConfig(ctx, f.db, &id)
	if err != nil || len(cfg) != 1 {
		t.Fatal(err)
	}
	layout := u.NewAddressLayout(activeRules(cfg[0]))
	if layout.Winner(18).ID != 0 || layout.Winner(19).Host != "dedicated.example" || layout.Winner(20).Host != g.Host {
		t.Fatal("remaining ranges")
	}
	f.exec("UPDATE v2_dispatch_investigation_group SET host='later.example' WHERE id=$1", g.ID)
	f.assertUserHosts(18, "later.example")
	f.assertUserHosts(19, "dedicated.example")
	f.save("dedicated.example", f.pid)
	if err := f.s.discoverInvestigationGroups(ctx); err != nil {
		t.Fatal(err)
	}
	bound, err = u.ScopeGroups(ctx, f.db, 1)
	if err != nil || len(bound) != 10 || bound[19] != f.group("dedicated.example").ID {
		t.Fatal("discovery", bound, err)
	}
	var logs int
	if err = f.db.QueryRow("SELECT count(*) FROM v2_address_audit WHERE action='新成员按归属下发'").Scan(&logs); err != nil || logs != 2 {
		t.Fatal("audit", logs, err)
	}
}

func TestPostgresEntryScopeRejectsAmbiguousOrigins(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec("INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(10009,'range.example',11,$1)", g.ID)
	tx, err := f.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = migrateEntryScope(ctx, tx, 1, time.Now().Unix()); err == nil || !strings.Contains(err.Error(), "多个候选") {
		t.Fatal(err)
	}
	var n int
	if err = tx.QueryRow("SELECT count(*) FROM v2_entry_scope").Scan(&n); err != nil || n != 0 {
		t.Fatal("partial change", err)
	}
}
