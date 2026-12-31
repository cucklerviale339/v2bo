package user

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"testing"

	"forest/go-api/internal/subscribelink"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestDispatchEntriesPriorityAndDeduplicatedOwnership(t *testing.T) {
	servers := []map[string]any{{"type": "vmess", "id": int64(7), "host": "base.example.com"}}
	addresses := &nodeAddressSelector{bindings: map[string]int64{"vmess-7": 3}, rules: map[int64][]nodeAddressRule{3: {
		{ID: 1, Host: "range.example.com", MatchUserIDRanges: []string{"1-100"}},
		{ID: 2, Host: "exact.example.com", MatchUserIDs: []string{"10,20"}},
		{ID: 3, Host: "shadowed.example.com", MatchUserIDRanges: []string{"1-50"}},
	}}}
	insiders := &insiderSelector{rules: []insiderRule{
		{nodeAddressRule{ID: 1, Host: "inside.example.com", MatchUserIDRanges: []string{"15-25"}}},
		{nodeAddressRule{ID: 2, Host: "EXACT.EXAMPLE.COM.", MatchUserIDs: []string{"18"}}},
	}}
	entries, err := configuredDispatchEntries(context.Background(), servers, addresses, insiders)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2][]string{
		"base.example.com":  {{}, {"101-9223372036854775807"}},
		"exact.example.com": {{"10"}, {}},
		"range.example.com": {{}, {"1-9", "11-14", "26-100"}},
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %#v", entries)
	}
	for _, entry := range entries {
		scope, ok := want[entry.Host]
		if !ok || !reflect.DeepEqual(entry.UserIDs, scope[0]) || !reflect.DeepEqual(entry.UserIDRanges, scope[1]) {
			t.Errorf("unexpected scope: %#v", entry)
		}
		if entry.Host == "exact.example.com" && !reflect.DeepEqual(entry.Sources, []string{"节点地址规则 #2"}) {
			t.Errorf("private owner leaked into shared entrance: %#v", entry)
		}
	}
}

func TestDispatchEntriesMatchExistingSelectorsAcrossOverlaps(t *testing.T) {
	addresses := &nodeAddressSelector{bindings: map[string]int64{"trojan-1": 1}, rules: map[int64][]nodeAddressRule{1: {
		{ID: 1, Host: "a.example", MatchUserIDRanges: []string{"3-30", "60-40"}},
		{ID: 2, Host: "b.example", MatchUserIDs: []string{"10,45,90"}, MatchUserIDRanges: []string{"1-100"}},
		{ID: 3, Host: "c.example", MatchUserIDs: []string{"10,70"}},
	}}}
	insiders := &insiderSelector{rules: []insiderRule{
		{nodeAddressRule{ID: 1, Host: "i.example", MatchUserIDRanges: []string{"5-15", "40-50"}}},
		{nodeAddressRule{ID: 2, Host: "j.example", MatchUserIDs: []string{"12,80"}}},
	}}
	entries, err := configuredDispatchEntries(context.Background(), []map[string]any{{"type": "trojan", "id": int64(1), "host": "base.example"}}, addresses, insiders)
	if err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 120; id++ {
		want := []string{"base.example"}
		if _, ok := insiders.Resolve(id); ok {
			want = nil
		} else if host, ok := addresses.Resolve("trojan", 1, serverFetchUser{ID: id}); ok {
			want = []string{host}
		}
		var got []string
		for _, entry := range entries {
			if nodeAddressExactIDTokensMatch(entry.UserIDs, id) || nodeAddressIDRangeTokensMatch(entry.UserIDRanges, id) {
				got = append(got, entry.Host)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ID %d: %v want %v", id, got, want)
		}
	}
}

func TestDispatchEntriesIgnoreConditionalPredicatesAndExcludeExtraNodes(t *testing.T) {
	servers := []map[string]any{{"type": "vmess", "id": int64(1), "host": "base.example(UClash),other.example(P3-5),base.example"}}
	addresses := &nodeAddressSelector{bindings: map[string]int64{"vmess-1": 1}, rules: map[int64][]nodeAddressRule{1: {
		{ID: 1, Host: "unused.example", MatchUserIDs: []string{"2"}, ExtraNodes: []string{"trojan://secret@extra.example:443"}, ExtraNodesPosition: subscribelink.PositionBefore},
		{ID: 2, Host: "replaced.example", MatchUserIDs: []string{"3"}, ExtraNodes: []string{"trojan://secret@extra.example:443"}, ExtraNodesPosition: subscribelink.PositionReplace},
	}}}
	entries, err := configuredDispatchEntries(context.Background(), servers, addresses, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries=%#v", entries)
	}
	for _, entry := range entries {
		if entry.Host != "base.example" && entry.Host != "other.example" {
			t.Fatalf("extra/replaced host included: %#v", entry)
		}
		if !reflect.DeepEqual(entry.UserIDRanges, []string{"1-2", "4-9223372036854775807"}) {
			t.Fatalf("scope=%#v", entry)
		}
	}
}

func TestDispatchSpansMaxIDAndHoles(t *testing.T) {
	got := subtractDispatchSpans([]dispatchSpan{{1, math.MaxInt64}}, []dispatchSpan{{1, 1}, {3, 4}, {math.MaxInt64, math.MaxInt64}})
	if want := []dispatchSpan{{2, 2}, {5, math.MaxInt64 - 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v want %v", got, want)
	}
	got = mergeDispatchSpans([]dispatchSpan{{math.MaxInt64, math.MaxInt64}, {1, 2}, {3, math.MaxInt64 - 1}})
	if !reflect.DeepEqual(got, []dispatchSpan{{1, math.MaxInt64}}) {
		t.Fatal(got)
	}
}

func TestDispatchCatalogDoesNotFilterAccountEligibilityOrNodePermissions(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &DBService{db: db}
	s.nodeAddressSchemaOK = true
	mock.ExpectQuery(`SELECT enabled FROM v2_entry_routing`).WillReturnRows(sqlmock.NewRows([]string{"enabled"}).AddRow(false))
	mock.ExpectQuery(`SELECT r.id, r.group_id`).WillReturnRows(sqlmock.NewRows([]string{"id", "group_id", "host", "ids", "ranges", "extra", "position"}))
	mock.ExpectQuery(`SELECT b.server_type`).WillReturnRows(sqlmock.NewRows([]string{"type", "id", "group_id", "fixed_host"}))
	mock.ExpectQuery(`FROM v2_entry_migrations m LEFT JOIN v2_entry_branch`).WithArgs(EntryPathMigration).WillReturnRows(sqlmock.NewRows([]string{"selector", "slot", "definition", "source_id"}))
	mock.ExpectQuery(`SELECT id, match_user_ids`).WillReturnRows(sqlmock.NewRows([]string{"id", "ids", "ranges", "host", "extra", "position"}))
	for _, table := range serverFetchTables {
		mock.ExpectQuery(fmt.Sprintf(`SELECT id, host, COALESCE\(group_id, ''\), (FALSE|independent_entry) FROM %s WHERE "show" = 1 ORDER BY id ASC`, regexp.QuoteMeta(table.table))).WillReturnRows(sqlmock.NewRows([]string{"id", "host", "group_id", "independent"}).AddRow(int64(1), "shared.example", "[1]", false))
	}
	// Only existing accounts may receive investigation overrides. The original
	// configured range still includes every positive ID without eligibility checks.
	mock.ExpectQuery(`SELECT g.id,m.origin_host.*JOIN v2_user u ON u.id=m.user_id.*JOIN v2_user u ON u.id=w.user_id`).WithoutArgs().WillReturnRows(sqlmock.NewRows([]string{"id", "origin_host", "host", "ordinary_address_group_id", "ordinary_host", "ids", "source_id"}))
	entries, err := s.DispatchEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || len(entries[0].Sources) != 8 || !reflect.DeepEqual(entries[0].UserIDRanges, []string{"1-9223372036854775807"}) {
		t.Fatalf("%#v", entries)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIndexedInvestigationCatalogPreservesOwnership(t *testing.T) {
	const high = math.MaxInt64
	base := []DispatchEntry{
		{Host: "a.example", UserIDs: []string{"1", "7"}, UserIDRanges: []string{"10-15", "9223372036854775806-9223372036854775807"}, Sources: []string{"a"}},
		{Host: "b.example", UserIDRanges: []string{"1-20"}, Sources: []string{"b"}},
	}
	assignments := []InvestigationAssignment{
		{GroupID: 1, UserID: 7, OriginHost: "*", Host: "global.example"},
		{GroupID: 2, UserID: 10, OriginHost: "a.example", Host: "group.example"},
		{GroupID: 2, UserID: high, OriginHost: "a.example", Host: "group.example"},
		{GroupID: 2, UserID: 9, OriginHost: "a.example", Host: "group.example"},
		{GroupID: 3, UserID: 1, OriginHost: "removed.example", Host: "group.example"},
	}
	entries, members, err := investigationCatalogForAssignments(base, assignments)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || !members[1].IDs[7] || !reflect.DeepEqual(members[2].IDs, map[int64]bool{10: true, high: true}) {
		t.Fatalf("unexpected recipients: %+v", members)
	}
	want := map[string][]int64{
		"a.example":      {1, 11, 15, high - 1},
		"b.example":      {1, 9, 10, 11, 15, 20},
		"global.example": {7},
		"group.example":  {10, high},
	}
	got := map[string][]int64{}
	for _, e := range entries {
		for _, id := range []int64{1, 7, 9, 10, 11, 15, 20, high - 1, high} {
			if DispatchEntryContains(e, id) {
				got[e.Host] = append(got[e.Host], id)
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ownership changed: %v", got)
	}
}

func BenchmarkInvestigationCatalogFragmented(b *testing.B) {
	base := DispatchEntry{Host: "base.example", Sources: []string{"base"}}
	var assignments []InvestigationAssignment
	for id := int64(1); id <= 16000; id++ {
		if id%10 == 1 {
			base.UserIDRanges = append(base.UserIDRanges, fmt.Sprintf("%d-%d", id, id+7))
		}
		assignments = append(assignments, InvestigationAssignment{GroupID: 1, UserID: id, OriginHost: base.Host, Host: "target.example"})
	}
	b.ReportAllocs()
	for b.Loop() {
		_, members, err := investigationCatalogForAssignments([]DispatchEntry{base}, assignments)
		if err != nil || len(members[1].IDs) != 12800 {
			b.Fatal("projection changed", err)
		}
	}
}

func TestIndependentDispatchExcludesInsiderRulesAndConfirmedMembers(t *testing.T) {
	nodes := dispatchNodes{
		addresses: &nodeAddressSelector{},
		insiders: &insiderSelector{rules: []insiderRule{{nodeAddressRule: nodeAddressRule{
			MatchUserIDs: []string{"12"}, MatchUserIDRanges: []string{"14-16"},
		}}}},
		independent: []map[string]any{{"id": 34, "type": "v2node", "host": "public.example"}},
		confirmed:   []int64{13, 15},
	}
	entries, err := monitoredDispatchEntries(context.Background(), nodes, nil)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, err = %v", entries, err)
	}
	for _, id := range []int64{12, 13, 14, 15, 16} {
		if DispatchEntryContains(entries[0], id) {
			t.Fatalf("independent entrance includes excluded ID %d", id)
		}
	}
	for _, id := range []int64{1, 11, 17, math.MaxInt64} {
		if !DispatchEntryContains(entries[0], id) {
			t.Fatalf("independent entrance omitted ID %d", id)
		}
	}
}

func TestIndexedDispatchRulesMatchSubscriptionPriority(t *testing.T) {
	rules := []nodeAddressRule{
		{ID: 1, MatchUserIDs: []string{"1,7"}, MatchUserIDRanges: []string{"5-2"}},
		{ID: 2, MatchUserIDs: []string{"4,7"}, MatchUserIDRanges: []string{"3-8"}},
		{ID: 3, MatchUserIDRanges: []string{"9-9223372036854775807"}},
	}
	selector := &nodeAddressSelector{
		bindings: map[string]int64{"vmess-1": 1},
		rules:    map[int64][]nodeAddressRule{1: rules},
	}
	index := indexDispatchRules(rules)
	for _, id := range []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, math.MaxInt64} {
		want, wantOK := selector.ResolveRule("vmess", 1, serverFetchUser{ID: id})
		got, gotOK := index.resolve(id)
		if got.ID != want.ID || gotOK != wantOK {
			t.Fatalf("user %d: got rule %d/%t, want rule %d/%t", id, got.ID, gotOK, want.ID, wantOK)
		}
	}
}
