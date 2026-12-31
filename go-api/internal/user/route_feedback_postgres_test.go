package user

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"
)

func testPostgresLegacyFeedbackAudit(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO v2_server_trojan(id,name,host,port) VALUES(1,'One','default.example','443');
INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(10,'Area',1,1);
INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(10,'trojan',1,1,1);
INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,
 route_scope,manual_only,roster_frozen,policy)
 VALUES(201,201,'Business','observation','business.example',201,1,1,'business',false,false,'smart'),
 (202,202,'Feedback','observation','feedback.example',202,1,1,'global',true,true,'fixed'),
 (203,203,'Smart','observation','smart.example',203,1,1,'global',false,false,'smart');
INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id)
 VALUES(201,'old.example',8,201),(201,'old.example',9,201);
INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at) VALUES(10,1,'[]',1);
INSERT INTO v2_entry_scope_member(address_id,user_id,link_id,old_rule_id)
 SELECT 10,user_id,link_id,1 FROM v2_dispatch_investigation_member WHERE group_id=201;
INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(8,202,1),(9,203,1),(10,202,1)`)
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{8, 9, 10}
	// Feedback upgrade checks a subset twice in the same transaction.
	// Exclude the unrelated group from the working set without losing any
	// address binding of a selected member, even for duplicate input IDs.
	batch, err := loadRouteDataset(ctx, tx, 200, []int64{10, 8, 10, 999}, nil, routeLegacy, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.oldAssignments) != 2 || len(batch.oldAssignments[8]) != 1 || len(batch.oldAssignments[10]) != 1 ||
		!batch.oldAssignments[8][0].isBound(10) || batch.oldAssignments[10][0].isBound(10) {
		t.Fatal("batch read unrelated or incomplete memberships", batch.oldAssignments)
	}
	got, err := batch.decisions(ctx)
	if err != nil || len(got) != 2 {
		t.Fatal("subset decision count", got, err)
	}
	for i, id := range []int64{8, 10} {
		row, e := LegacyRouteDecisions(ctx, tx, 200, []int64{id}, nil)
		if e != nil || len(row) != 1 || row[0] != got[i] {
			t.Fatal("batch and single decisions differ", got[i], row, e)
		}
	}
	audit, err := NewRouteAudit(ctx, tx, 200, true)
	if err != nil {
		t.Fatal(err)
	}
	original, err := audit.Batch(ctx, ids, true, nil)
	if err != nil || len(original) != 3 || original[0].Group != 202 || original[1].Group != 203 || original[2].Group != 202 {
		t.Fatalf("legacy winner changed: %v %+v", err, original)
	}
	if got[0] != original[0] || got[1] != original[2] {
		t.Fatal("batch and full snapshot differ", got, original)
	}
	base, err := audit.BatchWithoutOverrides(ctx, ids, map[int64]bool{202: true}, nil)
	if err != nil || len(base) != 3 || base[0].Group != 201 || base[0].Host != "business.example" ||
		base[1] != original[1] || base[2].Source != "default" || base[2].Host != "default.example" {
		t.Fatalf("feedback audit discarded smart or scoped membership: %v %+v", err, base)
	}
	again, err := audit.Batch(ctx, ids, true, nil)
	if err != nil || !slices.Equal(again, original) {
		t.Fatal("audit changed original old snapshot", err)
	}
}

// Use the same isolated database as TestScopedPostgresSubscriptions. The
// original fixtures include a bound pair, one conditional unbound node and
// an independent node, plus a user with download-only eligibility.
func testPostgresFeedbackSubscriptions(t *testing.T, ctx context.Context, db *sql.DB, s *DBService) {
	t.Helper()
	at := time.Now().Unix() + 120
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", fmt.Sprint(at))
	ua := "ios"
	edit := func(query string) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "SET LOCAL forest.route_command='on'"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	edit(`INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
 VALUES(10,10,101,2,'test'),(11,10,102,2,'test');
INSERT INTO v2_dispatch_investigation_group(id,address_id,name,kind,host,monitor_id,epoch_at,created_at,
 route_scope,lifecycle_role,policy,manual_only,roster_frozen,generation)
 VALUES(140,0,'Feedback','observation','feedback.example',140,2,2,'global','ordinary','fixed',true,true,5),
 (141,0,'Standby','candidate','standby.example',141,2,2,'global','ordinary','fixed',true,true,6);
UPDATE v2_insider_rule SET exclude_independent=true WHERE id=21`)
	read := func(id int64) []RouteDecision {
		t.Helper()
		request := WithAddressTrace(ctx)
		servers, err := s.Servers(request, id, ua)
		if err != nil {
			t.Fatal(err)
		}
		var actual []RouteDecision
		for _, node := range servers {
			r, ok := RouteTraceOf(request, node)
			if !ok || r.Host != fmt.Sprint(node["host"]) {
				t.Fatalf("missing request trace: %+v", r)
			}
			actual = append(actual, r)
		}
		forecast, err := RequestRouteDecisions(ctx, db, at, []int64{id}, &ua)
		if err != nil || len(forecast) != len(actual) {
			t.Fatalf("request forecast %d: %v %+v %+v", id, err, forecast, actual)
		}
		for _, r := range actual {
			if !slices.Contains(forecast, r) {
				t.Fatalf("request and forecast diverged for %d: %+v", id, r)
			}
		}
		return actual
	}
	old := read(10)
	if len(old) != 4 || old[0].Group != 101 || old[1].Group != 102 || old[2].Source != "default" || old[3].Node != "v2node-4" {
		t.Fatalf("missing original routes: %+v", old)
	}
	edit(`INSERT INTO v2_entry_feedback_member(user_id,group_id,updated_at) VALUES(10,140,3),(8,140,3),(9,140,3)`)
	now := read(10)
	if len(now) != 4 || now[3].Source != "default" || now[3].Host != "independent.example" {
		t.Fatalf("feedback changed independent visibility: %+v", now)
	}
	for i, r := range now[:3] {
		if r.Source != "feedback" || r.Host != "feedback.example" || r.Group != 140 || r.Generation != 5 ||
			r.RelationVersion <= 0 || r.RelationVersion != now[0].RelationVersion || r.Address != old[i].Address || r.BindingVersion != old[i].BindingVersion {
			t.Fatalf("feedback provenance: %+v", r)
		}
	}
	if v := read(9); len(v) != 3 || v[0].Source != "feedback" {
		t.Fatalf("feedback lifted independent restriction: %+v", v)
	}
	if v := read(8); len(v) != 3 || v[0].Source != "insider" {
		t.Fatalf("migrated insider visibility: %+v", v)
	}
	noInsider, err := RequestRouteDecisionsWithoutInsider(ctx, db, at, []int64{8}, &ua)
	if err != nil || len(noInsider) != 4 || noInsider[0].Source != "feedback" || noInsider[3].Node != "v2node-4" {
		t.Fatalf("ignoring insider lost feedback or independent route: %v %+v", err, noInsider)
	}
	base, err := RequestRouteDecisionsWithoutOverrides(ctx, db, at, []int64{8}, &ua)
	if err != nil || len(base) != 4 || base[0].Group != 101 || base[1].Source != "default" || base[3].Node != "v2node-4" {
		t.Fatalf("underlying routes: %v %+v", err, base)
	}
	audit, err := NewRouteAudit(ctx, db, at, false)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := audit.BatchWithoutOverrides(ctx, []int64{8}, nil, &ua); err != nil || !slices.Equal(rows, base) {
		t.Fatalf("underlying batch differs from explicit forecast: %v %+v", err, rows)
	}
	if rows, err := audit.Batch(ctx, []int64{8}, true, &ua); err != nil || !slices.Equal(rows, noInsider) {
		t.Fatalf("underlying batch polluted the feedback layer: %v %+v", err, rows)
	}
	legacy, err := LegacyRouteDecisions(ctx, db, at, []int64{10}, &ua)
	if err != nil || len(legacy) != 4 || legacy[0].Host != "retired.example" || legacy[0].Source != "rule" {
		t.Fatalf("feedback changed legacy selector: %v %+v", err, legacy)
	}
	board, err := RouteBoardDecisions(ctx, db, at, &ua)
	if err != nil || len(board[10]) != 4 || board[10][0].Group != 140 || board[10][0].Source != "feedback" || len(board[8]) != 3 {
		t.Fatalf("feedback board: %v %+v", err, board)
	}
	_, members, err := DispatchEntriesWithInvestigationMembersFrom(ctx, db)
	if err != nil || len(members[140].IDs) != 2 || !members[140].IDs[10] || !members[140].IDs[9] || members[141].Host != "standby.example" || members[101].IDs[10] {
		t.Fatalf("wrong feedback inventory: %v %+v", err, members)
	}
	_, counted, err := InvestigationSubscriptionCounts(ctx, db, at)
	if err != nil || len(counted[140]) != 2 || counted[101][10] {
		t.Fatalf("wrong group count: %v %+v", err, counted)
	}
	write := func(rows []RouteDecision) {
		t.Helper()
		items := make([]RouteReceipt, 0, len(rows))
		for _, r := range rows {
			items = append(items, r.Receipt(true))
		}
		if err := s.RecordRouteDelivery(ctx, 10, items); err != nil {
			t.Fatal(err)
		}
	}
	write(old)
	write(now)
	stale := slices.Clone(now[:3])
	stale[0].BindingVersion++
	stale[1].Generation++
	stale[2].RelationVersion++
	write(stale)
	check := func(count, precise int) {
		t.Helper()
		var total, feedback int
		if err := db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE source='feedback' AND group_id=140 AND precise)
 FROM v2_entry_receipt WHERE user_id=10`).Scan(&total, &feedback); err != nil || total != count || feedback != precise {
			t.Fatalf("feedback receipt history: %v total=%d precise=%d", err, total, feedback)
		}
	}
	check(11, 3)
	var staleLower int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM v2_entry_receipt WHERE user_id=10 AND precise
 AND source IN ('group','default') AND node<>'v2node-4'`).Scan(&staleLower); err != nil || staleLower != 0 {
		t.Fatalf("feedback member credited to lower route: %v %d", err, staleLower)
	}
	edit(`DELETE FROM v2_entry_feedback_member WHERE user_id=10`)
	if restored := read(10); !slices.Equal(restored, old) {
		t.Fatalf("removal changed scoped links: %+v %+v", old, restored)
	}
	edit(`INSERT INTO v2_entry_feedback_member(user_id,group_id,updated_at) VALUES(10,140,5)`)
	write(now[:3])
	check(14, 3)
	edit(`INSERT INTO v2_insider_rule(id,match_user_ids,host,extra_nodes,extra_nodes_position,exclude_independent,created_at,updated_at)
 VALUES(22,'["10"]','','["trojan://example@extra.example:443#Extra"]','before',true,6,6)`)
	if v := read(10); len(v) != 4 || v[0].Source != "extra" || v[1].Source != "feedback" {
		t.Fatalf("migrated append lost feedback or showed an independent node: %+v", v)
	}
	resolve, err := ReadRouteOverrides(ctx, db)
	if err != nil || !resolve(8).ExcludeIndependent || !resolve(10).ExcludeIndependent || resolve(10).Host != "" || resolve(10).Replacement {
		t.Fatalf("alternative-client selection lost migration flag: %v", err)
	}
	edit("UPDATE v2_insider_rule SET exclude_independent=false WHERE id=22")
	if v := read(10); len(v) != 5 || v[0].Source != "extra" || v[1].Source != "feedback" || v[4].Source != "default" {
		t.Fatalf("new append should preserve independent access: %+v", v)
	}
}
