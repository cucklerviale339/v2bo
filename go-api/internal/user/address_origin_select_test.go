package user

import (
	"encoding/json"
	"testing"
)

func TestAddressRoutesUseTheMatchedOrigin(t *testing.T) {
	a := InvestigationAssignment{RootID: 10, GroupID: 31, OriginHost: "one.invalid", Host: "chosen.invalid", Generation: 3}
	b := InvestigationAssignment{RootID: 20, GroupID: 31, OriginHost: "two.invalid", Host: "chosen.invalid", Generation: 3}
	nodes := []map[string]any{
		{"type": "vmess", "id": int64(1), "host": "one.invalid"},
		{"type": "vmess", "id": int64(2), "host": "two.invalid"},
		{"type": "vmess", "id": int64(3), "host": "one.invalid"},
	}
	selector := &nodeAddressSelector{bindings: map[string]int64{"vmess-1": 9, "vmess-2": 9, "vmess-3": 9}}
	account := serverFetchUser{ID: 1}
	for _, list := range [][]InvestigationAssignment{{a, b}, {b, a}} {
		out := addressRoutes(nodes, selector, nil, list, account, "", 1)
		if len(out) != 3 {
			t.Fatal("lost node")
		}
		for i, root := range []int64{10, 20, 10} {
			if out[i].Root != root || out[i].GroupID != 31 || out[i].Host != a.Host || out[i].Source != "业务分组" {
				t.Fatalf("incorrect assignment for node %d", i)
			}
		}
	}
	sites := []InvestigationAssignment{{OriginHost: "*", GroupID: 62, RootID: 17, Host: "global.invalid"}}
	out := addressRoutes(nodes, selector, nil, sites, account, "", 1)
	if len(out) != 3 || out[0].Root != 17 || out[0].Source != "全站分组" || out[0].GroupID != 62 {
		t.Fatal("global assignment changed")
	}
	a.OrdinaryAddressGroupID = 9
	a.OrdinaryHost = "ordinary.invalid"
	a.OrdinaryRevision = 5
	out = addressRoutes(nodes, selector, nil, []InvestigationAssignment{a, b}, account, "", 1)
	if len(out) != 3 || out[0].Root != 10 || out[0].Host != a.OrdinaryHost || out[1].Root != 20 || out[1].Host != b.Host {
		t.Fatal("scoped assignment")
	}
	item := copyStringAnyMap(nodes[0])
	_, keep := resolveSubscriptionNode(item, selector, nil, []InvestigationAssignment{a, b}, account, "", 1)
	value, ok := item["host"].(InvestigationHost)
	buf, err := json.Marshal(value)
	if !ok || !keep || value.GroupID != 31 || value.Generation != 3 || value.OrdinaryRevision != 5 || err != nil || string(buf) != `"ordinary.invalid"` {
		t.Fatal("subscription serialization changed")
	}
	a.OrdinaryAddressGroupID = 8
	out = addressRoutes(nodes, selector, nil, []InvestigationAssignment{a, b}, account, "", 1)
	if len(out) != 3 || out[0].Root != 0 || out[0].GroupID != 0 || out[0].Host != "one.invalid" {
		t.Fatal("other scope")
	}
	selector.fixedHosts = map[int64]string{9: "fixed.invalid"}
	out = addressRoutes(nodes, selector, nil, []InvestigationAssignment{a, b}, account, "", 1)
	if len(out) != 3 || out[1].Root != 0 || out[1].GroupID != 0 || out[1].Source != "统一入口" {
		t.Fatal("fixed precedence")
	}
}
