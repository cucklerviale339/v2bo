package user

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func expectRouteVersions(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("SELECT enabled,epoch,insider_version,node_version FROM v2_entry_routing").
		WillReturnRows(sqlmock.NewRows([]string{"enabled", "epoch", "insider_version", "node_version"}).AddRow(true, 2, 4, 6))
}
func expectRouteAccount(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`SELECT u.id,COALESCE.*FROM v2_user u WHERE u.plan_id>0 AND u.banned=0 AND u.transfer_enable>0 AND u.u::numeric\+u.d<u.transfer_enable.*u.expired_at>\$1`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "group_id", "plan_id", "created_at", "user_agent", "restricted"}).AddRow(42, 5, 2, 100, nil, false))
}
func expectRouteBindings(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("SELECT b.server_type,b.server_id,b.address_group_id,b.version,g.enabled").
		WillReturnRows(sqlmock.NewRows([]string{"server_type", "server_id", "address_group_id", "version", "enabled"}).AddRow("trojan", 3, 10, 30, 1))
}
func expectRouteMembers(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("SELECT a.user_id,a.address_id,COALESCE.*FROM v2_entry_assignment").
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "address", "group", "version", "generation", "host", "default_hosts"}).AddRow(42, 10, 18, 19, 20, "scoped.example", ""))
}

func TestScopedRouteReadAndUnderlyingAssignmentShareTheSameSelector(t *testing.T) {
	for _, mode := range []string{"covered", "underlying", "failed"} {
		t.Run(mode, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT 'shadowsocks' AS kind").WillReturnRows(sqlmock.NewRows([]string{"kind", "id", "name", "host", "group_id", "port", "independent"}).AddRow("trojan", 3, "Test", "default.example", "[5]", "443", false))
			expectRouteVersions(mock)
			expectRouteAccount(mock)
			rules := mock.ExpectQuery("SELECT id, match_user_ids, match_user_id_ranges, host, extra_nodes, extra_nodes_position, exclude_independent FROM v2_insider_rule")
			if mode == "failed" {
				rules.WillReturnError(errors.New("read failed"))
				mock.ExpectRollback()
			} else {
				rules.WillReturnRows(sqlmock.NewRows([]string{"id", "ids", "ranges", "host", "extras", "position", "exclude_independent"}).AddRow(9, "[42]", "[]", "global.example", "[]", "replace", false))
				expectRouteBindings(mock)
				if mode == "underlying" {
					expectRouteMembers(mock)
				}
				mock.ExpectCommit()
			}
			read := RouteDecisions
			if mode == "underlying" {
				read = RouteDecisionsWithoutInsider
			}
			got, err := read(context.Background(), db, 200, nil, nil)
			if mode == "failed" {
				if err == nil || len(got) > 0 {
					t.Fatalf("selector error fell through to default: %v %+v", err, got)
				}
			} else {
				if err != nil || len(got) != 1 {
					t.Fatalf("%v %+v", err, got)
				}
				r := got[0]
				if r.Address != 10 || r.User != 42 || r.Port != 443 || r.Node != "trojan-3" || r.BindingVersion != 30 {
					t.Fatalf("missing node identity %+v", r)
				}
				if mode == "covered" && (r.Group != 0 || r.Rule != 9 || r.Source != "insider" || r.Host != "global.example") {
					t.Fatalf("incorrect cover %+v", r)
				}
				if mode == "underlying" && (r.Group != 18 || r.Source != "group" || r.Host != "scoped.example") {
					t.Fatalf("lost underlying membership %+v", r)
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type routeArrayConverter struct{}

func (routeArrayConverter) ConvertValue(value any) (driver.Value, error) {
	switch value.(type) {
	case []int64, []string:
		return fmt.Sprint(value), nil
	}
	return driver.DefaultParameterConverter.ConvertValue(value)
}

func TestScopedServersReadsForestAndChecksInOneSnapshot(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.ValueConverterOption(routeArrayConverter{}))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &DBService{db: db, nodeAddressSchemaOK: true}
	s.clientEntryEnsureOnce.Do(func() {})
	mock.ExpectBegin()
	expectRouteVersions(mock)
	mock.ExpectQuery(`SELECT id, group_id, plan_id, transfer_enable, banned, created_at, expired_at, EXISTS.*FROM v2_user WHERE id = \$1`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "group_id", "plan_id", "transfer_enable", "banned", "created_at", "expired_at", "restricted"}).AddRow(42, 5, 2, 100, 0, 100, 0, false))
	for _, table := range serverFetchTables {
		rows := sqlmock.NewRows([]string{"id", "name", "host", "group_id", "port"})
		if table.serverType == "trojan" {
			rows.AddRow(3, "Test", "ordinary.example", "[5]", 443)
		}
		mock.ExpectQuery(`SELECT \* FROM ` + table.table + ` WHERE "show"=1`).WillReturnRows(rows)
	}
	mock.ExpectQuery("SELECT id, match_user_ids.* FROM v2_insider_rule").WillReturnRows(sqlmock.NewRows([]string{"id", "ids", "ranges", "host", "extras", "position", "exclude_independent"}))
	expectRouteBindings(mock)
	expectRouteMembers(mock)
	mock.ExpectQuery("SELECT k,v FROM v2_runtime_kv").WillReturnRows(sqlmock.NewRows([]string{"k", "v"}).AddRow("SERVER_TROJAN_LAST_CHECK_AT_3", "1200"))
	mock.ExpectQuery("SELECT id,code,name,display_name,strategy,hide_member_nodes FROM v2_client_entry_group").WillReturnRows(sqlmock.NewRows([]string{"id", "code", "name", "display_name", "strategy", "hide_member_nodes"}).AddRow(8, "regional", "Test", "Test", "ordered-fallback", 1))
	mock.ExpectQuery("SELECT entry_group_id, server_type, server_id, sort FROM v2_client_entry_group_member").WillReturnRows(sqlmock.NewRows([]string{"entry_group_id", "type", "id", "sort"}).AddRow(8, "trojan", 3, nil))
	mock.ExpectCommit()
	ctx := WithForestTrace(context.Background())
	servers, err := s.Servers(ctx, 42, "")
	if err != nil || len(servers) != 1 || fmt.Sprint(servers[0]["host"]) != "scoped.example" || servers[0]["last_check_at"] != int64(1200) {
		t.Fatalf("unexpected response %v (%v) %+v", err, errors.Unwrap(err), servers)
	}
	groups, err := s.ClientEntryGroups(ctx, 42)
	if err != nil || len(groups) != 1 || !groups[0].HideMemberNodes || len(groups[0].Members) != 1 || groups[0].Members[0].ServerID != 3 || groups[0].RemoteEnabled {
		t.Fatalf("inconsistent forest group: %v %+v", err, groups)
	}
	if active, replace := ScopedRouteTrace(ctx); !active || replace {
		t.Fatal("unexpected trace mode")
	}
	r, ok := RouteTraceOf(ctx, servers[0])
	if !ok || r.Generation != 20 || r.RelationVersion != 19 || r.Group != 18 || r.User != 42 {
		t.Fatal(r)
	}
	other := &DBService{db: db}
	for _, tc := range []struct {
		svc *DBService
		id  int64
	}{{s, 43}, {other, 42}} {
		if _, err := tc.svc.ClientEntryGroups(ctx, tc.id); err == nil {
			t.Fatal("another account or database reused Forest presentation")
		}
		if err := tc.svc.RecordRouteDelivery(ctx, tc.id, []RouteReceipt{r.Receipt(true)}); err == nil {
			t.Fatal("receipt crossed site or subscriber")
		}
	}
	for _, field := range []string{"host", "port", "id", "type"} {
		value := servers[0][field]
		servers[0][field] = "999"
		if _, ok := RouteTraceOf(ctx, servers[0]); ok {
			t.Fatalf("mutated %s reused an old decision", field)
		}
		servers[0][field] = value
	}
	mock.ExpectExec("WITH actual AS .*INSERT INTO v2_entry_receipt.*rule_id.*state.epoch=x.epoch.*a.version=x.relation_version.*g.generation=x.generation.*INSERT INTO v2_dispatch_host_exposure").WillReturnResult(sqlmock.NewResult(0, 1))
	if err := s.RecordRouteDelivery(ctx, 42, []RouteReceipt{r.Receipt(true)}); err != nil {
		t.Fatal(err)
	}
	mock.ExpectBegin().WillReturnError(errors.New("snapshot unavailable"))
	if _, err := s.Servers(ctx, 43, ""); err == nil {
		t.Fatal("expected failure refreshing servers")
	}
	if _, ok := RouteTraceOf(ctx, servers[0]); ok {
		t.Fatal("a failed refresh reused the preceding trace")
	}
	if _, err := s.ClientEntryGroups(ctx, 42); err == nil {
		t.Fatal("a failed refresh exposed the preceding provider")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestScopedOriginalDownloadAvailability(t *testing.T) {
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "200")
	for _, tc := range []struct {
		name                     string
		transfer, banned, expiry int64
		allowed                  bool
	}{
		{"expired exactly", 100, 0, 200, false}, {"zero transfer", 0, 0, 0, false}, {"banned", 100, 1, 0, false},
		{"zero expiry", 100, 0, 0, true}, {"negative expiry", 100, 0, -1, true}, {"future expiry", 100, 0, 201, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			s := &DBService{db: db, nodeAddressSchemaOK: true}
			mock.ExpectBegin()
			expectRouteVersions(mock)
			mock.ExpectQuery("SELECT id, group_id, plan_id, transfer_enable, banned, created_at, expired_at, EXISTS").WillReturnRows(
				sqlmock.NewRows([]string{"id", "group_id", "plan_id", "transfer_enable", "banned", "created_at", "expired_at", "restricted"}).
					AddRow(42, 5, nil, tc.transfer, tc.banned, 100, tc.expiry, false))
			reachedNodes := errors.New("stop at first node read")
			if tc.allowed {
				mock.ExpectQuery("SELECT .* FROM v2_server_shadowsocks").WillReturnError(reachedNodes)
				mock.ExpectRollback()
			} else {
				mock.ExpectCommit()
			}
			got, err := s.Servers(WithAddressTrace(context.Background()), 42, "")
			if len(got) > 0 || errors.Is(err, reachedNodes) != tc.allowed || (!tc.allowed && err != nil) {
				t.Fatalf("changed download eligibility: %v %v", tc, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestScopedExtraModesLoadMembershipOnlyWhenNeeded(t *testing.T) {
	for _, tc := range []struct {
		position string
		group    bool
	}{
		{"before", true}, {"replace", false}, {"after", false},
	} {
		t.Run(tc.position, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			d := &routeDataset{now: 200, nodes: []routeNode{{key: "trojan-3", name: "Test", host: "default.example", port: 443, permissions: []int64{5}}}, accounts: []routeAccount{{serverFetchUser: serverFetchUser{ID: 42, GroupID: 5}, uaKnown: true}}}
			mock.ExpectQuery("SELECT id, match_user_ids.* FROM v2_insider_rule").WillReturnRows(sqlmock.NewRows([]string{"id", "ids", "ranges", "host", "extras", "position", "exclude_independent"}).AddRow(9, "[42]", "[]", "", `["trojan://fixture@extra.example:443#Extra"]`, tc.position, false))
			expectRouteBindings(mock)
			if tc.group {
				expectRouteMembers(mock)
			}
			if err := d.load(context.Background(), db, nil, nil, routeReport, false); err != nil {
				t.Fatal(err)
			}
			got, err := d.decisions(context.Background())
			if err != nil || len(got) == 0 {
				t.Fatalf("%v %+v", err, got)
			}
			if tc.group {
				if len(got) != 2 || got[0].Group != 18 || got[1].Source != "extra" || got[1].Replacement {
					t.Fatalf("insertion lost underlying route %+v", got)
				}
			} else if len(got) != 1 || got[0].Source != "extra" || !got[0].Replacement {
				t.Fatalf("legacy replacement leaked original routes %+v", got)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestScopedReceiptFailureSurvivesDatabaseInterruption(t *testing.T) {
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "4321")
	old := investigationDeliveryFailure.Load()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &DBService{db: db}
	mock.ExpectExec("INSERT INTO v2_entry_receipt_issue").WillReturnError(errors.New("database temporarily unavailable"))
	if err := s.MarkRouteDeliveryFailure(context.Background()); err == nil || s.pendingRouteIssue.Load() != 4321 {
		t.Fatalf("missing pending gap: %v", err)
	}
	if investigationDeliveryFailure.Load() != old {
		t.Fatal("new receipt failure crossed into a legacy site")
	}
	mock.ExpectExec("WITH actual AS .*UPDATE v2_entry_receipt_issue.*INSERT INTO v2_entry_receipt").WithArgs(sqlmock.AnyArg(), int64(42), int64(4321), int64(4321), int64(4321), "", int64(0), nil, int64(0), int64(0)).WillReturnResult(sqlmock.NewResult(0, 1))
	e := RouteDecision{User: 42, Node: "trojan-3", Host: "default.example", Port: 443, Source: "default", Epoch: 1}
	if err := s.RecordRouteDelivery(context.Background(), 42, []RouteReceipt{e.Receipt(true)}); err != nil || s.pendingRouteIssue.Load() != 0 {
		t.Fatalf("gap not flushed: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestScopedRouteTimeRequiresExplicitPreview(t *testing.T) {
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "1234")
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "0")
	if routeTime() == 1234 {
		t.Fatal("snapshot applied to live clock")
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	if routeTime() != 1234 {
		t.Fatal("test snapshot ignored")
	}
}
