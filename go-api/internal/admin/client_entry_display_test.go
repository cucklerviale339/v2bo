package admin

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestScopedClientEntryEditsNeverRewriteHistory(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &DBService{db: db, nodeAddressSchemaOK: true}
	expectEnsureClientEntrySchema(mock)
	ctx := context.Background()
	id, show := int64(7), int64(0)
	req := ClientEntryGroupSaveRequest{ID: &id, Name: "Display", DisplayName: "New", Code: "code", Show: &show, HideMemberNodes: true, Members: []ClientEntryGroupMemberSaveRequest{{ServerType: "vmess", ServerID: 9}}}
	expectClientEntryMutation(mock, true)
	mock.ExpectQuery(`SELECT count\(\*\) FROM "v2_server_vmess" WHERE id IN \(\$1\)`).
		WithArgs(int64(9)).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectExec(`UPDATE v2_client_entry_group SET name=\$3,display_name=\$4, hide_member_nodes=\$5,"show"=\$6,updated_at=\$7 WHERE id=\$1 AND code=\$2`).
		WithArgs(id, "code", "Display", "New", int64(1), int64(0), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM v2_client_entry_group_member WHERE entry_group_id = \$1`).WithArgs(id).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`INSERT INTO v2_client_entry_group_member`).
		WithArgs(id, "vmess", int64(9), nil, sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if ok, err := s.SaveClientEntryGroup(ctx, req); err != nil || !ok {
		t.Fatal(err)
	}

	for _, old := range []ClientEntryGroupSaveRequest{
		{Name: "A", Code: "old", RemoteEnabled: true},
		{Name: "A", Code: "old", RemoteHost: "legacy.example"},
		{Name: "A", Code: "old", IPs: []ClientEntryGroupIPSaveRequest{{IP: "legacy.example"}}},
	} {
		expectClientEntryMutation(mock, true)
		mock.ExpectRollback()
		if ok, err := s.SaveClientEntryGroup(ctx, old); ok || !errors.Is(err, ErrClientEntryHistory) {
			t.Fatalf("legacy fields accepted %v", err)
		}
	}
	expectClientEntryMutation(mock, true)
	mock.ExpectQuery(`SELECT remote_enabled<>0`).WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"protected"}).AddRow(true))
	mock.ExpectRollback()
	if ok, err := s.DeleteClientEntryGroup(ctx, id); ok || !errors.Is(err, ErrClientEntryHistory) {
		t.Fatalf("history dropped %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresRouteAdminClientDisplayHistoryAndMembership(t *testing.T) {
	f := startRouteAdmin(t)
	if err := f.s.ensureClientEntrySchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO v2_client_entry_group(id,code,name,display_name,strategy,remote_enabled,remote_host,created_at,updated_at)
 VALUES(201,'archive','original','original','ordered-fallback',0,'archived.example',1,1),
 (202,'static','static','static','ordered-fallback',0,'',1,1)`)
	f.exec(`INSERT INTO v2_client_entry_group_ip(entry_group_id,ip,created_at,updated_at)
 VALUES (202,'original.example',1,1)`)
	f.exec(`INSERT INTO v2_client_entry_group_member(entry_group_id,server_type,server_id,created_at,updated_at)
 VALUES (201,'vmess',7,1,1)`)
	before := f.snapshot("v2_client_entry_group_ip", "v2_entry_assignment", "v2_node_address_binding")
	for _, id := range []int64{201, 202} {
		list, err := f.s.ListClientEntryGroups(f.ctx, &id)
		if err != nil || len(list) != 1 || ClientEntrySourceCount(list[0]) != 1 {
			t.Fatal("historical source missing", id, err)
		}
		row := list[0]
		show := int64(0)
		payload := ClientEntryGroupSaveRequest{ID: &id, Code: row.Code, Name: row.Name, DisplayName: "Revised", Show: &show, HideMemberNodes: true, Members: []ClientEntryGroupMemberSaveRequest{}}
		if ok, err := f.s.SaveClientEntryGroup(f.ctx, payload); err != nil || !ok {
			t.Fatal("edit", id, err)
		}
		list, err = f.s.ListClientEntryGroups(f.ctx, &id)
		if err != nil || len(list) != 1 || list[0].Show != 0 || !list[0].HideMemberNodes || list[0].DisplayName != "Revised" ||
			len(list[0].Members) != 0 || !reflect.DeepEqual(list[0].IPs, row.IPs) || list[0].RemoteHost != row.RemoteHost || list[0].RemoteEnabled != row.RemoteEnabled {
			t.Fatal("display edit affected old sources", id, err)
		}
		if ok, err := f.s.DeleteClientEntryGroup(f.ctx, id); ok || !errors.Is(err, ErrClientEntryHistory) {
			t.Fatal("history dropped", id, err)
		}
	}
	req := ClientEntryGroupSaveRequest{Code: "presentation", Name: "Display", Members: []ClientEntryGroupMemberSaveRequest{{ServerType: "vmess", ServerID: 7}}}
	if ok, err := f.s.SaveClientEntryGroup(f.ctx, req); err != nil || !ok {
		t.Fatal("display-only creation", err)
	}
	var id int64
	if err := f.db.QueryRowContext(f.ctx, `SELECT id FROM v2_client_entry_group WHERE code='presentation'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	req.ID = &id
	req.Members[0].ServerID = 87654321
	if ok, err := f.s.SaveClientEntryGroup(f.ctx, req); ok || !errors.Is(err, ErrClientEntryChanged) {
		t.Fatal("deleted node reattached", err)
	}
	list, err := f.s.ListClientEntryGroups(f.ctx, &id)
	if err != nil || len(list) != 1 || len(list[0].Members) != 1 || list[0].Members[0].ServerID != 7 || ClientEntrySourceCount(list[0]) != 0 {
		t.Fatal("invalid edit damaged previous membership", err)
	}
	if ok, err := f.s.DeleteClientEntryGroup(f.ctx, id); err != nil || !ok {
		t.Fatal("display-only deletion", err)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_client_entry_group_ip", "v2_entry_assignment", "v2_node_address_binding")) {
		t.Fatal("display edit changed historical IPs or routing membership")
	}
}
