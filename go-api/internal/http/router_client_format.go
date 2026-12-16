package httpapi

import (
	"errors"
	"net/http"
	"strings"

	usersvc "forest/go-api/internal/user"
)

var errSubscriptionTemplate = errors.New("当前客户端模板与整份订阅替换不兼容，请更换订阅格式")

func writeProfileError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, errSubscriptionTemplate) {
		w.Header().Del("Content-Disposition")
		code = http.StatusUnprocessableEntity
	}
	writeJSON(w, code, map[string]any{"message": err.Error()})
}

// A full replacement must not silently acquire extra nodes from a custom
// template or its external proxy providers. Preserve selectors, rules, DNS
// and ordinary static templates, rejecting incompatible replacements only.
func replacementClashTemplate(template map[string]any) bool {
	if template == nil {
		return false
	}
	for key, value := range template {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "proxies", "proxy", "proxy-providers", "proxy-provider":
			switch items := value.(type) {
			case nil:
			case []any:
				if len(items) > 0 {
					return false
				}
			case map[string]any:
				if len(items) > 0 {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

func replacementSingBoxTemplate(template map[string]any) bool {
	if template == nil {
		return false
	}
	if endpoints := template["endpoints"]; endpoints != nil {
		if list, ok := endpoints.([]any); !ok || len(list) > 0 {
			return false
		}
	}
	for _, value := range asAnySlice(template["outbounds"]) {
		item, _ := value.(map[string]any)
		switch stringValue(item["type"]) {
		case "direct", "dns", "block", "selector", "urltest":
		default:
			return false
		}
	}
	return true
}

func replacementSurgeTemplate(template string) bool {
	proxy, insert := false, false
	for _, raw := range strings.Split(template, "\n") {
		line := strings.ToLower(strings.TrimSpace(raw))
		if strings.HasPrefix(line, "#!include") {
			return false
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			proxy = strings.TrimSpace(line[1:len(line)-1]) == "proxy"
			continue
		}
		if strings.Contains(line, "policy-path") {
			return false
		}
		if !proxy {
			continue
		}
		if strings.TrimSpace(raw) == "$proxies" && !insert {
			insert = true
			continue
		}
		_, kind, _ := strings.Cut(line, "=")
		switch strings.TrimSpace(kind) {
		case "direct", "reject":
		default:
			return false
		}
	}
	return insert
}

// Ordinary clients may omit an unsupported protocol. A whole-subscription
// replacement cannot fall back to an original node or silently return a subset.
func rejectUnavailableSubscription(w http.ResponseWriter, r *http.Request, flag, uuid string, servers []map[string]any) bool {
	active, replace := usersvc.ScopedRouteTrace(r.Context())
	if !active {
		return false
	}
	if !replace {
		return false
	}
	for _, server := range servers {
		if !routeFormatSupports(flag, uuid, server) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "当前客户端格式无法完整显示此订阅，请换用兼容的订阅格式"})
			return true
		}
	}
	return false
}

func routeFormatSupports(flag, uuid string, server map[string]any) bool {
	switch {
	case isSingboxSubscribeFlag(flag):
		_, ok := buildSingBoxOutbound(uuid, server)
		return ok
	case isSurfboardSubscribeFlag(flag):
		_, ok := buildSurfboardProxyLine(uuid, server)
		return ok
	case isSurgeSubscribeFlag(flag):
		_, ok := buildSurgeProxyLine(uuid, server)
		return ok
	case isClashLikeSubscribeFlag(flag):
		_, ok := buildClashStandardProxy(uuid, server)
		return ok
	case isLoonSubscribeFlag(flag):
		return buildLoonPayload(uuid, []map[string]any{server}) != ""
	case isQuantumultXSubscribeFlag(flag):
		return buildQuantumultXPayload(uuid, []map[string]any{server}) != ""
	case isShadowsocksSubscribeFlag(flag):
		kind, node := normalizeSubscribeServer(server)
		return kind == "shadowsocks" && isSIP008ShadowsocksCipher(serverString(node, "cipher"))
	case isSagerNetSubscribeFlag(flag):
		return buildSagerNetPayload(uuid, []map[string]any{server}) != ""
	default:
		return strings.TrimSpace(buildSubscribeURI(uuid, server)) != ""
	}
}
