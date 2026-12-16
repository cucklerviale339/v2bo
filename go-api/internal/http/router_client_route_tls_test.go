package httpapi

import (
	"strings"
	"testing"

	usersvc "forest/go-api/internal/user"
)

// Record the protocol renderer's existing behavior. Address rewrites may
// change an implicit handshake name. Only an explicitly configured TLS name
// can be held fixed without disclosing a previously selected address.
func TestScopedClashHandshakeFollowsExplicitSettingOrSelectedHost(t *testing.T) {
	for _, kind := range []string{"anytls", "tuic", "hysteria", "hysteria2"} {
		for _, address := range []any{"original.example", usersvc.InvestigationHost{Value: "group.example", GroupID: 3}, usersvc.AddressGroupHost("192.0.2.15")} {
			for _, source := range []string{"implicit", "explicit", "settings"} {
				node := map[string]any{"type": kind, "name": "Node", "host": address, "port": int64(443)}
				host := serverString(node, "host")
				expected := host
				switch source {
				case "explicit":
					expected = "tls.example"
					node["server_name"] = expected
				case "settings":
					expected = "tls.example"
					node["tls_settings"] = map[string]any{"server_name": expected}
				}
				proxy, ok := buildClashStandardProxy("fixture", node)
				if !ok || host == "" || proxy["server"] != host || proxy["sni"] != expected || proxy["skip-cert-verify"] != false {
					t.Fatalf("%s %s: selected endpoint or TLS verification changed", kind, source)
				}
				if host != "original.example" && proxy["sni"] == "original.example" {
					t.Fatal("prior address leaked into handshake")
				}
			}
		}
	}
}

func TestScopedQuantumultTrojanWSExplicitHostWins(t *testing.T) {
	node := map[string]any{"name": "Node", "type": "trojan", "network": "ws", "host": usersvc.AddressGroupHost("192.0.2.15"), "port": int64(443)}
	for i, want := range []string{"192.0.2.15", "tls.example", "ws.example"} {
		switch i {
		case 1:
			node["server_name"] = "tls.example"
		case 2:
			node["network_settings"] = map[string]any{"headers": map[string]any{"Host": "ws.example"}}
		}
		line := buildQuantumultXTrojanLine("fixture", node)
		if !strings.Contains(line, "trojan=192.0.2.15:443,") || !strings.Contains(line, "obfs-host="+want) || !strings.Contains(line, "tls-verification=true") {
			t.Fatalf("unexpected Quantumult X handshake for variant %d", i)
		}
	}
}
