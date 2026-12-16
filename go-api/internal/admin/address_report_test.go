package admin

import (
	"encoding/json"
	"forest/go-api/internal/config"
	u "forest/go-api/internal/user"
	"os"
	"testing"
)

func TestPostgresAddressReport(t *testing.T) {
	f := newInvestigationIntegration(t)
	g := f.group("range.example")
	f.exec("UPDATE v2_user SET expired_at=1 WHERE id=12")
	f.exec("UPDATE v2_dispatch_investigation_group SET host='override.example' WHERE id=$1", g.ID)
	var rule int64
	if err := f.db.QueryRow("SELECT id FROM v2_node_address_rule WHERE host='range.example'").Scan(&rule); err != nil {
		t.Fatal(err)
	}
	read := func(preview bool) AddressReport {
		t.Helper()
		r, err := f.s.NodeAddressReport(f.ctx, 1, rule, preview)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "")
	r := read(false)
	s := r.Rules[rule]
	if s == nil || s.Accounts != 8 || s.Valid != 7 || s.Direct != 0 || s.Dependencies[g.ID] != 7 || len(s.Members) != 7 {
		t.Fatalf("unexpected covered rule: %+v", s)
	}
	f.exec("DELETE FROM v2_dispatch_investigation_member WHERE user_id=11 AND group_id=$1", g.ID)
	r = read(false)
	if r.Rules[rule].Direct != 1 || r.Rules[rule].Destinations["range.example"] != 1 {
		t.Fatal("missing direct subscriber")
	}
	f.exec("UPDATE v2_node_address_group SET enabled=0 WHERE id=1")
	if _, err := f.s.NodeAddressReport(f.ctx, 1, 0, true); err == nil {
		t.Fatal("preview must default off")
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	r = read(true)
	if r.Enabled || r.Affected != 7 || r.Rules[rule].Direct != 1 {
		t.Fatalf("preview: %+v", r)
	}
	if current := read(false); current.Enabled || len(current.Rules) != 0 {
		t.Fatal("preview changed live state")
	}
}
func TestPostgresAddressDashboard(t *testing.T) {
	f := newInvestigationIntegration(t)
	schema, err := os.ReadFile("../../../database/address-report.pgsql.sql")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(string(schema))
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "1797165715")
	read := func(q AddressQuery) any {
		v, err := f.s.AddressPage(f.ctx, 1, q)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := read(AddressQuery{}).(AddressReport)
	if before.At != 1797165715 || before.Total < 8 {
		t.Fatal(before.Total, before.At)
	}
	if before.Direct+before.Covered-before.DirectAndCovered+before.Other+before.Hidden != before.Total {
		t.Fatal("source breakdown does not match subscribers")
	}
	if read(AddressQuery{Mode: "members", Filter: "其他来源"}).(map[string]any)["Total"] != before.Other {
		t.Fatal("other source count mismatch")
	}
	ids := map[int64]bool{}
	expected := 0
	for id, st := range before.Rules {
		ids[id] = true
		expected += st.Valid
	}
	if read(AddressQuery{Mode: "members", RuleIDs: ids}).(map[string]any)["Total"] != expected {
		t.Fatal("combined rules count differs from member selection")
	}
	for host, counts := range before.Hosts {
		origins := before.Origins[host]
		if origins == nil || counts.Direct != origins.Sources["直接下发"] {
			t.Fatalf("missing or incorrect source counts for %s", host)
		}
		for src, n := range origins.Sources {
			if read(AddressQuery{Mode: "members", Host: host, Filter: src}).(map[string]any)["Total"] != n {
				t.Fatalf("wrong source member count for %s on %s", src, host)
			}
		}
	}
	m := read(AddressQuery{Mode: "members", Search: "11"}).(map[string]any)
	if m["Total"] != 1 || m["Rows"].([]u.AddressMember)[0].ID != 11 {
		t.Fatal(m)
	}
	if read(AddressQuery{Mode: "members"}).(map[string]any)["Total"] != before.Total {
		t.Fatal("member count mismatch")
	}
	changed := read(AddressQuery{Preview: true}).(AddressReport)
	if read(AddressQuery{Mode: "members", Preview: true, Filter: "变化"}).(map[string]any)["Total"] != changed.Affected {
		t.Fatal("preview count mismatch")
	}
	if err := f.s.ToggleAddress(WithAddressActor(f.ctx, 99), 1, 0); err != nil {
		t.Fatal(err)
	}
	if read(AddressQuery{}).(AddressReport).Enabled {
		t.Fatal("stale cache")
	}
	if err := f.s.ToggleAddress(f.ctx, 1, 1); err != nil {
		t.Fatal(err)
	}
	after := read(AddressQuery{}).(AddressReport)
	for id := range before.Rules {
		if after.Rules[id] == nil {
			t.Fatal("rule changed", id)
		}
	}
	if len(read(AddressQuery{Mode: "audit"}).([]json.RawMessage)) != 2 {
		t.Fatal("missing snapshot")
	}
	if _, err := f.s.DeleteNodeAddressGroup(f.ctx, 1); err == nil {
		t.Fatal("bound group deleted")
	}
	us := u.NewDBService(config.Config{}, f.db)
	for i := 0; i < 23; i++ {
		if err := us.RecordAddressDelivery(f.ctx, 11, []string{"example.test"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(read(AddressQuery{Mode: "history", User: 11}).([]json.RawMessage)) != 20 {
		t.Fatal("delivery retention")
	}
}

func TestAddressOriginsByHost(t *testing.T) {
	const h = "shared.example"
	members := []u.AddressMember{
		{ID: 1, Valid: true, Rule: 44, Routes: []u.AddressRoute{
			{Host: h, Node: "n1", Source: "直接下发"},
			{Host: h, Node: "n2", Source: "直接下发"},
			{Host: h, Node: "n3", Source: "业务分组", GroupID: 3},
			{Host: h, Node: "n4", Source: "业务分组", GroupID: 4},
			{Host: "else.example", Node: "n5", Source: "全站分组", GroupID: 6},
		}},
		{ID: 2, Valid: true, Routes: []u.AddressRoute{
			{Host: h, Node: "n1", Source: "业务分组", GroupID: 3},
			{Host: h, Node: "n2", Source: "业务分组", GroupID: 3},
			{Host: h, Node: "n3", Source: "节点原址"},
		}},
		{ID: 3, Valid: false, Routes: []u.AddressRoute{{Host: h, Source: "节点原址"}}},
		{ID: 4, Valid: true, Outside: true, Routes: []u.AddressRoute{{Host: h, Source: "节点原址"}}},
		{ID: 5, Valid: true},
	}
	origins := addressOriginsByHost(members)
	x := origins[h]
	if len(origins) != 2 || x == nil || x.Unmatched != 1 || x.DirectRules[44] != 1 || x.Sources["直接下发"] != 1 || x.Sources["业务分组"] != 2 || x.Sources["节点原址"] != 1 || x.Groups[3] != 2 || x.Groups[4] != 1 || len(x.Groups) != 2 || origins["else.example"].Groups[6] != 1 {
		t.Fatalf("incorrect per-host unique accounts: %+v", x)
	}
	for src, n := range x.Sources {
		got := 0
		for _, member := range members {
			if matchMember(member, AddressQuery{Host: h, Filter: src}, nil) {
				got++
			}
		}
		if n != got {
			t.Errorf("%s count %d differs from member selection %d", src, n, got)
		}
	}
	if matchMember(members[0], AddressQuery{Host: h, Filter: "全站分组"}, nil) {
		t.Fatal("source on a different host matched")
	}
	if matchMember(members[0], AddressQuery{Host: h, Filter: "不存在"}, nil) {
		t.Fatal("unknown source matched")
	}
}
func TestAddressMemberSelectionSets(t *testing.T) {
	m := u.AddressMember{ID: 12, Valid: true, Rule: 44, Routes: []u.AddressRoute{{Host: "a.example", Source: "节点原址"}, {Host: "a.example", Source: "内鬼规则"}}}
	q := AddressQuery{RuleIDs: map[int64]bool{44: true, 55: true}, Filter: "其他来源"}
	if !matchMember(m, q, nil) {
		t.Error("missed a user with only other sources")
	}
	q.RuleIDs = map[int64]bool{55: true}
	if matchMember(m, q, nil) {
		t.Error("unrelated rule matched")
	}
	q.RuleIDs = nil
	for _, source := range []string{"直接下发", "业务分组", "全站分组"} {
		next := m
		next.Routes = append(m.Routes, u.AddressRoute{Host: "b.example", Source: source})
		if matchMember(next, q, nil) {
			t.Errorf("other included user with %s", source)
		}
	}
	m.Routes = nil
	if matchMember(m, q, nil) {
		t.Error("hidden route included in other")
	}
}
