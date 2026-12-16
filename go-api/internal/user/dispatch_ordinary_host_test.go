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
