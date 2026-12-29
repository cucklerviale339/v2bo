package user

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"forest/go-api/internal/subscribelink"
)

func routeFixture() (*routeDataset, routeAccount) {
	a := routeAccount{serverFetchUser: serverFetchUser{ID: 42, GroupID: 5, PlanID: 3, CreatedAt: 100}, uaKnown: true}
	d := &routeDataset{now: 100 + 86400*3, versions: routeVersions{epoch: 2, insider: 4, node: 8}, nodes: []routeNode{
		{key: "trojan-1", host: "one.example", name: "A", port: 443, permissions: []int64{5}, address: 10, binding: 30},
		{key: "trojan-2", host: "two.example", name: "B", port: 8443, permissions: []int64{5}, address: 11, binding: 31},
		{key: "trojan-3", host: "unbound.example", name: "C", port: 443, permissions: []int64{5}},
		{key: "v2node-4", host: "independent.example", name: "D", port: 443, independent: true},
		{key: "trojan-5", host: "denied.example", permissions: []int64{6}},
	}, members: map[routeMemberKey]routeMember{
		{42, 10}: {group: 8, version: 9, generation: 10, host: "One.Example."},
		{42, 11}: {group: 18, version: 19, generation: 20, host: "member.example"},
	}}
	return d, a
}

func routeFixtureRule(host, position string) *insiderSelector {
	rule := nodeAddressRule{ID: 7, Host: host, MatchUserIDs: []string{"42"}, ExtraNodeSource: "insider"}
	if position != "" {
		rule.ExtraNodesPosition = position
		rule.ExtraNodes = []string{"trojan://example@extra.example:443#Additional"}
	}
	return &insiderSelector{index: indexDispatchRules([]nodeAddressRule{
		{ID: 1, Host: "range.example", MatchUserIDRanges: []string{"1-100"}}, rule,
		{ID: 9, Host: "later.example", MatchUserIDs: []string{"42"}},
	})}
}

func TestScopedRoutePriorityAndIndependentRestrictions(t *testing.T) {
	d, a := routeFixture()
	got, err := d.decide(a, nil)
	if err != nil || len(got) != 4 {
		t.Fatalf("%v %#v", err, got)
	}
	if r := got[0]; r.Source != "group" || r.Host != "one.example" || r.Group != 8 || r.Address != 10 || r.BindingVersion != 30 || r.RelationVersion != 9 || r.Generation != 10 {
		t.Fatalf("same host lost its owner: %+v", r)
	}
	if got[1].Host != "member.example" || got[1].Group != 18 || got[2].Source != "default" || got[3].Host != "independent.example" {
		t.Fatalf("cross-scope selection: %+v", got)
	}
	d.members[routeMemberKey{42, 10}] = routeMember{version: 51}
	got, err = d.decide(a, nil)
	if err != nil || got[0].Source != "default" || got[0].RelationVersion != 51 || got[1].Group != 18 {
		t.Fatalf("release crossed into another scope: %v %+v", err, got)
	}
	d.insiders = routeFixtureRule("global.example", "")
	d.nodes[0].brokenBinding = true
	d.members[routeMemberKey{42, 11}] = routeMember{group: 2}
	got, err = d.decide(a, nil)
	if err != nil || len(got) != 4 {
		t.Fatalf("global should bypass lower-level faults: %v %+v", err, got)
	}
	for _, r := range got {
		if r.Host != "global.example" || r.Source != "insider" || r.Rule != 7 || r.Group != 0 {
			t.Fatalf("global did not cover authorized nodes: %+v", r)
		}
	}
	a.restricted = true
	got, err = d.decide(a, nil)
	if err != nil || len(got) != 3 {
		t.Fatalf("restriction lost under global rule: %v %+v", err, got)
	}
	d.insiders = nil
	if _, err = d.decide(a, nil); err == nil {
		t.Fatal("broken binding fell back silently")
	}
	d.nodes[0].brokenBinding = false
	if _, err = d.decide(a, nil); err == nil {
		t.Fatal("absent active member target fell back silently")
	}
}

func TestScopedExtrasApplyOnceAndRequireAnAuthorizedNode(t *testing.T) {
	for _, tc := range []struct {
		host, position string
		count          int
		source         string
	}{
		{"", subscribelink.PositionBefore, 5, "group"},
		{"global.example", subscribelink.PositionBefore, 5, "insider"},
		{"", subscribelink.PositionReplace, 1, "extra"},
	} {
		d, a := routeFixture()
		d.insiders = routeFixtureRule(tc.host, tc.position)
		got, err := d.decide(a, nil)
		if err != nil || len(got) != tc.count || got[0].Source != tc.source {
			t.Fatalf("unexpected actions: %v %+v", err, got)
		}
		r := got[len(got)-1]
		if r.Source != "extra" || r.Host != "extra.example" || r.Node != "extra/insider/7/1" || r.Rule != 7 || r.Replacement != (tc.position == subscribelink.PositionReplace) {
			t.Fatalf("extra node lost provenance: %+v", r)
		}
		a.GroupID = 99
		a.restricted = true
		got, err = d.decide(a, nil)
		if err != nil || len(got) != 0 {
			t.Fatalf("extra bypassed authorization: %v %+v", err, got)
		}
	}
}

func TestScopedConditionalHostsAndMissingClient(t *testing.T) {
	d, a := routeFixture()
	d.nodes = d.nodes[:1]
	for _, tc := range []struct {
		expression, ua                   string
		known, assigned, unknown, hidden bool
		host                             string
	}{
		{"mobile.example(Uios)", "", false, false, true, false, ""},
		{"mobile.example(Uios)", "", true, false, false, true, ""},
		{"mobile.example(Uios)", "ios", true, true, false, false, "one.example"},
		{"mobile.example(Uios),base.example", "", false, true, false, false, "one.example"},
		{"mobile.example(Uios),base.example", "", false, false, true, false, ""},
		{"mobile.example(Uios),base.example", "", true, false, false, false, "base.example"},
		{"plan.example(P2-3),mobile.example(Uios),base.example", "", false, false, false, false, "plan.example"},
		{"age.example(D2-3),base.example", "", true, false, false, false, "age.example"},
		{"age.example(D>3)", "", true, true, false, true, ""},
		{"mobile.example(Uios50-55),base.example", "", false, false, false, false, "base.example"},
		{"Same.example(Uios),same.example.", "", false, false, false, false, "same.example"},
		{"same.example(Uios),same.example(U!ios)", "", false, false, false, false, "same.example"},
		{"one.example(Uios),two.example(U!ios)", "", false, true, false, false, "one.example"},
		{"one.example(Uios),two.example(U!ios)", "", false, false, true, false, ""},
		{"ignored.example(Uios|!ios),base.example", "", false, false, false, false, "base.example"},
		{"empty.example(UNoUA),base.example", "", false, false, true, false, ""},
		{"empty.example(UNoUA),base.example", "", true, false, false, false, "empty.example"},
	} {
		d.nodes[0].host = tc.expression
		d.nodes[0].address = 0
		if tc.assigned {
			d.nodes[0].address = 10
		}
		a.ua, a.uaKnown = tc.ua, tc.known
		got, err := d.decide(a, nil)
		if err != nil || (len(got) == 0) != tc.hidden {
			t.Fatalf("%+v => %+v %v", tc, got, err)
		}
		if !tc.hidden && (got[0].Unknown != tc.unknown || got[0].Host != tc.host) {
			t.Fatalf("%+v => %+v", tc, got)
		}
	}
	d.insiders = routeFixtureRule("", subscribelink.PositionReplace)
	d.nodes[0].host = "a.example(Uios)"
	a.uaKnown = false
	got, err := d.decide(a, nil)
	if err != nil || len(got) != 1 || !got[0].Unknown {
		t.Fatalf("uncertain replacement: %v %+v", err, got)
	}
	d.nodes[0].host += ",default.example"
	got, err = d.decide(a, nil)
	if err != nil || len(got) != 1 || got[0].Unknown {
		t.Fatalf("certain replacement: %v %+v", err, got)
	}
}

func TestScopedLegacyEstimatePreservesUnknownClient(t *testing.T) {
	d, a := routeFixture()
	d.nodes = d.nodes[:1]
	d.nodes[0].host = "mobile.example(Uios)"
	d.nodes[0].kind, d.nodes[0].id = "trojan", 1
	d.oldAddresses = &nodeAddressSelector{bindings: map[string]int64{"trojan-1": 10}}
	a.uaKnown = false
	got, err := d.decide(a, nil)
	if err != nil || len(got) != 1 || !got[0].Unknown || got[0].Host != "" {
		t.Fatalf("missing sample mistaken for empty UA: %v %+v", err, got)
	}
	a.uaKnown = true
	got, err = d.decide(a, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("real empty UA default invented: %v %+v", err, got)
	}
	a.uaKnown = false
	d.oldAddresses.rules = map[int64][]nodeAddressRule{10: {{ID: 3, MatchUserIDs: []string{"42"}, Host: "rule.example"}}}
	got, err = d.decide(a, nil)
	if err != nil || len(got) != 1 || got[0].Unknown || got[0].Host != "rule.example" {
		t.Fatalf("legacy direct rule incorrectly depends on UA: %v %+v", err, got)
	}
	d.oldAddresses.rules = nil
	d.nodes[0].host = "mobile.example(Uios),default.example"
	d.oldAssignments = map[int64][]InvestigationAssignment{a.ID: {{GroupID: 31, UserID: a.ID, OriginHost: "*", Host: "global.example"}}}
	got, err = d.decide(a, nil)
	if err != nil || len(got) != 1 || got[0].Unknown || got[0].Host != "global.example" {
		t.Fatalf("global assignment incorrectly depended on UA: %v %+v", err, got)
	}
}

func TestScopedRenderingKeepsTracePrivateAndCacheContentBased(t *testing.T) {
	d, a := routeFixture()
	d.nodes = d.nodes[:1]
	s := &DBService{}
	raw := routeServerRows{"trojan-1": routeServerRow{table: serverFetchTable{serverType: "trojan"}, row: map[string]any{
		"id": int64(1), "name": "A", "port": int64(443), "host": "original.example", "group_id": "[5]", "independent_entry": false,
	}}}
	render := func() (string, RouteDecision) {
		t.Helper()
		ctx := WithAddressTrace(context.Background())
		got, err := d.decide(a, nil)
		if err != nil {
			t.Fatal(err)
		}
		items, err := s.renderDecisions(ctx, d, raw, map[string]int64{}, got)
		if err != nil || len(items) != 1 {
			t.Fatalf("%v %#v", err, items)
		}
		data, err := json.Marshal(items)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"original.example", "GroupID", "entry_assignment", "independent_entry", "relation_version", "node_address_rule_id"} {
			if strings.Contains(string(data), bad) {
				t.Fatalf("private field %s in %s", bad, data)
			}
		}
		r, ok := RouteTraceOf(ctx, items[0])
		if !ok || r.Epoch != 2 || r.NodeVersion != 8 || r.InsiderVersion != 4 {
			t.Fatalf("missing trace %+v", r)
		}
		return fmt.Sprint(items[0]["cache_key"]), r
	}
	key, r := render()
	if r.Group != 8 || r.Port != 443 {
		t.Fatal(r)
	}
	d.members[routeMemberKey{42, 10}] = routeMember{group: 88, version: 11, generation: 14, host: "one.example"}
	key2, r2 := render()
	if key2 != key || r2.Group != 88 {
		t.Fatalf("private move altered public key: %+v", r2)
	}
	feedbackKey := routeMemberKey{42, feedbackScope}
	d.members[feedbackKey] = routeMember{group: 99, version: 15, generation: 16, host: "one.example"}
	if same, r := render(); same != key || r.Source != "feedback" || r.Group != 99 || r.Address != 10 || r.RelationVersion != 15 {
		t.Fatalf("private feedback identity altered public content or trace: %+v", r)
	}
	d.members[feedbackKey] = routeMember{group: 99, version: 15, generation: 17, host: "feedback.example"}
	if changed, r := render(); changed == key || r.Host != "feedback.example" || r.Generation != 17 {
		t.Fatalf("feedback address did not invalidate public content: %+v", r)
	}
	delete(d.members, feedbackKey)
	raw["trojan-1"].row["port"] = int64(9443)
	key3, r3 := render()
	if key3 == key || r3.Port != 9443 {
		t.Fatalf("changed port did not invalidate cache: %+v", r3)
	}
	d.insiders = routeFixtureRule("", subscribelink.PositionReplace)
	_, r4 := render()
	if r4.Source != "extra" || !r4.Replacement {
		t.Fatal(r4)
	}
}

func TestScopedInventoryExcludesHiddenAndExtraAndDeduplicates(t *testing.T) {
	c := newRouteInventory()
	c.observe(42, []RouteDecision{
		{Source: "group", Host: "a.example", Group: 1}, {Source: "group", Host: "a.example", Group: 2},
		{Source: "default", Host: "a.example", Node: "trojan-1"}, {Source: "extra", Host: "extra.example"},
		{Source: "group", Host: "hidden.example", Unknown: true, Group: 4},
	})
	c.observe(43, []RouteDecision{{Source: "insider", Host: "a.example", Rule: 7}})
	c.observe(44, []RouteDecision{{Source: "insider", Host: "private.example", Rule: 8}})
	entries := dispatchOwnershipEntries(c.entries)
	if len(entries) != 1 || len(entries[0].UserIDRanges) != 0 || len(entries[0].UserIDs) != 1 || entries[0].UserIDs[0] != "42" || len(entries[0].Sources) != 3 {
		t.Fatalf("invalid inventory %+v", entries)
	}
	if len(c.members) != 2 || !c.members[1].IDs[42] || !c.members[2].IDs[42] || c.members[1].IDs[43] {
		t.Fatalf("invented membership %+v", c.members)
	}
}
