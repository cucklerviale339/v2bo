package user

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestScopedBoardSharesOnlyEqualPresentationRows(t *testing.T) {
	d, a := routeFixture()
	for _, id := range []int64{42, 43, 44, 45} {
		a.ID = id
		d.accounts = append(d.accounts, a)
		d.members[routeMemberKey{id, 10}] = routeMember{group: 8, host: "shared.example", generation: 4, version: id}
		d.members[routeMemberKey{id, 11}] = routeMember{group: 18, host: "second.example", generation: 5, version: id + 10}
	}
	d.members[routeMemberKey{44, 10}] = routeMember{group: 77, host: "shared.example", generation: 4, version: 44}
	d.accounts[3].restricted = true
	view, err := d.boardIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(view) != 4 || len(view[42]) != 4 || len(view[45]) != 3 {
		t.Fatalf("incorrect visibility in index %+v", view)
	}
	if &view[42][0] != &view[43][0] || &view[42][0] == &view[44][0] || view[44][0].Group != 77 {
		t.Fatal("wrong presentation sharing")
	}
	for id, rows := range view {
		if len(rows) != cap(rows) {
			t.Fatal("shared slice had spare capacity")
		}
		for _, r := range rows {
			if r.User != 0 || r.RelationVersion != 0 {
				t.Fatalf("account #%d retained private identity %+v", id, r)
			}
		}
	}
	// All shared state is snapshot-local. A second site or publication can
	// have the same IDs and different destinations.
	d.members[routeMemberKey{42, 10}] = routeMember{group: 8, host: "site-two.example", generation: 4, version: 42}
	next, err := d.boardIndex(context.Background())
	if err != nil || next[42][0].Host != "site-two.example" || view[42][0].Host != "shared.example" {
		t.Fatalf("snapshot pollution: %v", err)
	}
	full, err := d.decisions(context.Background())
	if err != nil || full[0].User != 42 || full[0].RelationVersion != 42 {
		t.Fatal("presentation normalization changed receipt identities")
	}
}

func TestScopedRouteAuditIsBoundedAndKeepsOverridesIndependent(t *testing.T) {
	d, a := routeFixture()
	d.nodes[0].host = "ios.example(Uios)"
	a.uaKnown = false
	d.accounts = []routeAccount{a}
	d.insiders = routeFixtureRule("global.example", "")
	reader := &RouteAudit{data: *d, byUser: map[int64]int{42: 0}}
	ctx := context.Background()
	ios, empty := "ios", ""
	got, err := reader.Batch(ctx, []int64{999, 42, 42}, true, &ios)
	if err != nil || len(got) != 4 || got[0].Group != 8 || got[0].RelationVersion != 9 || got[0].User != 42 {
		t.Fatalf("underlying batch: %v %+v", err, got)
	}
	got, err = reader.Batch(ctx, []int64{42}, false, &empty)
	if err != nil || len(got) != 3 || got[0].Source != "insider" {
		t.Fatalf("unexpected real empty UA: %v %+v", err, got)
	}
	got, err = reader.Batch(ctx, []int64{42}, false, nil)
	if err != nil || len(got) != 4 || got[0].Source != "insider" || !got[0].Unknown {
		t.Fatalf("previous flags mutated snapshot: %v %+v", err, got)
	}
	want, err := d.decisions(ctx)
	if err != nil || !slices.Equal(want, got) {
		t.Fatal("batched results diverged")
	}
	if v, err := reader.Batch(ctx, nil, false, nil); err != nil || len(v) != 0 {
		t.Fatal("empty batch expanded")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = reader.Batch(canceled, []int64{42}, false, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("did not stop on cancellation: %v", err)
	}
}

func benchmarkBoardDataset(users, nodes int) *routeDataset {
	d := &routeDataset{now: 100, accounts: make([]routeAccount, users), nodes: make([]routeNode, nodes), members: make(map[routeMemberKey]routeMember, users)}
	for i := range d.nodes {
		key := fmt.Sprintf("trojan-%d", i+1)
		d.nodes[i] = routeNode{key: key, name: key, host: "default.example", address: 10, port: 443, permissions: []int64{5}}
	}
	for i := range d.accounts {
		id := int64(i + 1)
		d.accounts[i] = routeAccount{serverFetchUser: serverFetchUser{ID: id, GroupID: 5}, uaKnown: true}
		d.members[routeMemberKey{id, 10}] = routeMember{group: 1 + id%80, host: "group.example", generation: 1, version: id}
	}
	return d
}

func TestScopedIndexRetainsGroupSizedResults(t *testing.T) {
	d := benchmarkBoardDataset(1600, 30)
	view, err := d.boardIndex(context.Background())
	if err != nil || len(view) != 1600 {
		t.Fatalf("board read: %v, users=%d", err, len(view))
	}
	unique := map[*RouteDecision]bool{}
	for id, rows := range view {
		if len(rows) != 30 || rows[0].Group != 1+id%80 {
			t.Fatalf("wrong mapping for #%d", id)
		}
		unique[&rows[0]] = true
	}
	if len(unique) != 80 {
		t.Fatalf("stored %d lists instead of 80", len(unique))
	}
	d.nodes[0].host = "mobile.example(Uios)"
	d.accounts[0].ua = "ios"
	view, err = d.boardIndex(context.Background())
	if err != nil || len(view[1]) != 30 || len(view[81]) != 29 || len(view[2]) != 29 {
		t.Fatalf("conditional members collapsed across clients: %v", err)
	}
	if &view[2][0] != &view[82][0] {
		t.Fatal("conditional view did not share equal rows")
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.boardIndex(cancelCtx); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored canceled board request")
	}
}

func BenchmarkScopedBoard16000By300(b *testing.B) {
	d := benchmarkBoardDataset(16000, 300)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		view, err := d.boardIndex(context.Background())
		if err != nil || len(view) != 16000 || len(view[16000]) != 300 {
			b.Fatalf("incomplete board %v", err)
		}
	}
}

func TestScopedCatalogCompactsSortedIDsWithoutBridgingGaps(t *testing.T) {
	c := newRouteInventory()
	routes := []RouteDecision{
		{Source: "group", Group: 101, Host: "group.example", Node: "trojan-1"},
		{Source: "default", Host: "group.example", Node: "trojan-2"},
		{Source: "insider", Rule: 3, Host: "group.example", Node: "trojan-3"},
	}
	for id := int64(1); id <= 16000; id++ {
		if id != 125 {
			c.observe(id, routes)
		}
	}
	v := c.entries["group.example"]
	if len(v.sources) != 3 || !slices.Equal(v.spans, []dispatchSpan{{1, 124}, {126, 16000}}) {
		t.Fatalf("incorrect compact inventory: %d sources, %d spans", len(v.sources), len(v.spans))
	}
	if len(c.members[101].IDs) != 15999 || c.members[101].IDs[125] {
		t.Fatal("compaction introduced a missing subscriber")
	}
}
