package user

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"
)

// Exercise the actual PostgreSQL projections, guards and receipt writes with
// synthetic records. This uses the project's isolated integration-test DSN
// and a unique empty schema, without relying on any existing subscriber data.
func TestScopedPostgresSubscriptions(t *testing.T) {
	dsn := os.Getenv("DNS_FAILOVER_TEST_DSN")
	if dsn == "" {
		t.Skip("DNS_FAILOVER_TEST_DSN not set")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("test DSN must be a PostgreSQL URL")
	}
	root, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, stop := context.WithTimeout(context.Background(), 45*time.Second)
	defer stop()
	schema := fmt.Sprintf("route_subscription_test_%d", time.Now().UnixNano())
	if _, err := root.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := root.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	values := u.Query()
	values.Set("search_path", schema)
	u.RawQuery = values.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE v2_user(id bigint primary key,group_id int default 5,plan_id int default 1,banned smallint default 0,
 created_at int default 1,u bigint default 1,d bigint default 1,transfer_enable bigint default 100,expired_at bigint);
CREATE TABLE v2_runtime_kv(k text primary key,v text,expire_at bigint);
CREATE TABLE v2_subscribe_access_log(id bigint primary key,user_id bigint,user_agent text,accessed_at bigint);
INSERT INTO v2_user(id) SELECT generate_series(1,10);
UPDATE v2_user SET expired_at=200 WHERE id=1;
UPDATE v2_user SET u=99 WHERE id=2;
UPDATE v2_user SET banned=1 WHERE id=3;
UPDATE v2_user SET plan_id=0 WHERE id=4;
UPDATE v2_user SET transfer_enable=0 WHERE id=5;
UPDATE v2_user SET group_id=99 WHERE id=6;
UPDATE v2_user SET expired_at=0 WHERE id=7;
INSERT INTO v2_subscribe_access_log VALUES(1,7,'ios',100),(2,7,'desktop',130),(3,7,'ios',130),(4,7,'future',250);`)
	for _, table := range serverFetchTables {
		exec("CREATE TABLE " + table.table + ` (id bigint primary key,name text,host text,port text,group_id text default '[5]',"show" smallint default 1,sort int)`)
	}
	s := &DBService{db: db}
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		t.Fatal(err)
	}
	testPostgresLegacyFeedbackAudit(t, ctx, db)
	testMonitorAssignmentProjection(t, ctx, db)
	exec(`INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(10,'Area A',1,1),(11,'Area B',1,1);
INSERT INTO v2_server_trojan(id,name,host,port) VALUES
 (1,'Node A','default-a.example','443,8443'),(2,'Node B','default-b.example','8443'),(3,'Conditional','conditional.example(Uios)','9443'),
 (5,'Invalid port','invalid.example','0,bad,65536');
INSERT INTO v2_server_v2node(id,name,host,port,independent_entry) VALUES(4,'Independent','independent.example','1443',true);
INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(10,'trojan',1,1,1),(11,'trojan',2,1,1);
INSERT INTO v2_node_address_rule(group_id,host,match_user_id_ranges,created_at,updated_at) VALUES(10,'retired.example','["1-100"]',1,1);
INSERT INTO v2_insider_rule(id,host,match_user_ids,created_at,updated_at) VALUES(21,'global.example','["1","2","3","4","5","6","8"]',1,1);
INSERT INTO v2_dispatch_investigation_group(id,address_id,name,kind,host,temporary_host,monitor_id,epoch_at,created_at) VALUES
 (101,10,'One','candidate','original.example','temporary.example',1,2,2),
 (102,11,'Two','candidate','default-b.example','',2,2,2),
 (103,10,'Other','candidate','unused.example','',3,2,2);
INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
 VALUES(10,7,101,2,'test'),(11,7,102,2,'test'),(10,8,101,2,'test'),(10,9,NULL,2,'test');
INSERT INTO v2_entry_restriction(user_id,source_group,confirmed_at,released_at) VALUES(6,101,2,0),(9,101,2,0),(10,101,2,5);
UPDATE v2_entry_routing SET enabled=true,epoch=3,switched_at=150 WHERE id=1;`)
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "200")
	decisions, err := RouteDecisions(ctx, db, 200, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var streamed []RouteDecision
	if err := VisitRouteDecisions(ctx, db, 200, nil, nil, func(uid int64, rows []RouteDecision) {
		for _, r := range rows {
			if r.User != uid {
				t.Fatal("identity changed in group iterator")
			}
		}
		streamed = append(streamed, rows...)
	}); err != nil || !slices.Equal(streamed, decisions) {
		t.Fatalf("streamed and full user decisions differ: %v", err)
	}
	if err := VisitRouteDecisions(ctx, db, 200, []int64{}, nil, func(int64, []RouteDecision) { t.Fatal("empty filter expanded") }); err != nil {
		t.Fatal(err)
	}
	selectUA := "ios"
	var visited []int64
	if err := VisitRouteDecisions(ctx, db, 200, []int64{8, 2, 7}, &selectUA, func(uid int64, rows []RouteDecision) {
		if len(rows) != 4 || rows[2].Unknown {
			t.Fatal("explicit client or visibility changed")
		}
		visited = append(visited, uid)
	}); err != nil || !slices.Equal(visited, []int64{7, 8}) {
		t.Fatalf("stream was not limited to eligible requested IDs: %v %v", visited, err)
	}
	byUser := map[int64]map[string]RouteDecision{}
	for _, r := range decisions {
		if r.User <= 6 || r.Host == "retired.example" {
			t.Fatalf("ineligible user or retired rule %+v", r)
		}
		if byUser[r.User] == nil {
			byUser[r.User] = map[string]RouteDecision{}
		}
		byUser[r.User][r.Node] = r
	}
	if len(byUser) != 4 || len(byUser[7]) != 4 || byUser[7]["trojan-3"].Unknown || !byUser[8]["trojan-3"].Unknown || byUser[8]["v2node-4"].Source != "insider" {
		t.Fatalf("visibility mismatch %+v", byUser)
	}
	board, err := RouteBoardDecisions(ctx, db, 200, nil)
	if err != nil || len(board) != len(byUser) {
		t.Fatalf("board: %v %d", err, len(board))
	}
	for id, routes := range byUser {
		if len(board[id]) != len(routes) {
			t.Fatalf("incomplete board for #%d", id)
		}
		for _, r := range board[id] {
			want := routes[r.Node]
			want.User, want.RelationVersion = 0, 0
			if want != r {
				t.Fatalf("board mismatch %+v %+v", want, r)
			}
		}
	}
	for _, legacy := range []bool{true, false} {
		audit, err := NewRouteAudit(ctx, db, 200, legacy)
		if err != nil {
			t.Fatal(err)
		}
		for _, underlying := range []bool{true, false} {
			read := RequestRouteDecisions
			if legacy {
				read = LegacyRouteDecisions
			}
			if underlying {
				read = RequestRouteDecisionsWithoutInsider
				if legacy {
					read = LegacyRouteDecisionsWithoutInsider
				}
			}
			want, err := read(ctx, db, 200, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []RouteDecision
			for _, batch := range [][]int64{{1, 2, 3, 4, 5}, {6, 7, 8}, {9, 10}} {
				lines, err := audit.Batch(ctx, batch, underlying, nil)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, lines...)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("migration audit differed legacy=%v underlying=%v", legacy, underlying)
			}
		}
	}
	if _, found := byUser[9]["v2node-4"]; found || byUser[10]["v2node-4"].Source != "default" || byUser[9]["trojan-1"].RelationVersion == 0 {
		t.Fatal("restriction or release state missing")
	}
	covered, err := RouteDecisionsWithoutInsider(ctx, db, 200, []int64{8}, nil)
	if err != nil || len(covered) != 4 || covered[0].Group != 101 {
		t.Fatalf("underlying routes: %v %+v", err, covered)
	}
	ua := "ios"
	old, err := LegacyRouteDecisions(ctx, db, 200, []int64{8}, &ua)
	if err != nil || len(old) != 3 || old[0].Host != "global.example" || old[0].Rule != 21 {
		t.Fatalf("legacy visible routes: %v %+v", err, old)
	}
	under, err := LegacyRouteDecisionsWithoutInsider(ctx, db, 200, []int64{8}, &ua)
	if err != nil || len(under) != 4 || under[0].Host != "retired.example" || under[0].Source != "rule" || under[3].Node != "v2node-4" {
		t.Fatalf("legacy underlying routes: %v %+v", err, under)
	}
	requests, err := RequestRouteDecisions(ctx, db, 200, []int64{1, 2, 3, 4, 5, 6}, &ua)
	if err != nil || len(requests) != 8 {
		t.Fatalf("download availability changed: %v %+v", err, requests)
	}
	requestBoard, err := RouteRequestBoardDecisions(ctx, db, 200, &ua)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range requests {
		if (r.User != 2 && r.User != 4) || r.Source != "insider" {
			t.Fatalf("unexpected recipient: %+v", r)
		}
		id := r.User
		r.User, r.RelationVersion = 0, 0
		if !slices.Contains(requestBoard[id], r) {
			t.Fatalf("missing download forecast for #%d: %+v", id, r)
		}
	}
	for _, id := range []int64{2, 4} {
		if len(requestBoard[id]) != 4 || len(board[id]) != 0 {
			t.Fatalf("profile-only user #%d mixed into valid subscriber totals", id)
		}
		servers, err := s.Servers(ctx, id, "ios")
		if err != nil || len(servers) != 4 {
			t.Fatalf("legacy download availability changed for #%d: %v %+v", id, err, servers)
		}
	}
	for _, id := range []int64{1, 3, 5, 6} {
		if len(requestBoard[id]) != 0 {
			t.Fatalf("ineligible user #%d in download forecast", id)
		}
		servers, err := s.Servers(ctx, id, "ios")
		if err != nil || len(servers) != 0 {
			t.Fatalf("inactive user #%d got nodes: %v %+v", id, err, servers)
		}
	}
	request := WithAddressTrace(ctx)
	servers, err := s.Servers(request, 7, "ios")
	if err != nil || len(servers) != 4 {
		t.Fatalf("render: %v (%v) %+v", err, errors.Unwrap(err), servers)
	}
	var actual []RouteReceipt
	for _, server := range servers {
		r, ok := RouteTraceOf(request, server)
		if r.Node == "trojan-1" && (r.Port != 443 || server["port"] != int64(443)) {
			t.Fatalf("multi-port node was not rendered at the projected port: %+v", r)
		}
		if !ok || r != byUser[7][r.Node] || r.Host != fmt.Sprint(server["host"]) {
			t.Fatalf("real and projected routes diverged: %+v", r)
		}
		actual = append(actual, r.Receipt(true))
	}
	if err = s.RecordRouteDelivery(ctx, 7, actual); err != nil {
		t.Fatal(err)
	}
	group := byUser[7]["trojan-1"]
	if group.Host != "temporary.example" || group.Group != 101 || byUser[7]["trojan-2"].Group != 102 {
		t.Fatalf("wrong provenance %+v", group)
	}
	stale := group.Receipt(true)
	stale.RelationVersion++
	if err = s.RecordRouteDelivery(ctx, 7, []RouteReceipt{stale, group.Receipt(false)}); err != nil {
		t.Fatal(err)
	}
	var precise, ambiguous, exposed int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE precise),count(*) FILTER (WHERE NOT precise),(SELECT count(*) FROM v2_dispatch_host_exposure) FROM v2_entry_receipt`).Scan(&precise, &ambiguous, &exposed); err != nil {
		t.Fatal(err)
	}
	if precise != 4 || ambiguous != 2 || exposed != 4 {
		t.Fatalf("precise=%d ambiguous=%d exposed=%d", precise, ambiguous, exposed)
	}
	exec("INSERT INTO v2_entry_eligibility_cutoff(user_id,changed_at) VALUES(7,201)")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "202")
	if err := s.RecordRouteDelivery(request, 7, []RouteReceipt{group.Receipt(true)}); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM v2_entry_receipt WHERE delivered_at=202 AND NOT precise").Scan(&ambiguous); err != nil || ambiguous != 1 {
		t.Fatalf("delayed receipt crossed an entitlement reset: %d %v", ambiguous, err)
	}
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "200")
	entries, members, err := DispatchEntriesWithInvestigationMembersFrom(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(members[101].IDs) != 1 || !members[101].IDs[7] || len(members[103].IDs) > 0 {
		t.Fatalf("unexpected members %+v", members)
	}
	resource := map[string]bool{}
	for _, e := range entries {
		resource[e.Host] = true
	}
	if !resource["unused.example"] || !resource["original.example"] || !resource["temporary.example"] || resource["retired.example"] {
		t.Fatalf("wrong resource inventory %+v", resource)
	}
	exec("ALTER TABLE v2_subscribe_access_log RENAME TO test_log_hidden")
	withoutLog, err := RouteDecisions(ctx, db, 200, []int64{7}, nil)
	if err != nil || len(withoutLog) != 4 || !withoutLog[2].Unknown || withoutLog[2].Node != "trojan-3" {
		t.Fatalf("absent client history should only affect conditional nodes: %v %+v", err, withoutLog)
	}
	withoutLog, err = RouteDecisions(ctx, db, 200, []int64{7}, &ua)
	if err != nil || len(withoutLog) != 4 || withoutLog[2].Unknown || withoutLog[2].Host != "conditional.example" {
		t.Fatalf("explicit UA did not bypass missing history: %v %+v", err, withoutLog)
	}
	testPostgresRouteClientSamples(t, ctx, db, s)
	testPostgresFeedbackSubscriptions(t, ctx, db, s)
}

// Compare only fields consumed by the inventory. A monitor must see the same
// winners as the full legacy query, including masked and vanished accounts.
func testMonitorAssignmentProjection(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO v2_dispatch_investigation_group
 (id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope,active,ordinary_address_group_id,ordinary_host,temporary_host) VALUES
 (201,201,'Business','observation','business.example',1,1,1,'business',true,3,'ordinary.example','tmp.example'),
 (202,202,'Global','observation','global.example',2,1,1,'global',true,0,'',''),
 (203,203,'Inactive','observation','off.example',3,1,1,'global',false,0,'',''),
 (204,204,'Old','observation','retired.example',4,1,1,'business',false,0,'','');
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id)
 VALUES (201,'a.example',1,201),(201,'a.example',2,201),(201,'b.example',3,201),
 (201,'a.example',4,201),(201,'a.example',99,201),(204,'a.example',5,204);
 INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES (2,202,1),(3,203,1),(98,202,1)`); err != nil {
		t.Fatal(err)
	}
	full, err := loadInvestigationAssignments(ctx, tx, 0, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := loadMonitorAssignments(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	index := func(rows []InvestigationAssignment) map[InvestigationAssignment]int {
		result := make(map[InvestigationAssignment]int)
		for _, a := range rows {
			result[InvestigationAssignment{GroupID: a.GroupID, UserID: a.UserID, Host: a.Host, OriginHost: a.OriginHost,
				OrdinaryAddressGroupID: a.OrdinaryAddressGroupID, OrdinaryHost: a.OrdinaryHost}]++
		}
		return result
	}
	if len(compact) != 4 || !reflect.DeepEqual(index(compact), index(full)) {
		t.Fatalf("monitor projection differs from subscription assignments: %v vs %v", compact, full)
	}
	for _, test := range []struct {
		name  string
		hosts []string
		group int64
	}{
		{"business", nil, 201}, {"global", nil, 202}, {"retired", nil, 204},
		{"origin", []string{"a.example"}, 0}, {"temporary", []string{"tmp.example"}, 0},
		{"only global", []string{"unknown.example"}, 0},
	} {
		t.Run("catalog "+test.name, func(t *testing.T) {
			expected, err := loadInvestigationAssignments(ctx, tx, 0, test.hosts, test.group)
			if err != nil {
				t.Fatal(err)
			}
			got, err := loadCatalogAssignments(ctx, tx, test.hosts, test.group)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(index(got), index(expected)) {
				t.Fatal("filtered catalog changed ownership")
			}
			base := []DispatchEntry{{Host: "a.example", UserIDRanges: []string{"1-7"}, Sources: []string{"ordinary"}}, {Host: "b.example", UserIDRanges: []string{"1-7"}, Sources: []string{"second"}}}
			oldEntries, oldMembers, e := investigationCatalogForAssignments(base, expected)
			if e != nil {
				t.Fatal(e)
			}
			newEntries, newMembers, e := investigationCatalogForAssignments(base, got)
			if e != nil || !reflect.DeepEqual(oldEntries, newEntries) || !reflect.DeepEqual(oldMembers, newMembers) {
				t.Fatal("filtered catalog or roster changed", e)
			}
		})
	}
	selected, err := LoadInvestigationAssignmentsForUsers(ctx, tx, []int64{3, 2, 3, 99})
	if err != nil {
		t.Fatal(err)
	}
	wanted := []InvestigationAssignment{}
	for _, row := range full {
		if row.UserID == 2 || row.UserID == 3 {
			wanted = append(wanted, row)
		}
	}
	if len(wanted) != 2 || !reflect.DeepEqual(wanted, selected) {
		t.Fatal("roster edit lost a competing membership or an override")
	}
	// A connection reused by many previews eventually gets a generic plan.
	// Two links on user 1 and a masked link on user 2 must never bleed
	// into one another or into another account's override.
	t.Run("binding projection on a reused connection", func(t *testing.T) {
		if _, e := tx.ExecContext(ctx, `SET LOCAL plan_cache_mode=force_generic_plan;
   INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(10,'Area A',1,1),(11,'Area B',1,1),(21,'Area C',1,1);
   INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at) VALUES(10,1,'[]',1),(11,1,'[]',1),(21,1,'[]',1);
   INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(201,'c.example',1,201);
   INSERT INTO v2_entry_scope_member(address_id,user_id,link_id,old_rule_id)
   SELECT a.id,m.user_id,m.link_id,1 FROM v2_dispatch_investigation_member m CROSS JOIN v2_node_address_group a
   WHERE m.group_id=201 AND m.user_id IN (1,2) AND ((m.origin_host='a.example' AND a.id IN (10,21)) OR (m.origin_host='c.example' AND a.id=11));`); e != nil {
			t.Fatal(e)
		}
		batch, e := LoadInvestigationAssignmentsForUsers(ctx, tx, []int64{2, 1, 3, 1, 99})
		if e != nil || len(batch) != 4 {
			t.Fatal("batch", e, len(batch))
		}
		var want []InvestigationAssignment
		for _, uid := range []int64{1, 2, 3} {
			point, e := LoadInvestigationAssignments(ctx, tx, uid)
			if e != nil {
				t.Fatal(e)
			}
			want = append(want, point...)
		}
		if !reflect.DeepEqual(index(batch), index(want)) {
			t.Fatal("point and batch identities differ")
		}
		verify := func(rows []InvestigationAssignment) {
			for _, r := range rows {
				expected := map[string]string{"a.example": ",10,21,", "c.example": ",11,", "*": ",10,21,", "b.example": ""}
				value, ok := expected[r.OriginHost]
				if !ok || r.BoundAddresses != value || r.isBound(1) || r.isBound(2) {
					t.Errorf("bad link ownership: %+v", r)
				}
			}
		}
		verify(batch)
		verify(want)
		one, err := loadInvestigationAssignments(ctx, tx, 1, nil, 201)
		if err != nil || len(one) != 2 {
			t.Fatal("single user plus group filter", err)
		}
		verify(one)
		one, err = loadInvestigationAssignments(ctx, tx, 1, []string{"c.example"}, 0)
		if err != nil || len(one) != 1 || one[0].OriginHost != "c.example" {
			t.Fatal("single user plus origin filter", err)
		}
		verify(one)
		hidden, e := readInvestigationAssignments(ctx, tx, 0, nil, 0, true)
		if e != nil || len(hidden) != 1 || hidden[0].UserID != 2 || hidden[0].OriginHost != "a.example" {
			t.Fatal("lost covered business row", e)
		}
		verify(hidden)
		unbound, e := LoadInvestigationAssignmentsForUsers(ctx, tx, []int64{4})
		if e != nil || len(unbound) != 1 || unbound[0].BoundAddresses != "" {
			t.Fatal("bound addresses leaked across users", e)
		}
	})
}

func TestEmptyInvestigationEditCannotLoadEntireSite(t *testing.T) {
	if rows, err := queryInvestigationAssignments(context.Background(), nil, -1, nil, 0, false, nil); err != nil || len(rows) > 0 {
		t.Fatal("negative lookup was widened")
	}
	for _, ids := range [][]int64{nil, {}} {
		if assigned, err := LoadInvestigationAssignmentsForUsers(context.Background(), nil, ids); err != nil || len(assigned) != 0 {
			t.Fatal("empty selection was widened")
		}
	}
}
