package user

import (
	"context"
	"fmt"
	"testing"
)

func TestEntryPathParserAndDayBoundary(t *testing.T) {
	u := serverFetchUser{ID: 25, PlanID: 3, GroupID: 1, CreatedAt: 100}
	const day = 86400
	cases := []struct {
		expr, ua  string
		age, slot int
		want      string
	}{
		{"a.test(Uclash20-30),else.test", "Clash.Meta", 2, 1, "a.test"},
		{"a.test(Uclash20-24),else.test", "Clash.Meta", 2, 2, "else.test"},
		{"a.test(Uclash),else.test", "Clash.Meta", 2, 1, "a.test"},
		{"a.test(P2-3),else.test", "", 2, 1, "a.test"},
		{"a.test(D1-30),else.test", "", 30, 1, "a.test"},
		{"a.test(D>30),else.test", "", 31, 1, "a.test"},
		{"a.test(D<=30),else.test", "", 30, 1, "a.test"},
		{"a.test(D30),else.test", "", 30, 1, "a.test"},
		{"a.test(D30),else.test", "", 31, 2, "else.test"},
		{"old.test(1-30),young.test(D30),else.test", "", 0, 2, "young.test"},
		{"old.test(1-30),young.test(D<=30),else.test", "", 30, 2, "young.test"},
		{"old.test(1-30),young.test(D30),else.test", "", 31, 1, "old.test"},
		{"old.test(1-24),young.test(D30),else.test", "", 31, 3, "else.test"},
		{"old.test(1-30),app.test(Uclash),young.test(D30),else.test", "Clash", 1, 1, "old.test"},
		{"a.test(20-28),else.test", "", 31, 1, "a.test"},
		{" a.test , , ELSE.test. ", "", 31, 3, "else.test"},
		{"a.test(50-80)", "", 3, 0, ""},
		{"a.test(20-28),a.test(P2-4),else.test", "", 31, 1, "a.test"},
	}
	for _, tc := range cases {
		raw, idx, ok := selectServerHostBranch(tc.expr, u, tc.ua, u.CreatedAt+int64(tc.age)*day)
		if ok != (tc.slot != 0) || idx+1 != tc.slot || NormalizeDispatchHost(raw) != tc.want {
			t.Fatalf("%s at %d: %q %d %t", tc.expr, tc.age, raw, idx, ok)
		}
		defs := NodeEntryPaths("vmess-1", tc.expr)
		if !ok {
			continue
		}
		matched := false
		for _, d := range defs {
			if d.Slot == tc.slot && d.Origin == tc.want {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("planner disagrees with parser for %s: %v", tc.expr, defs)
		}
	}
}

func TestRegistrationDayUsesWholeDaysAndNodeDefault(t *testing.T) {
	const created = int64(1800000000)
	for _, tc := range []struct {
		id, registered, at int64
		want               string
	}{
		{1, created, created, "new.example"},
		{5, created, created + 31*86400 - 1, "new.example"},
		{5, created, created + 31*86400, "range.example"},
		{6, created, created + 31*86400, "node.example"},
		{6, 0, created, "node.example"},
		{6, created + 1, created, "node.example"},
	} {
		u := serverFetchUser{ID: tc.id, CreatedAt: tc.registered}
		got, ok := parseServerHostByCondition("other.example,range.example(1-5),new.example(D30),node.example", u, "", tc.at)
		if !ok || got != tc.want {
			t.Fatalf("%+v got %q", tc, got)
		}
	}
}

func TestEntryPathUsesCurrentMembershipAndNoReverseLookup(t *testing.T) {
	const expr = "first.example(D30),second.example"
	s := &nodeAddressSelector{paths: entryBranches{"vmess-7": {1: {expr, 41}, 2: {expr, 42}}}, bindings: map[string]int64{"vmess-7": 3}, fixedHosts: map[int64]string{}}
	u := serverFetchUser{ID: 17, CreatedAt: 100}
	a := []InvestigationAssignment{
		{UserID: 17, SourceID: 75, OriginHost: "first.example", Host: "wrong.example", GroupID: 77},
		{UserID: 17, SourceID: 41, OriginHost: "evidence.example", Host: "active.example", GroupID: 35},
		{UserID: 17, SourceID: 42, OriginHost: "second.example", Host: "older.example", GroupID: 36},
	}
	check := func(node int64, days int64, config, host string, group int64) {
		t.Helper()
		v := map[string]any{"id": node, "type": "vmess", "host": config}
		_, keep, hit := resolveSubscriptionNodeMatch(v, s, nil, a, u, "", 100+days*86400)
		if !keep || fmt.Sprint(v["host"]) != host || (hit == nil) != (group == 0) || hit != nil && hit.GroupID != group {
			t.Fatalf("node %d day %d: %v hit=%+v", node, days, v, hit)
		}
	}
	check(7, 30, expr, "active.example", 35)
	check(7, 31, expr, "older.example", 36)
	check(8, 30, expr, "first.example", 0)
	check(7, 30, "second.example(D30),first.example", "second.example", 0)
	a[1].GroupID, a[1].Host = 56, "new.example"
	check(7, 1, expr, "new.example", 56)
	a[1].OrdinaryHost, a[1].OrdinaryAddressGroupID = "private-scope.example", 4
	check(7, 30, expr, "first.example", 0)
	a[1].OrdinaryAddressGroupID = 3
	check(7, 30, expr, "private-scope.example", 56)
	s.fixedHosts[3] = "fixed.example"
	check(7, 30, expr, "fixed.example", 0)
	delete(s.fixedHosts, 3)
	a = []InvestigationAssignment{{UserID: 17, OriginHost: "*", Host: "feedback.example", GroupID: 34}}
	check(8, 31, expr, "feedback.example", 34)
	a = []InvestigationAssignment{{UserID: 17, OriginHost: "first.example", Host: "business.example", GroupID: 22, SourceID: 41}}
	s.paths = entryBranches{}
	check(7, 30, expr, "first.example", 0)
	s.paths = nil
	check(7, 30, expr, "business.example", 22)
}

func TestEntryPathMemoAndInventoryKeepSameHostNodesSeparate(t *testing.T) {
	const base = "primary.example"
	s := &nodeAddressSelector{paths: entryBranches{"vmess-7": {1: {base, 61}}}, pathClass: map[string]int{"vmess-7": 1},
		bindings: map[string]int64{"vmess-7": 3, "vmess-8": 3}}
	s.indexEntryBranches()
	nodes := []map[string]any{}
	for _, id := range []int64{7, 8} {
		nodes = append(nodes, map[string]any{"id": id, "type": "vmess", "host": base, "group_id": "[1]"})
	}
	a := []InvestigationAssignment{{UserID: 17, SourceID: 61, OriginHost: base, Host: "group.example", GroupID: 23}}
	routed := addressRoutes(nodes, s, nil, a, serverFetchUser{ID: 17}, "", 55)
	if len(routed) != 2 || !routed[0].ByBranch || routed[0].GroupID != 23 || routed[1].Host != base || routed[1].GroupID != 0 {
		t.Fatal(routed)
	}
	sets, _ := subscriptionNodesByPermission(dispatchNodes{servers: nodes, addresses: s})
	if len(sets[1]) != 2 {
		t.Fatal("unrelated nodes coalesced", sets)
	}
	entries, err := configuredDispatchEntries(context.Background(), nodes, s, nil)
	if err != nil || len(entries) != 1 {
		t.Fatal("base catalog", entries, err)
	}
	expected := map[string]bool{}
	entries[0].AddMemberDestinations(17, a, expected)
	if !expected[base] || !expected["group.example"] || !entries[0].OwnsMembership(a[0]) {
		t.Fatal("member edit lost a direct node", expected)
	}
	if _, ok := entries[0].ForMemberSource(62); ok {
		t.Fatal("unrelated source allowed")
	}
	if e, ok := entries[0].ForMemberSource(61); !ok || !DispatchEntryContains(e, 17) {
		t.Fatal("actual owner excluded")
	}
	catalog := func(servers []map[string]any) map[string]bool {
		entries, err := configuredDispatchEntries(context.Background(), servers, s, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := investigationCatalogForAssignments(entries, a)
		if err != nil {
			t.Fatal(err)
		}
		owned := map[string]bool{}
		for _, e := range out {
			if DispatchEntryContains(e, 17) {
				owned[e.Host] = true
			}
		}
		return owned
	}
	if got := catalog(nodes); !got[base] || !got["group.example"] {
		t.Fatal("ownership masked", got)
	}
	if got := catalog(nodes[1:]); !got[base] || got["group.example"] {
		t.Fatal("wrong group admitted", got)
	}
	if got := catalog(nodes[:1]); got[base] || !got["group.example"] {
		t.Fatal("group lost", got)
	}
}

func TestEntryPathRuleAndExtraPrecedence(t *testing.T) {
	const base = "base.example"
	rule := nodeAddressRule{ID: 33, Host: "direct.example", MatchUserIDs: []string{"2"}}
	s := &nodeAddressSelector{bindings: map[string]int64{"vmess-7": 3}, paths: entryBranches{"vmess-7": {0: {base, 12}, 1: {base, 12}}, rulePath(33): {0: {rule.Host, 18}}}, rules: map[int64][]nodeAddressRule{}}
	a := []InvestigationAssignment{{UserID: 2, SourceID: 12, OriginHost: base, Host: "original.example", GroupID: 1}, {UserID: 2, SourceID: 18, OriginHost: rule.Host, Host: "rule.example", GroupID: 2}}
	check := func(keep, extra bool, host string) {
		t.Helper()
		s.rules[3] = []nodeAddressRule{rule}
		item := map[string]any{"id": int64(7), "type": "vmess", "host": base}
		r, k, _ := resolveSubscriptionNodeMatch(item, s, nil, a, serverFetchUser{ID: 2}, "", 1)
		if (r != nil) != extra || k != keep || keep && fmt.Sprint(item["host"]) != host {
			t.Fatal(item, r, k)
		}
	}
	check(true, false, "rule.example")
	rule.ID++
	check(true, false, "direct.example")
	rule.ID--
	rule.ExtraNodes = []string{"extra"}
	rule.ExtraNodesPosition = "before"
	check(true, true, "original.example")
	rule.ExtraNodesPosition = "replace"
	check(false, true, "")
}
