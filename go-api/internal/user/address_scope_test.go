package user

import (
	"fmt"
	"math"
	"slices"
	"testing"
)

func TestEntryScopeRemainders(t *testing.T) {
	rules := []AddressRuleSpec{
		{ID: 1, Host: "one.example", MatchUserIDRanges: []string{"1-20", "40-9223372036854775807"}},
		{ID: 2, Host: "two.example", MatchUserIDs: []string{"4,5", "6", "41"}, MatchUserIDRanges: []string{"15-39"}},
		{ID: 3, Host: "three.example", MatchUserIDs: []string{"1", "5", "17"}, MatchUserIDRanges: []string{"20-21"}},
	}
	moved := []int64{1, 3, 4, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 20, 22, 23, 25, 39, 40, math.MaxInt64}
	result, err := ScopeRemainders(rules, moved)
	if err != nil {
		t.Fatal(err)
	}
	old, next := NewAddressLayout(rules), NewAddressLayout(result)
	for uid := int64(1); uid < 100; uid++ {
		expected := old.Winner(uid).ID
		if slices.Contains(moved, uid) {
			expected = 0
		}
		if next.Winner(uid).ID != expected {
			t.Fatal(uid, expected, next.Winner(uid))
		}
	}
	if next.Winner(math.MaxInt64).ID != 0 || next.Winner(math.MaxInt64-1).ID != 1 {
		t.Fatal("overflow")
	}
	if len(result) == 0 || !slices.Contains(result[0].MatchUserIDRanges, "2-2") {
		t.Fatal("singleton range promoted to exact id")
	}
	override := AddressRuleSpec{ID: 7, Host: "later.example", MatchUserIDs: []string{"2"}}
	if NewAddressLayout(append(result, override)).Winner(2).ID != 7 {
		t.Fatal("future exact lost precedence")
	}
	for _, r := range result {
		for _, id := range moved {
			if r.matchesExplicitUserID(id) || r.matchesUserIDRange(id) {
				t.Fatal("latent selector", r.ID, id)
			}
		}
	}
	if _, err := ScopeRemainders(rules, []int64{0}); err == nil {
		t.Fatal("zero id accepted")
	}
	if _, err := ScopeRemainders([]AddressRuleSpec{{ID: 1, Host: "one", MatchUserIDs: []string{"2"}}}, []int64{3}); err == nil {
		t.Fatal("unowned id accepted")
	}
	if _, err := ScopeRemainders([]AddressRuleSpec{{ID: 1, Host: "one", ExtraNodes: []string{"x"}}}, nil); err == nil {
		t.Fatal("extra nodes accepted")
	}
}

func TestEntryScopePriorityAndFallback(t *testing.T) {
	a := InvestigationAssignment{UserID: 11, GroupID: 32, RootID: 12, OriginHost: "former.example", Host: "current.example", BoundAddresses: ",1,20,", RelationVersion: 7, Generation: 8}
	old := nodeAddressRule{ID: 5, Host: "other.example", MatchUserIDs: []string{"11"}}
	for _, test := range []struct {
		name                               string
		address                            int64
		independent, inside, fixed, global bool
		want                               string
		group                              int64
	}{
		{"member", 1, false, false, false, false, "current.example", 32},
		{"second scope", 20, false, false, false, false, "current.example", 32},
		{"unrelated", 2, false, false, false, false, "other.example", 0},
		{"id suffix", 11, false, false, false, false, "other.example", 0},
		{"disabled", 0, false, false, false, false, "base.example", 0},
		{"independent", 1, true, false, false, false, "base.example", 0},
		{"specific", 1, false, true, false, false, "special.example", 0},
		{"specific with fixed", 1, false, true, true, false, "special.example", 0},
		{"specific overrides feedback", 1, false, true, false, true, "special.example", 0},
		{"specific overrides feedback and fixed", 1, false, true, true, true, "special.example", 0},
		{"specific overrides feedback without binding", 0, false, true, false, true, "special.example", 0},
		{"fixed", 1, false, false, true, false, "fixed.example", 0},
		{"global", 1, false, false, false, true, "global.example", 45},
		{"fixed ahead of global", 1, false, false, true, true, "fixed.example", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := nodeAddressServerKey("v2node", 4)
			sel := &nodeAddressSelector{bindings: map[string]int64{key: test.address}, rules: map[int64][]nodeAddressRule{}, fixedHosts: map[int64]string{}}
			if test.address > 0 {
				sel.rules[test.address] = []nodeAddressRule{old}
			}
			if test.fixed {
				sel.fixedHosts[test.address] = "fixed.example"
			}
			item := map[string]any{"type": "v2node", "id": int64(4), "host": "base.example", "independent_entry": test.independent}
			in := &insiderSelector{}
			if test.inside {
				special := old
				special.Host = "special.example"
				in.rules = []insiderRule{{special}}
			}
			assignment := a
			if test.global {
				assignment.GroupID = 45
				assignment.OriginHost = "*"
				assignment.Host = "global.example"
			}
			_, keep, hit := resolveSubscriptionNodeMatch(item, sel, in, []InvestigationAssignment{assignment}, serverFetchUser{ID: 11}, "", 100)
			if !keep || fmt.Sprint(item["host"]) != test.want {
				t.Fatal(item["host"], keep)
			}
			if test.inside {
				if _, ok := item["host"].(AddressGroupHost); !ok {
					t.Fatal("global override lost its provenance", item["host"])
				}
			}
			if (hit == nil) != (test.group == 0) {
				t.Fatal("routing provenance", hit)
			}
			if hit != nil {
				host := item["host"].(InvestigationHost)
				if host.GroupID != test.group || host.OriginHost != assignment.OriginHost || host.Node != key || host.RelationVersion != 7 || host.Generation != 8 || host.AddressID != test.address {
					t.Fatal("incomplete proof", host)
				}
			}
		})
	}
}
