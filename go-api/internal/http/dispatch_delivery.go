package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"forest/go-api/internal/subscribelink"
	usersvc "forest/go-api/internal/user"
	"gopkg.in/yaml.v3"
)

type dispatchDeliveryRecorder interface {
	RecordInvestigationDelivery(context.Context, int64, []usersvc.InvestigationDelivery, int64) error
	MarkInvestigationDeliveryFailure(context.Context) error
}
type dispatchDeliveryWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	failed bool
}

func (w *dispatchDeliveryWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		w.ResponseWriter.WriteHeader(code)
	}
}
func (w *dispatchDeliveryWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(p)
	if err != nil || n != len(p) {
		w.failed = true
	}
	if w.body.Len()+len(p) <= 16<<20 {
		w.body.Write(p)
	} else {
		w.failed = true
	}
	return n, err
}
func (w *dispatchDeliveryWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func trackDispatchDelivery(w http.ResponseWriter, r *http.Request, service usersvc.Service, userID int64, servers []map[string]any) (http.ResponseWriter, func()) {
	// net/http reports successful body writes for HEAD but sends only headers.
	// Do not treat those writes as receipts or gaps in either delivery model.
	if r.Method == http.MethodHead {
		return w, func() {}
	}
	if active, _ := usersvc.ScopedRouteTrace(r.Context()); active {
		return trackRouteDelivery(w, r, service, userID, servers)
	}
	recorder, ok := service.(dispatchDeliveryRecorder)
	if !ok {
		return w, func() {}
	}
	entries := []usersvc.InvestigationDelivery{}
	seen := map[usersvc.InvestigationDelivery]bool{}
	scopedNodes := map[usersvc.InvestigationDelivery][]deliveryNode{}
	addressOwners := map[deliveryAddress]map[usersvc.InvestigationDelivery]bool{}
	nodeOwners := map[deliveryNode]map[usersvc.InvestigationDelivery]bool{}
	for _, server := range servers {
		// An extra node can share an endpoint with an ordinary one. It competes
		// for attribution but can never receive a group delivery stamp.
		extra := subscribelink.IsExtra(server)
		entry := usersvc.InvestigationDelivery{Host: usersvc.NormalizeDispatchHost(fmt.Sprint(server["host"]))}
		if h, ok := server["host"].(usersvc.InvestigationHost); ok && !extra {
			entry.GroupID = h.GroupID
			entry.Generation = h.Generation
			entry.OrdinaryRevision = h.OrdinaryRevision
			entry.RootID, entry.OriginHost, entry.AddressID, entry.Node, entry.RelationVersion = h.RootID, h.OriginHost, h.AddressID, h.Node, h.RelationVersion
		}
		if entry.Host == "" || entry.Host == "<nil>" {
			continue
		}
		node := deliveryNode{deliveryAddress{entry.Host, firstSubscribePort(server)}, strings.TrimSpace(serverString(server, "name"))}
		if node.port != "" {
			if addressOwners[node.deliveryAddress] == nil {
				addressOwners[node.deliveryAddress] = map[usersvc.InvestigationDelivery]bool{}
			}
			addressOwners[node.deliveryAddress][entry] = true
			if nodeOwners[node] == nil {
				nodeOwners[node] = map[usersvc.InvestigationDelivery]bool{}
			}
			nodeOwners[node][entry] = true
			if entry.OrdinaryRevision > 0 || entry.Node != "" {
				scopedNodes[entry] = append(scopedNodes[entry], node)
			}
		}
		if extra || seen[entry] {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	if len(servers) == 0 {
		return w, func() {}
	}
	writer := &dispatchDeliveryWriter{ResponseWriter: w}
	return writer, func() {
		if recovered := recover(); recovered != nil {
			panic(recovered)
		}
		if writer.failed || writer.status != 200 || writer.body.Len() == 0 {
			return
		}
		hosts, addresses := deliveredEndpoints(writer.body.Bytes())
		actual := []usersvc.InvestigationDelivery{}
		for _, e := range entries {
			if !hosts[e.Host] {
				continue
			}
			if e.OrdinaryRevision > 0 || e.Node != "" {
				confirmed := false
				for _, node := range scopedNodes[e] {
					names := addresses[node.deliveryAddress]
					if len(names) > 0 && (len(addressOwners[node.deliveryAddress]) == 1 ||
						(node.name != "" && node.name != "<nil>" && names[node.name] && len(nodeOwners[node]) == 1)) {
						confirmed = true
						break
					}
				}
				if !confirmed {
					// Preserve host exposure when the response cannot identify
					// a particular group node unambiguously.
					e.OrdinaryRevision = -1
					e.RootID, e.AddressID, e.RelationVersion, e.Node, e.OriginHost = 0, 0, 0, "", ""
				}
			}
			actual = append(actual, e)
		}
		if audit, ok := service.(interface {
			RecordAddressDelivery(context.Context, int64, []string) error
		}); ok && len(hosts) > 0 {
			// DNS servers and unrelated template entries are not subscription nodes.
			list := make([]string, 0, len(hosts))
			for _, s := range servers {
				host := usersvc.NormalizeDispatchHost(serverString(s, "host"))
				if hosts[host] {
					list = append(list, host)
					delete(hosts, host)
				}
			}
			if len(list) > 0 {
				usersvc.ConfirmAddressTrace(r.Context(), renderedRules(r.Context(), servers, addresses))
				sort.Strings(list)
				defer func() {
					auditCtx, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 500*time.Millisecond)
					defer stop()
					if err := audit.RecordAddressDelivery(auditCtx, userID, list); err != nil {
						log.Print("address delivery history write failed")
					}
				}()
			}
		}
		if len(actual) == 0 {
			return
		}
		// Do not inherit a disconnected request's cancellation after its response
		// was successfully written. Bound bookkeeping independently.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		if err := recorder.RecordInvestigationDelivery(ctx, userID, actual, time.Now().Unix()); err != nil {
			_ = recorder.MarkInvestigationDeliveryFailure(ctx)
		}
	}
}

// Read endpoint fields, never substring-search comments, SNI, WS Host or node
// names. Supports JSON/YAML profiles, URI/base64 subscriptions and INI clients.
func deliveredEndpointHosts(body []byte) map[string]bool {
	hosts, _ := deliveredEndpoints(body)
	return hosts
}

type deliveryAddress struct {
	host string
	port string
}

type deliveryNode struct {
	deliveryAddress
	name string
}

func deliveredEndpoints(body []byte) (map[string]bool, map[deliveryAddress]map[string]bool) {
	return parseDeliveredEndpoints(body, false)
}

func parseDeliveredEndpoints(body []byte, routed bool) (map[string]bool, map[deliveryAddress]map[string]bool) {
	hosts := map[string]bool{}
	addresses := map[deliveryAddress]map[string]bool{}
	add := func(host, port, name any) {
		s := strings.TrimSpace(fmt.Sprint(host))
		if s == "" || s == "<nil>" {
			return
		}
		s = usersvc.NormalizeDispatchHost(s)
		hosts[s] = true
		// Port-hopping formats expose the first port either on its own or in a range.
		if ranges, ok := port.([]any); ok && len(ranges) > 0 {
			port = ranges[0]
		}
		p, _, _ := strings.Cut(fmt.Sprint(port), ",")
		p, _, _ = strings.Cut(p, "-")
		p, _, _ = strings.Cut(p, ":")
		p = strings.TrimSpace(p)
		if p == "" || p == "<nil>" {
			return
		}
		addr := deliveryAddress{s, p}
		if addresses[addr] == nil {
			addresses[addr] = map[string]bool{}
		}
		addresses[addr][strings.TrimSpace(fmt.Sprint(name))] = true
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if port, ok := x["port"]; ok {
				if h, ok := x["add"]; ok {
					add(h, port, x["ps"])
				} else if h, ok := x["host"]; ok {
					add(h, port, x["name"])
				}
			}
			if h, ok := x["server"]; ok {
				if port, ok := x["port"]; ok {
					add(h, port, firstNonEmptyString(serverString(x, "name"), serverString(x, "remarks")))
				} else if port, ok := x["server_port"]; ok {
					add(h, port, firstNonEmptyString(serverString(x, "tag"), serverString(x, "remarks")))
				} else if ports, ok := x["server_ports"]; ok {
					add(h, ports, x["tag"])
				}
			}
			if routed {
				return
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	decode := func(s string) []byte {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if b, e := enc.DecodeString(strings.TrimSpace(s)); e == nil {
				return b
			}
		}
		return nil
	}
	var parse func([]byte, int)
	parse = func(b []byte, depth int) {
		if depth > 2 || len(b) == 0 {
			return
		}
		var value any
		if json.Unmarshal(b, &value) == nil || yaml.Unmarshal(b, &value) == nil {
			if routed {
				// Only endpoint records can prove a delivery. A DNS template,
				// health check, nested WS header or profile metadata cannot.
				if profile, ok := value.(map[string]any); ok {
					if depth > 0 && profile["add"] != nil {
						walk(profile) // vmess URI payload
					} else {
						for _, key := range []string{"data", "proxies", "outbounds", "servers"} {
							if nodes, ok := profile[key].([]any); ok {
								walk(nodes)
							}
						}
					}
					return
				}
			} else {
				walk(value)
			}
		}
		text := strings.TrimSpace(string(b))
		if !strings.ContainsAny(text, "\n :{[") {
			if raw := decode(text); len(raw) > 0 {
				parse(raw, depth+1)
			}
		}
		section := ""
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if routed {
				if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
					section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
					continue
				}
				if section != "" && section != "proxy" {
					continue
				}
			}
			if strings.HasPrefix(line, "vmess://") {
				decoded := decode(strings.SplitN(strings.TrimPrefix(line, "vmess://"), "?", 2)[0])
				parse(decoded, depth+1)
				if u, err := url.Parse("vmess://" + string(decoded)); err == nil && u.Hostname() != "" && u.Port() != "" {
					name := u.Fragment
					if _, query, ok := strings.Cut(line, "?"); ok {
						if values, e := url.ParseQuery(query); e == nil && values.Get("remark") != "" {
							name = values.Get("remark")
						}
					}
					add(u.Hostname(), u.Port(), name)
				}
			}
			if strings.HasPrefix(line, "ss://") {
				if node, err := subscribelink.Parse(line); err == nil {
					add(node["host"], node["port"], node["name"])
				}
			}
			if u, err := url.Parse(line); err == nil && u.Hostname() != "" && u.Port() != "" {
				switch u.Scheme {
				case "ss", "vmess", "vless", "trojan", "tuic", "hysteria", "hysteria2", "hy2", "anytls", "juicity", "mieru":
					add(u.Hostname(), u.Port(), u.Fragment)
				}
				continue
			}
			left, right, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			parts := strings.Split(right, ",")
			if len(parts) >= 3 {
				kind := strings.ToLower(strings.TrimSpace(parts[0]))
				switch kind {
				case "ss", "shadowsocks", "vmess", "vless", "trojan", "hysteria2", "anytls":
					add(parts[1], parts[2], left)
				}
			}
			if len(parts) > 0 {
				if host, port, err := net.SplitHostPort(strings.TrimSpace(parts[0])); err == nil {
					name := left
					if routed {
						switch strings.ToLower(strings.TrimSpace(left)) {
						case "shadowsocks", "vmess", "vless", "trojan", "anytls", "hysteria2":
						default:
							continue
						}
						name = ""
						for _, part := range parts[1:] {
							if tag, ok := strings.CutPrefix(strings.TrimSpace(part), "tag="); ok {
								name = tag
								break
							}
						}
					}
					add(host, port, name)
				}
			}
		}
	}
	parse(body, 0)
	return hosts, addresses
}

var _ io.Writer = (*dispatchDeliveryWriter)(nil)
