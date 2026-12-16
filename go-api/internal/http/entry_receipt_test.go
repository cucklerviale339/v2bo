package httpapi

import (
	usersvc "forest/go-api/internal/user"
	"net/http/httptest"
	"testing"
)

func TestEntryExactRenderedNode(t *testing.T) {
	one := usersvc.InvestigationHost{Value: "same.example", GroupID: 8, Generation: 4, OriginHost: "first.example", RootID: 3, Node: "vmess-7", AddressID: 1, RelationVersion: 45}
	two := one
	two.Node = "vmess-8"
	two.OriginHost = "next.example"
	nodes := []map[string]any{{"host": one, "port": 443, "name": "First"}, {"host": two, "port": 443, "name": "Second"}}
	for _, tc := range []struct{ name, want string }{{"First", "vmess-7"}, {"Second", "vmess-8"}, {"", ""}, {"unknown", ""}} {
		service := &deliveryUser{}
		w, finish := trackDispatchDelivery(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), service, 12, nodes)
		_, _ = w.Write([]byte(`{"proxies":[{"name":"` + tc.name + `","server":"same.example","port":443}]}`))
		finish()
		var confirmed []string
		for _, e := range service.entries {
			if e.Node != "" {
				confirmed = append(confirmed, e.Node)
			}
		}
		if tc.want == "" && len(confirmed) > 0 || tc.want != "" && (len(confirmed) != 1 || confirmed[0] != tc.want) {
			t.Fatal("ambiguous endpoint", tc.name, confirmed)
		}
	}
}

func TestEntryExtraNodeCannotCreditAnOrdinaryNode(t *testing.T) {
	primary := usersvc.InvestigationHost{Value: "shared.example", GroupID: 7, Generation: 2, OriginHost: "source.example", RootID: 3, Node: "vmess-7", AddressID: 1, RelationVersion: 8}
	for _, tc := range []struct {
		extraName, renderedName string
		want                    bool
	}{
		{"Extra", "Extra", false}, {"Extra", "", false}, {"Extra", "Primary", true}, {"Primary", "Primary", false},
	} {
		nodes := []map[string]any{{"host": primary, "port": 443, "name": "Primary"}, {"host": "shared.example", "port": 443, "name": tc.extraName, "node_address_extra_node": int64(1)}}
		service := &deliveryUser{}
		w, finish := trackDispatchDelivery(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), service, 12, nodes)
		_, _ = w.Write([]byte(`{"proxies":[{"name":"` + tc.renderedName + `","server":"shared.example","port":443}]}`))
		finish()
		if len(service.entries) != 1 || (service.entries[0].Node == primary.Node) != tc.want {
			t.Fatal("ambiguous extra node", tc)
		}
	}
}
