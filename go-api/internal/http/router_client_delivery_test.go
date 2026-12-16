package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"forest/go-api/internal/config"
	"forest/go-api/internal/subscribelink"
	usersvc "forest/go-api/internal/user"
)

func routeDeliveryNode() usersvc.RouteDecision {
	return usersvc.RouteDecision{User: 42, Node: "trojan-1", Name: "Node", Host: "real.example", Port: 443, Address: 10, Group: 8, Generation: 3, RelationVersion: 5, BindingVersion: 7, Epoch: 2, NodeVersion: 11, InsiderVersion: 19, Source: "group"}
}

func TestScopedReceiptRequiresRenderedEndpointAndUniqueOwner(t *testing.T) {
	r := routeDeliveryNode()
	same := r
	same.Node, same.Name, same.Group = "trojan-2", "Other", 18
	also := same
	also.Node, also.Source, also.Name, also.Group, also.Rule = "extra/insider/7/1", "extra", "Extra", 0, 7
	for _, tc := range []struct {
		body  string
		count int
		node  string
	}{
		{`{"data":[{"host":"real.example","port":443,"name":"Node"}]}`, 1, r.Node},
		{`{"data":[{"host":"real.example","port":8443,"name":"Node"}]}`, 0, ""},
		{`{"data":[{"host":"real.example","port":443,"name":"剩余流量：1 GB"}]}`, 0, ""},
		{`{"dns":{"servers":[{"server":"real.example","server_port":443}]}}`, 0, ""},
		{`{"proxies":[{"type":"trojan","server":"another.example","port":443,"ws":{"host":"real.example","port":443}}]}`, 0, ""},
		{`{"outbounds":[{"server":"real.example","server_port":443,"tag":"Other"}]}`, 1, same.Node},
		{`{"servers":[{"server":"real.example","server_port":443,"remarks":"Extra"}]}`, 1, also.Node},
		{`{"proxies":[{"server":"real.example","port":443}]}`, 1, ""},
		{"proxies:\n - server: real.example\n   name: Node\n   port: 443\n - server: real.example\n   name: Other\n   port: 443\n", 2, r.Node},
		{"[Proxy]\nOther = trojan, real.example, 443, password=example", 1, same.Node},
		{"trojan=real.example:443,password=example,tag=Node", 1, r.Node},
		{"# metadata\n[DNS]\nserver=real.example:443", 0, ""},
		{"trojan://example@real.example:443#Extra", 1, also.Node},
	} {
		_, actual := parseDeliveredEndpoints([]byte(tc.body), true)
		out := matchRouteReceipts([]usersvc.RouteDecision{r, same, also}, actual)
		if len(out) != tc.count {
			t.Fatalf("%q => %+v", tc.body, out)
		}
		if len(out) == 0 {
			continue
		}
		first := out[0]
		if first.Node != tc.node || first.Precise != (tc.node != "") {
			t.Fatalf("%q => %+v", tc.body, out)
		}
		if tc.node == r.Node && (first.Group != 8 || first.RelationVersion != 5 || first.BindingVersion != 7 || first.Epoch != 2 || first.Generation != 3 || first.NodeVersion != 11 || first.InsiderVersion != 19) {
			t.Fatalf("lost versions %+v", first)
		}
		if tc.node == also.Node && (first.Rule != 7 || first.Group != 0 || first.Source != "extra") {
			t.Fatalf("extra received a group %+v", first)
		}
		if tc.node == "" && (first.Source != "unknown" || first.Group != 0 || first.Address != 0 || first.Rule != 0) {
			t.Fatalf("ambiguous credit %+v", first)
		}
	}
	same.Name = r.Name
	_, actual := parseDeliveredEndpoints([]byte("trojan://example@real.example:443#Node"), true)
	if out := matchRouteReceipts([]usersvc.RouteDecision{r, same}, actual); len(out) != 1 || out[0].Precise {
		t.Fatalf("shared name gave precise credit %+v", out)
	}
}

func TestScopedReceiptReadsActualClientFormats(t *testing.T) {
	nodes := []map[string]any{{"type": "vmess", "host": "real.example", "port": int64(443), "name": "Node", "network": "ws", "network_settings": map[string]any{"headers": map[string]any{"Host": "other.example"}}}}
	for name, body := range map[string]string{
		"general":      buildGeneralSubscribePayload("example", nodes),
		"shadowrocket": buildShadowrocketPayload(usersvc.Subscribe{UUID: "example"}, nodes),
		"loon":         buildLoonPayload("example", nodes),
		"quantumult":   buildQuantumultXPayload("example", nodes),
		"sagernet":     buildSagerNetPayload("example", nodes),
	} {
		hosts, actual := parseDeliveredEndpoints([]byte(body), true)
		if !hosts["real.example"] || hosts["other.example"] || len(actual[deliveryAddress{"real.example", "443"}]) == 0 {
			t.Fatalf("%s: %+v %+v", name, hosts, actual)
		}
	}
}

type routeRecorderTest struct {
	entries           []usersvc.RouteReceipt
	failWrite, marked bool
}

func (s *routeRecorderTest) RecordRouteDelivery(ctx context.Context, id int64, entries []usersvc.RouteReceipt) error {
	if id != 42 || ctx.Err() != nil || s.failWrite {
		return errors.New("write failed")
	}
	s.entries = append(s.entries, entries...)
	return nil
}
func (s *routeRecorderTest) MarkRouteDeliveryFailure(ctx context.Context) error {
	s.marked = ctx.Err() == nil
	return ctx.Err()
}

func TestScopedReceiptOnlyAfterSuccessfulFullResponse(t *testing.T) {
	for _, mode := range []string{"ok", "notModified", "empty", "metadata", "failed", "partial", "short", "audit", "missing"} {
		t.Run(mode, func(t *testing.T) {
			var base http.ResponseWriter = httptest.NewRecorder()
			if mode == "partial" {
				base = failBodyWriter{httptest.NewRecorder()}
			}
			ctx, cancel := context.WithCancel(context.Background())
			rec := &routeRecorderTest{failWrite: mode == "audit"}
			w, done := watchRouteDelivery(base, ctx, rec, 42, []usersvc.RouteDecision{routeDeliveryNode()}, mode == "missing", usersvc.ClientSampleSubscription)
			body := []byte(`{"data":[{"host":"real.example","port":443,"name":"Node"}]}`)
			switch mode {
			case "notModified":
				w.WriteHeader(304)
			case "short":
				w.Header().Set("Content-Length", "999")
				_, _ = w.Write(body)
			case "empty":
				w.WriteHeader(200)
			case "failed":
				w.WriteHeader(500)
				_, _ = w.Write(body)
			case "metadata":
				_, _ = w.Write([]byte(`{"data":{"entry_groups":[{"name":"Node"}]}}`))
			default:
				_, _ = w.Write(body)
			}
			cancel()
			done()
			if (mode == "ok") != (len(rec.entries) == 1) {
				t.Fatalf("incorrect receipts %+v", rec)
			}
			if rec.marked != (mode == "audit" || mode == "partial" || mode == "short" || mode == "missing") {
				t.Fatalf("incorrect issue %+v", rec)
			}
		})
	}
}

func TestScopedForestRoutesAndExtrasAreNotRewritten(t *testing.T) {
	extra, err := subscribelink.Parse("trojan://example@extra.example:443#Extra")
	if err != nil {
		t.Fatal(err)
	}
	extra["id"] = int64(-1234)
	original := map[string]any{"type": "trojan", "id": int64(1), "name": "Member", "host": "resolved.example", "port": int64(443)}
	servers := []map[string]any{extra, original}
	ordinary := usersvc.ClientEntryGroup{ID: 4, Code: "regional", Members: []usersvc.ClientEntryGroupMember{{ServerType: "trojan", ServerID: 1}}, IPs: []usersvc.ClientEntryGroupIP{{IP: "old.example"}}}
	all := forestRoutedGroups(servers, []usersvc.ClientEntryGroup{ordinary}, false)
	if len(all) != 2 {
		t.Fatalf("missing presentation group %+v", all)
	}
	members, names := matchForestEntryGroupServers(servers, all[0])
	if len(members) != 1 || len(names) != 1 || names[0] != "Member" {
		t.Fatalf("extra in ordinary group %v", names)
	}
	proxies := forestRoutedProxies("example", members)
	if len(proxies) != 1 || proxies[0].(map[string]any)["server"] != "resolved.example" {
		t.Fatalf("unexpected provider values %+v", proxies)
	}
	only := forestRoutedGroups(servers, []usersvc.ClientEntryGroup{ordinary}, true)
	if len(only) != 1 || only[0].Code != forestExtraCode {
		t.Fatalf("old group exposed %+v", only)
	}
	if _, found := findForestEntryGroup(only, "regional"); found {
		t.Fatal("old provider visible after replacement")
	}
	members, names = matchForestEntryGroupServers(servers, only[0])
	if len(members) != 1 || len(names) != 1 || names[0] != "Extra" {
		t.Fatalf("wrong negative-ID nodes %v", names)
	}
	if !routeFormatSupports("clash", "example", extra) || routeFormatSupports("shadowsocks", "example", extra) {
		t.Fatal("replacement format support does not match actual renderers")
	}
}

func TestScopedExtraAdaptersRespectConfiguredIdentity(t *testing.T) {
	extra, err := subscribelink.Parse("trojan://fixture@extra.example:443#Extra")
	if err != nil {
		t.Fatal(err)
	}
	nodes := []map[string]any{extra}
	qx, err := base64.StdEncoding.DecodeString(buildQuantumultXPayload("subscriber", nodes))
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{string(qx), buildLoonPayload("subscriber", nodes)} {
		if !strings.Contains(body, "fixture") || strings.Contains(body, "subscriber") {
			t.Fatal("extra node used the subscriber's identity")
		}
	}
}

func TestScopedReceiptPreservesUnicodePlusAndIPv6(t *testing.T) {
	r := routeDeliveryNode()
	r.Name, r.Host = "欧洲 + 02", "2001:db8::3"
	neighbor := r
	neighbor.Node, neighbor.Name = "trojan-2", "欧洲   02"
	nodes := []map[string]any{{"type": "trojan", "host": r.Host, "port": r.Port, "name": r.Name, "network": "tcp"}}
	for name, body := range map[string]string{
		"general":      buildGeneralSubscribePayload("example", nodes),
		"shadowrocket": buildShadowrocketPayload(usersvc.Subscribe{UUID: "example"}, nodes),
		"quantumult":   buildQuantumultXPayload("example", nodes),
		"loon":         buildLoonPayload("example", nodes),
	} {
		_, actual := parseDeliveredEndpoints([]byte(body), true)
		got := matchRouteReceipts([]usersvc.RouteDecision{r, neighbor}, actual)
		if len(got) != 1 || !got[0].Precise || got[0].Node != r.Node {
			t.Fatalf("%s: wrong IPv6 or name attribution %+v", name, actual)
		}
	}
}

func TestScopedForestMembersMatchAvailableProviderNodes(t *testing.T) {
	servers := []map[string]any{
		{"type": "trojan", "id": int64(1), "name": "Supported", "host": "one.example", "port": int64(443)},
		{"type": "shadowsocks", "id": int64(2), "name": "Unsupported", "host": "two.example", "port": int64(443), "cipher": "unsupported"},
	}
	g := usersvc.ClientEntryGroup{Members: []usersvc.ClientEntryGroupMember{
		{ServerType: "trojan", ServerID: 1}, {ServerType: "trojan", ServerID: 1}, {ServerType: "shadowsocks", ServerID: 2},
	}}
	runtime, names := matchForestEntryGroupServers(forestRuntimeServers("example", servers), g)
	provider, _ := matchForestEntryGroupServers(servers, g)
	proxies := forestRoutedProxies("example", provider)
	if len(runtime) != 1 || len(proxies) != 1 || len(names) != 1 || names[0] != "Supported" {
		t.Fatalf("inconsistent client presentation %+v", names)
	}
}

func TestScopedReplacementRejectsTemplateNodes(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{PublicDir: filepath.Join(root, "public")}
	dir := filepath.Join(root, "resources", "rules")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	extra, err := subscribelink.Parse("trojan://example@extra.example:443#Additional")
	if err != nil {
		t.Fatal(err)
	}
	servers := []map[string]any{extra}
	for _, tc := range []struct{ name, format, body string }{
		{"concrete", "clash", "proxies:\n - { name: Old, type: trojan, server: old.example, port: 443 }\n"},
		{"provider", "clash", "proxy-providers:\n  legacy: {type: http, url: https://old.example/}\n"},
		{"outbound", "sing", `{"outbounds":[{"type":"trojan","server":"old.example","server_port":443}]}`},
		{"endpoint", "sing", `{"endpoints":[{"type":"wireguard","tag":"old.example"}]}`},
		{"proxy", "surge", "[Proxy]\nOld = trojan, old.example, 443\n$proxies\n"},
		{"external", "surge", "[Proxy]\n$proxies\n[Proxy Group]\nGroup = select, policy-path=https://old.example/\n"},
		{"missing", "surge", "[Proxy]\nDIRECT = direct\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const file = "fixture.template"
			if err := os.WriteFile(filepath.Join(dir, file), []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			build := func(replacement bool) (string, error) {
				switch tc.format {
				case "clash":
					return buildClashStandardProfile(cfg, file, "", "example", servers, replacement)
				case "sing":
					return buildSingBoxProfile(cfg, file, "", "example", servers, replacement)
				default:
					return buildSurgeProfile(cfg, file, "", "", "", usersvc.Subscribe{}, "example", servers, false, replacement)
				}
			}
			if value, err := build(true); !errors.Is(err, errSubscriptionTemplate) || value != "" {
				t.Fatalf("incompatible replacement accepted: %v", err)
			}
			if _, err := build(false); errors.Is(err, errSubscriptionTemplate) {
				t.Fatal("legacy template changed")
			}
		})
	}
}
