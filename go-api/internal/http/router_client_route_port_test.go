package httpapi

import (
	"encoding/base64"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestRouteAdaptersUsePrimaryPort(t *testing.T) {
	for _, kind := range []string{"shadowsocks", "trojan", "vmess", "vless", "tuic", "anytls", "v2node"} {
		node := map[string]any{"name": "One", "host": "one.example", "type": kind, "protocol": "vless", "port": "443,8443", "cipher": "aes-128-gcm"}
		proxy, ok := buildClashStandardProxy("example", node)
		if !ok || proxy["port"] != int64(443) {
			t.Errorf("Clash %s first port: %+v", kind, proxy)
		}
		out, ok := buildSingBoxOutbound("example", node)
		if !ok || out["server_port"] != int64(443) {
			t.Errorf("sing-box %s first port: %+v", kind, out)
		}
		if node["port"] != "443,8443" {
			t.Errorf("adapter mutated %s input", kind)
		}
	}
	node := map[string]any{"type": "trojan", "host": "one.example", "name": "One", "port": "bad,0,9443,443"}
	quantumult, err := base64.StdEncoding.DecodeString(buildQuantumultXPayload("example", []map[string]any{node}))
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range []string{
		buildSubscribeURI("example", node),
		buildLoonPayload("example", []map[string]any{node}),
		string(quantumult),
	} {
		if !strings.Contains(result, "9443") || strings.Contains(result, "9443,443") {
			t.Fatalf("non-scalar primary port: %q", result)
		}
	}
	node["port"] = "bad,0,65536"
	if _, ok := buildClashStandardProxy("example", node); ok || buildSubscribeURI("example", node) != "" {
		t.Fatal("invalid port became a client endpoint")
	}
}

func TestRouteAdaptersKeepHysteriaHopping(t *testing.T) {
	const ports = "443,8443-8453"
	for _, node := range []map[string]any{
		{"type": "hysteria", "version": 2, "host": "one.example", "port": ports},
		{"type": "v2node", "protocol": "hy2", "host": "one.example", "port": ports},
		{"type": "v2node", "up_mbps": 5, "host": "one.example", "port": 443, "mport": ports},
	} {
		proxy, ok := buildClashStandardProxy("example", node)
		if !ok || proxy["port"] != int64(443) || proxy["ports"] != ports {
			t.Fatalf("Clash lost hopping ports: %+v", proxy)
		}
		out, ok := buildSingBoxOutbound("example", node)
		ranges, _ := out["server_ports"].([]string)
		if !ok || !slices.Equal(ranges, []string{"443:443", "8443:8453"}) {
			t.Fatalf("sing-box lost first hopping port: %+v", out)
		}
		raw := buildSubscribeURI("example", node)
		if !strings.Contains(raw, "one.example:443/") || !strings.Contains(raw, "mport="+url.QueryEscape(ports)) {
			t.Fatalf("URI lost hopping ports: %q", raw)
		}
	}
}
