package user

import (
	"context"
	"testing"
)

func TestInvestigationOrdinaryHostFollowsTheMatchedNodeAddressGroup(t *testing.T) {
	assignments := []InvestigationAssignment{
		{OriginHost: "base.example", Host: "original.example", GroupID: 92, Generation: 7, OrdinaryAddressGroupID: 3, OrdinaryHost: "ordinary.example", RootID: 11, RelationVersion: 4, OrdinaryRevision: 8},
	}
	for _, tc := range []struct {
		binding int64
		in, out string
	}{
		{3, "base.example", "ordinary.example"},
		{4, "base.example", "base.example"},
		{2, "base.example", "base.example"},
		{0, "base.example", "base.example"},
		{3, "other.example", "other.example"},
	} {
		origin := AddressGroupHost(tc.in)
		item := map[string]any{"host": origin, "port": int64(23130), "type": "vmess", "id": int64(12)}
		applyInvestigationAssignment(item, assignments, tc.binding)
		if tc.in == tc.out {
			if item["host"] != origin {
				t.Fatalf("binding %d: node address rule changed: %v", tc.binding, item)
			}
			continue
		}
		want := InvestigationHost{Value: tc.out, GroupID: 92, Generation: 7, RootID: 11, OriginHost: "base.example", RelationVersion: 4, OrdinaryRevision: 8, AddressID: 3, Node: "vmess-12"}
		if item["host"] != want || item["port"] != int64(23130) {
			t.Fatalf("binding %d: got %#v, want host %#v with original port", tc.binding, item, want)
		}
	}
}

func TestInvestigationWithoutOrdinaryEntryKeepsExistingPriority(t *testing.T) {
	for _, origin := range []string{"base.example", "*"} {
		assignment := InvestigationAssignment{OriginHost: origin, Host: "group.example", GroupID: 5, Generation: 3}
		item := map[string]any{"host": AddressGroupHost("base.example")}
		applyInvestigationAssignment(item, []InvestigationAssignment{assignment}, 2)
		want := InvestigationHost{Value: assignment.Host, GroupID: assignment.GroupID, Generation: assignment.Generation, OriginHost: origin, AddressID: 2}
		if item["host"] != want {
			t.Fatalf("origin %q: got %#v, want %#v", origin, item["host"], want)
		}
	}
}

func TestMonitoredDispatchEntriesCombineSharedOrdinaryHostAndKeepOtherBindings(t *testing.T) {
	nodes := dispatchNodes{
		servers: []map[string]any{
			{"id": int64(1), "type": "v2node", "host": "base.example"},
			{"id": int64(2), "type": "v2node", "host": "base.example"},
			{"id": int64(3), "type": "v2node", "host": "base.example"},
		},
		addresses: &nodeAddressSelector{bindings: map[string]int64{"v2node-1": 3, "v2node-2": 4, "v2node-3": 2}},
	}
	assignments := []InvestigationAssignment{
		{OriginHost: "base.example", UserID: 11, Host: "stable.example", GroupID: 92, OrdinaryAddressGroupID: 3, OrdinaryHost: "ordinary.example"},
		{OriginHost: "base.example", UserID: 12, Host: "whitelist.example", GroupID: 474, OrdinaryAddressGroupID: 3, OrdinaryHost: "ordinary.example"},
		{OriginHost: "base.example", UserID: 14, Host: "other.example", GroupID: 5},
	}
	entries, err := monitoredDispatchEntries(context.Background(), nodes, assignments)
	if err != nil {
		t.Fatal(err)
	}
	byHost := map[string]DispatchEntry{}
	for _, entry := range entries {
		byHost[entry.Host] = entry
	}
	for host, ids := range map[string][]int64{
		"ordinary.example": {11, 12},
		"base.example":     {11, 12, 13},
		"other.example":    {14},
	} {
		for _, id := range ids {
			if !DispatchEntryContains(byHost[host], id) {
				t.Errorf("host %s missing recipient %d", host, id)
			}
		}
	}
	if byHost["stable.example"].Host != "" || byHost["whitelist.example"].Host != "" ||
		DispatchEntryContains(byHost["ordinary.example"], 13) || DispatchEntryContains(byHost["base.example"], 14) {
		t.Fatalf("scoped assignment leaked to another user: %+v", byHost)
	}
}

func TestFixedAddressGroupMonitoringPreservesReplacementRules(t *testing.T) {
	nodes := dispatchNodes{
		servers: []map[string]any{
			{"id": int64(1), "type": "v2node", "host": "ordinary.example"},
			{"id": int64(2), "type": "v2node", "host": "otherwise-x5.example"},
		},
		addresses: &nodeAddressSelector{
			bindings:   map[string]int64{"v2node-1": 3, "v2node-2": 2},
			fixedHosts: map[int64]string{2: "fixed.example"},
		},
		insiders: &insiderSelector{rules: []insiderRule{{nodeAddressRule: nodeAddressRule{
			MatchUserIDs:       []string{"11"},
			ExtraNodes:         []string{"example"},
			ExtraNodesPosition: "replace",
		}}}},
	}
	assignments := []InvestigationAssignment{
		{OriginHost: "ordinary.example", UserID: 12, Host: "original.example", GroupID: 92, OrdinaryAddressGroupID: 3, OrdinaryHost: "scoped.example"},
		{OriginHost: "otherwise-x5.example", UserID: 12, Host: "investigation.example", GroupID: 93},
	}
	entries, err := monitoredDispatchEntries(context.Background(), nodes, assignments)
	if err != nil {
		t.Fatal(err)
	}
	byHost := map[string]DispatchEntry{}
	for _, entry := range entries {
		byHost[entry.Host] = entry
	}
	if DispatchEntryContains(byHost["fixed.example"], 11) || !DispatchEntryContains(byHost["fixed.example"], 12) ||
		!DispatchEntryContains(byHost["scoped.example"], 12) || byHost["investigation.example"].Host != "" {
		t.Fatalf("incorrect fixed-address inventory: %v", entries)
	}
}

func TestFixedGroupRespectsInsiderOwnership(t *testing.T) {
	nodes := dispatchNodes{
		servers: []map[string]any{{"id": int64(1), "type": "v2node", "host": "base.example"}},
		addresses: &nodeAddressSelector{
			bindings:   map[string]int64{"v2node-1": 2},
			fixedHosts: map[int64]string{2: "fixed.example"},
			rules: map[int64][]nodeAddressRule{2: {
				{MatchUserIDs: []string{"13", "15"}, ExtraNodes: []string{"example"}, ExtraNodesPosition: "replace"},
			}},
		},
		insiders: &insiderSelector{rules: []insiderRule{
			{nodeAddressRule{ID: 1, MatchUserIDRanges: []string{"10-13"}, Host: "special.example"}},
			{nodeAddressRule{ID: 2, MatchUserIDs: []string{"10"}, ExtraNodes: []string{"example"}, ExtraNodesPosition: "before"}},
			{nodeAddressRule{ID: 3, MatchUserIDs: []string{"11"}, ExtraNodes: []string{"example"}, ExtraNodesPosition: "replace"}},
		}},
	}
	assignments := []InvestigationAssignment{
		{UserID: 12, GroupID: 7, OriginHost: "*", Host: "existing.example"},
		{UserID: 14, GroupID: 8, OriginHost: "base.example", Host: "old.example"},
	}
	entries, err := monitoredDispatchEntries(context.Background(), nodes, assignments)
	if err != nil {
		t.Fatal(err)
	}
	for uid, want := range map[int64]string{10: "", 11: "", 12: "", 13: "", 14: "fixed.example", 15: "", 16: "fixed.example"} {
		var got []string
		for _, e := range entries {
			if DispatchEntryContains(e, uid) {
				got = append(got, e.Host)
			}
		}
		if (want == "" && len(got) != 0) || (want != "" && (len(got) != 1 || got[0] != want)) {
			t.Errorf("user %d: monitored %v, want %q", uid, got, want)
		}
	}
	d := routeDataset{
		nodes:    []routeNode{{kind: "v2node", id: 1, key: "v2node-1", address: 2, host: "base.example", permissions: []int64{1}}},
		insiders: nodes.insiders, oldAddresses: nodes.addresses,
	}
	for _, tc := range []struct {
		id                   int64
		host, source, report string
	}{
		{13, "special.example", "insider", ""},
		{16, "fixed.example", "fixed", "统一入口"},
	} {
		a := serverFetchUser{ID: tc.id, GroupID: 1}
		decisions, err := d.decideLegacy(routeAccount{serverFetchUser: a}, nil)
		if err != nil || len(decisions) != 1 || decisions[0].Host != tc.host || decisions[0].Source != tc.source {
			t.Errorf("legacy decision for user %d: %+v %v", tc.id, decisions, err)
		}
		report := addressRoutes(nodes.servers, nodes.addresses, nodes.insiders, nil, a, "", 1)
		if tc.report == "" && len(report) == 0 {
			continue
		}
		if len(report) != 1 || report[0].Host != tc.host || report[0].Source != tc.report {
			t.Errorf("address report for user %d: %+v", tc.id, report)
		}
	}
}
