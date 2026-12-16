package admin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPostgresAddressRevisions(t *testing.T) {
	f := newInvestigationIntegration(t)
	read := func() NodeAddressGroupRecord {
		g, err := f.s.ListNodeAddressGroups(f.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return g[0]
	}
	ctx := WithAddressActor(f.ctx, 77)
	initial := read()
	invoke := func(cmd AddressCommand) AddressPlan {
		p, err := f.s.ManageAddress(ctx, cmd)
		if err != nil {
			t.Fatalf("%s: %v", cmd.Operation, err)
		}
		return p
	}
	r := initial.Rules[0]
	oldID := r.ID
	r.Name = "新名称"
	edit := AddressCommand{Group: 1, Rule: r.ID, Value: &r, Mode: "apply", Operation: "save", Revision: initial.Revision}
	invoke(edit)
	after := read()
	if after.Rules[0].ID != oldID || after.Rules[0].Name != r.Name || initial.Revision == after.Revision {
		t.Fatal("single edit did not keep ID")
	}
	if _, err := f.s.ManageAddress(ctx, edit); err == nil {
		t.Fatal("stale write")
	}
	var v int64
	if err := f.db.QueryRow("SELECT id FROM v2_address_audit WHERE actor=77 AND rule_id=$1", r.ID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	cmd := AddressCommand{Group: 1, Rule: r.ID, Mode: "inspect", Operation: "restoreRule", Revision: after.Revision, Version: v}
	p := invoke(cmd)
	if len(p.Historical) != 1 || len(p.Changes) != 1 {
		t.Fatalf("missing version comparison: %+v", p)
	}
	cmd.Mode = "apply"
	invoke(cmd)
	if read().Rules[0].Name != initial.Rules[0].Name {
		t.Fatal("restore rule")
	}
	r.Name = "整体保存"
	req := NodeAddressGroupSaveRequest{ID: &initial.ID, Revision: read().Revision, Name: "修改分组", Rules: []NodeAddressRuleSaveRequest{ruleToRequest(r)}}
	if _, err := f.s.SaveNodeAddressGroup(ctx, req); err != nil {
		t.Fatal(err)
	}
	if read().Rules[0].ID != oldID {
		t.Fatal("lost ID during full edit")
	}
	cmd = AddressCommand{Group: 1, Rule: r.ID, Mode: "inspect", Operation: "delete", Revision: read().Revision}
	if len(invoke(cmd).Blocked) == 0 {
		t.Fatal("dependent delete not blocked")
	}
	cmd.Mode = "apply"
	if _, err := f.s.ManageAddress(ctx, cmd); err == nil {
		t.Fatal("committed referenced deletion")
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "")
	candidate := NodeAddressRuleRecord{Host: "new.example", Enabled: 1, MatchUserIDs: []string{"11", "150"}}
	add := AddressCommand{Group: 1, Value: &candidate, Mode: "preview", Operation: "save", Revision: read().Revision}
	if _, err := f.s.ManageAddress(ctx, add); err == nil {
		t.Fatal("preview allowed by default")
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	p = invoke(add)
	if p.Impact == nil || p.Impact.Affected < 1 || len(p.Blocked) == 0 || len(p.Conflicts) == 0 || p.Conflicts[0].Range != "11" {
		t.Fatalf("preview %+v", p)
	}
	if read().Revision != add.Revision {
		t.Fatal("draft preview wrote configuration")
	}
	add.Mode = "apply"
	if _, err := f.s.ManageAddress(ctx, add); err == nil {
		t.Fatal("shadowed a recovery member")
	}
	candidate.MatchUserIDs = []string{"150"}
	inserted := invoke(add)
	if inserted.Rule == 0 {
		t.Fatal("new rule id missing")
	}
	cmd = AddressCommand{Group: 1, Rule: inserted.Rule, Mode: "apply", Operation: "archive", Revision: read().Revision}
	invoke(cmd)
	archived := ruleMap(read())[cmd.Rule]
	if archived.ArchivedAt == 0 || archived.Enabled != 0 {
		t.Fatal("archive state")
	}
	cmd.Operation = "unarchive"
	cmd.Revision = read().Revision
	invoke(cmd)
	archived = ruleMap(read())[cmd.Rule]
	if archived.ArchivedAt != 0 || archived.Enabled != 0 {
		t.Fatal("unarchive should remain off")
	}
	cmd.Operation = "delete"
	cmd.Revision = read().Revision
	invoke(cmd)
	if _, ok := ruleMap(read())[cmd.Rule]; ok {
		t.Fatal("delete")
	}
	cmd.Operation = "restore"
	cmd.Version = v
	cmd.Revision = read().Revision
	invoke(cmd)
	if read().Name != initial.Name || len(read().Rules) != len(initial.Rules) {
		t.Fatal("group restore")
	}
}
func TestPostgresAddressDeletedRecovery(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.exec("SELECT setval(pg_get_serial_sequence('v2_node_address_group','id'),1,true)")
	ctx := WithAddressActor(f.ctx, 88)
	if _, err := f.s.SaveNodeAddressGroup(ctx, NodeAddressGroupSaveRequest{Name: "可移除", Rules: []NodeAddressRuleSaveRequest{{Host: "empty.example", MatchUserIDs: []string{"200001"}}}}); err != nil {
		t.Fatal(err)
	}
	gs, err := f.s.ListNodeAddressGroups(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := gs[1]
	if _, err := f.s.DeleteNodeAddressGroup(WithAddressRevision(ctx, g.Revision), g.ID); err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := f.db.QueryRow("SELECT max(id) FROM v2_address_audit WHERE group_id=$1", g.ID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ManageAddress(ctx, AddressCommand{Group: g.ID, Mode: "apply", Operation: "restore", Version: version, Revision: "deleted"}); err != nil {
		t.Fatal(err)
	}
	rows, err := f.s.ListNodeAddressGroups(ctx, &g.ID)
	if err != nil || len(rows) != 1 || rows[0].Rules[0].ID != g.Rules[0].ID {
		t.Fatal("failed deleted recovery", err)
	}
}
func TestAddressVersionPrivacy(t *testing.T) {
	raw := []byte(`{"group":{"id":1,"name":"old"},"rules":[{"id":7,"group_id":1,"match_user_ids":"[\u002212\u0022]","match_user_id_ranges":"[]","extra_nodes":"[]","extra_nodes_position":"replace"}]}`)
	doc, err := readVersion(raw)
	if err != nil || doc.Rules[0].MatchUserIDs[0] != "12" {
		t.Fatal("legacy restore", err)
	}
	doc.Rules[0].ExtraNodes = []string{"never-serialize-private-link"}
	b, _ := json.Marshal(diffAddress(NodeAddressGroupRecord{}, doc))
	if strings.Contains(string(b), "never-serialize") {
		t.Fatal("exposed link")
	}
}
func TestAddressVersionStatusLabels(t *testing.T) {
	original := NodeAddressGroupRecord{ID: 1, Rules: []NodeAddressRuleRecord{{ID: 2, ExtraNodesPosition: "before"}}}
	next := NodeAddressGroupRecord{ID: 1, Rules: []NodeAddressRuleRecord{{ID: 2, ArchivedAt: 123, ExtraNodesPosition: "replace"}}}
	fields := diffAddress(original, next)
	if len(fields) != 2 || fields[0].Before != "未归档" || fields[0].After != "已归档" || fields[1].Before != "置于原节点之前" || fields[1].After != "覆盖原节点" {
		t.Fatal(fields)
	}
}
func TestPostgresAddressReviewMode(t *testing.T) {
	f := newInvestigationIntegration(t)
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	groups, err := f.s.ListNodeAddressGroups(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := groups[0]
	r := g.Rules[0]
	cmd := AddressCommand{Operation: "disable", Mode: "inspect", Group: g.ID, Revision: g.Revision, Rule: r.ID}
	p, err := f.s.ManageAddress(f.ctx, cmd)
	if err != nil || !p.CanPreview {
		t.Fatal("enabled draft", err, p)
	}
	if err := f.s.ToggleAddress(f.ctx, g.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ManageAddress(f.ctx, cmd); err == nil {
		t.Fatal("old form should be rejected")
	}
	groups, err = f.s.ListNodeAddressGroups(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Revision = groups[0].Revision
	p, err = f.s.ManageAddress(f.ctx, cmd)
	if err != nil || p.CanPreview {
		t.Fatal("disabled group must not offer rule preview", err)
	}
	cmd.Mode = "preview"
	if _, err := f.s.ManageAddress(f.ctx, cmd); err == nil {
		t.Fatal("unavailable preview")
	}
	ctx := WithAddressRevision(WithAddressActor(f.ctx, 1), "")
	if err := f.s.ToggleAddress(ctx, g.ID, 1); err == nil {
		t.Fatal("web change with missing revision")
	}
}
