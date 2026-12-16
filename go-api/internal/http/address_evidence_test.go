package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

type historyRecorder struct {
	deliveryUser
	hosts []string
}

func (s *historyRecorder) RecordAddressDelivery(_ context.Context, _ int64, hosts []string) error {
	s.hosts = hosts
	return nil
}
func TestAddressHistoryOnlyContainsRenderedSubscriptionNodes(t *testing.T) {
	for _, mode := range []string{"success", "failed", "omitted", "disconnected", "extra"} {
		t.Run(mode, func(t *testing.T) {
			svc := &historyRecorder{}
			var w http.ResponseWriter = httptest.NewRecorder()
			if mode == "disconnected" {
				w = failBodyWriter{w.(*httptest.ResponseRecorder)}
			}
			nodes := []map[string]any{{"host": "entry.example", "port": 443}, {"host": "entry.example", "port": 8443}, {"host": "omitted.example", "port": 443}}
			if mode == "extra" {
				nodes = []map[string]any{{"host": "entry.example", "port": 443, "node_address_extra_node": int64(1)}}
			}
			writer, finish := trackDispatchDelivery(w, httptest.NewRequest("GET", "/", nil), svc, 42, nodes)
			if mode == "failed" {
				writer.WriteHeader(500)
			}
			if mode == "omitted" {
				writer.Write([]byte(`{"dns":{"server":"dns.example","server_port":53}}`))
			} else {
				writer.Write([]byte(`{"outbounds":[{"server":"entry.example","server_port":443}],"dns":{"server":"dns.example","server_port":53}}`))
			}
			finish()
			if mode == "success" || mode == "extra" {
				if !slices.Equal(svc.hosts, []string{"entry.example"}) {
					t.Fatal(svc.hosts)
				}
			} else if len(svc.hosts) != 0 {
				t.Fatal(mode, svc.hosts)
			}
		})
	}
}
