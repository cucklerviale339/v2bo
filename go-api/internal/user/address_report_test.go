package user

import "testing"

func TestAddressDistinctAndNodeSwap(t *testing.T) {
	a := []AddressRoute{{Node: "a", Host: "one", Source: "直接下发"}, {Node: "b", Host: "two", Source: "业务分组"}, {Node: "c", Host: "one", Source: "直接下发"}}
	b := append([]AddressRoute(nil), a...)
	b[0].Host, b[1].Host = b[1].Host, b[0].Host
	if nodeSet(a) == nodeSet(b) || addressSet(a) != addressSet(b) {
		t.Fatal("missed node swap")
	}
	out := &AddressReport{Hosts: map[string]*AddressCounts{}}
	countRoutes(out, a)
	if out.Direct != 1 || out.Covered != 1 || out.Hosts["one"].Total != 1 || out.Hosts["one"].Direct != 1 {
		t.Fatal(out)
	}
}
func TestAddressRoutesAppendEachExtraOnlyOnce(t *testing.T) {
	nodes := []map[string]any{
		{"type": "vmess", "id": int64(1), "host": "base.example"},
		{"type": "vmess", "id": int64(2), "host": "base.example"},
		{"type": "vmess", "id": int64(3), "host": "other.example"},
	}
	rule := nodeAddressRule{ID: 5, GroupID: 9, MatchUserIDs: []string{"16"}, ExtraNodes: []string{"trojan://test@extra.example:443#one", "trojan://test@extra.example:8443#two"}}
	for _, mode := range []string{"before", "replace"} {
		rule.ExtraNodesPosition = mode
		sel := &nodeAddressSelector{bindings: map[string]int64{"vmess-1": 9, "vmess-2": 9, "vmess-3": 9}, rules: map[int64][]nodeAddressRule{9: {rule}}}
		routes := addressRoutes(nodes, sel, nil, nil, serverFetchUser{ID: 16}, "", 0)
		extra, ordinary := 0, 0
		for _, r := range routes {
			if r.Source == "额外节点" {
				extra++
			} else {
				ordinary++
			}
		}
		if extra != 2 || mode == "replace" && ordinary != 0 || mode == "before" && ordinary != 3 {
			t.Fatalf("%s: %+v", mode, routes)
		}
	}
}
