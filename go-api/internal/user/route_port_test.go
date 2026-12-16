package user

import (
	"context"
	"testing"
)

func TestRoutePortsMatchProjection(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want int64
	}{
		{int64(443), 443}, {float64(8443), 8443}, {"443,8443", 443},
		{" 0, ,bad,65536, 9443, 443", 9443}, {"0-1, 65535", 65535},
		{"443-449,8443", 443}, {"8000:8099", 8000}, {"1-1", 1},
		{"-1", 0}, {0, 0}, {nil, 0}, {"bad,0,65536,1-65536", 0}, {443.5, 0},
	} {
		node := map[string]any{"type": "trojan", "port": tc.raw}
		if got := routePort(tc.raw); got != tc.want {
			t.Errorf("projected port for %v = %d, want %d", tc.raw, got, tc.want)
		}
		if got := NormalizeRoutePort(node); got != tc.want || tc.want > 0 && node["port"] != tc.want {
			t.Errorf("rendered port for %v = %d (%v), want %d", tc.raw, got, node["port"], tc.want)
		}
	}
}

func TestRouteRandomPortBoundsMatchRenderer(t *testing.T) {
	for _, kind := range []string{"vmess", "trojan", "vless", "shadowsocks", "anytls"} {
		for _, raw := range []string{"60000-65535", " 65535 - 60000 "} {
			lo, hi, ok := RandomServicePortBounds(kind, raw)
			if !ok || lo != 60000 || hi != 65535 {
				t.Fatal(kind, raw, lo, hi, ok)
			}
		}
		for _, raw := range []string{"443", "443,8443", "443-449,8443", "60000:65535", "0-443", "443-65536", "443-xyz"} {
			if _, _, ok := RandomServicePortBounds(kind, raw); ok {
				t.Fatal("non-random port specification", kind, raw)
			}
		}
	}
	for _, kind := range []string{"hysteria", "tuic", "v2node", "other"} {
		if _, _, ok := RandomServicePortBounds(kind, "60000-65535"); ok {
			t.Fatal("a non-random protocol was credited for a range", kind)
		}
	}
}

func TestRoutePortsPreserveRandomRangeAndHopping(t *testing.T) {
	s := &DBService{}
	row := map[string]any{"id": int64(1), "port": "8000-8005"}
	table := serverFetchTable{serverType: "trojan", randomizePort: true}
	node, err := s.normalizeServerWithChecks(context.Background(), table, row, nil, map[string]int64{})
	if err != nil {
		t.Fatal(err)
	}
	port, scalar := node["port"].(int64)
	if !scalar || port < 8000 || port > 8005 || NormalizeRoutePort(node) != port {
		t.Fatalf("random port lost: %+v", node)
	}
	if _, ok := randomPortInRange("0-2"); ok {
		t.Fatal("port zero was eligible for randomization")
	}
	for _, protocol := range []string{"hysteria", "hysteria2", "hy", "hy1", "hy2"} {
		node := map[string]any{"type": "v2node", "protocol": protocol, "port": " 443, 8443-8453 "}
		if NormalizeRoutePort(node) != 443 || node["port"] != "443,8443-8453" || node["mport"] != node["port"] {
			t.Fatalf("hopping ports lost: %+v", node)
		}
	}
}
