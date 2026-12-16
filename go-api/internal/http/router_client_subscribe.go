package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"forest/go-api/internal/config"
	"forest/go-api/internal/nodeapi"
	"forest/go-api/internal/subscribelink"
	usersvc "forest/go-api/internal/user"

	"gopkg.in/yaml.v3"
)

func buildGeneralSubscribePayload(userUUID string, servers []map[string]any) string {
	var builder strings.Builder
	for _, server := range servers {
		builder.WriteString(buildSubscribeURI(userUUID, server))
	}
	return base64.StdEncoding.EncodeToString([]byte(builder.String()))
}

func buildShadowrocketDoHModule(cfg config.Config) string {
	appName := strings.TrimSpace(cfg.AppName)
	if appName == "" {
		appName = "Forest"
	}
	return strings.Join([]string{
		"#!name=" + appName + " DoH Module",
		"#!desc=Private DoH override is disabled.",
		"",
		"[Host]",
		"",
	}, "\n")
}

func buildShadowrocketPayload(subscribe usersvc.Subscribe, servers []map[string]any) string {
	var builder strings.Builder
	builder.WriteString(buildShadowrocketStatusLine(subscribe))
	for _, server := range servers {
		if raw := subscribelink.RawURI(server); raw != "" {
			builder.WriteString(strings.TrimRight(raw, "\r\n"))
			builder.WriteString("\r\n")
			continue
		}
		serverType, normalized := normalizeSubscribeServer(server)
		if serverType == "vmess" {
			builder.WriteString(buildShadowrocketVmessURI(subscribe.UUID, normalized))
			continue
		}
		builder.WriteString(buildSubscribeURI(subscribe.UUID, normalized))
	}
	return base64.StdEncoding.EncodeToString([]byte(builder.String()))
}

func buildShadowrocketStatusLine(subscribe usersvc.Subscribe) string {
	expiredDate := "长期有效"
	if subscribe.ExpiredAt != nil && *subscribe.ExpiredAt > 0 {
		expiredDate = formatSubscribeDate(*subscribe.ExpiredAt)
	}

	return fmt.Sprintf(
		"STATUS=🚀↑:%sGB,↓:%sGB,TOT:%sGB💡Expires:%s\r\n",
		formatShadowrocketTrafficGB(subscribe.U),
		formatShadowrocketTrafficGB(subscribe.D),
		formatShadowrocketTrafficGB(subscribe.TransferEnable),
		expiredDate,
	)
}

func buildShadowrocketVmessURI(userUUID string, server map[string]any) string {
	userinfo := base64.StdEncoding.EncodeToString([]byte(
		"auto:" + userUUID + "@" + formatHost(serverString(server, "host")) + ":" + strconv.FormatInt(serverInt64(server, "port"), 10),
	))

	params := url.Values{}
	params.Set("tfo", "1")
	params.Set("remark", serverString(server, "name"))
	params.Set("alterId", "0")

	if serverBool(server, "tls") {
		params.Set("tls", "1")
		tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
		if serverMapBool(tlsSettings, "allow_insecure", "allowInsecure") {
			params.Set("allowInsecure", "1")
		}
		if peer := firstNonEmptyString(
			stringValue(tlsSettings["server_name"]),
			stringValue(tlsSettings["serverName"]),
		); peer != "" {
			params.Set("peer", peer)
		}
	}

	network := serverString(server, "network")
	settings := firstNonEmptyMap(serverMap(server, "network_settings"), serverMap(server, "networkSettings"))
	switch network {
	case "tcp":
		header := nestedMap(settings, "header")
		if obfs := stringValue(header["type"]); obfs != "" {
			params.Set("obfs", obfs)
		}
		request := nestedMap(header, "request")
		if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
			params.Set("path", stringValue(paths[0]))
		}
		if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
			params.Set("obfsParam", stringValue(hosts[0]))
		}
	case "ws":
		params.Set("obfs", "websocket")
		if path := stringValue(settings["path"]); path != "" {
			params.Set("path", path)
		}
		if host := stringValue(nestedMap(settings, "headers")["Host"]); host != "" {
			params.Set("obfsParam", host)
		}
		if method := stringValue(settings["security"]); method != "" {
			params.Set("method", method)
		}
	case "grpc":
		params.Set("obfs", "grpc")
		if serviceName := stringValue(settings["serviceName"]); serviceName != "" {
			params.Set("path", serviceName)
		}
		if host := firstNonEmptyString(
			stringValue(firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))["server_name"]),
			serverString(server, "host"),
		); host != "" {
			params.Set("host", host)
		}
	}

	return "vmess://" + userinfo + "?" + params.Encode() + "\r\n"
}

func buildSagerNetPayload(userUUID string, servers []map[string]any) string {
	var builder strings.Builder
	for _, server := range servers {
		serverType, normalized := normalizeSubscribeServer(server)
		if serverType == "hysteria" || serverType == "hysteria2" {
			continue
		}
		builder.WriteString(buildSubscribeURI(userUUID, normalized))
	}
	return base64.StdEncoding.EncodeToString([]byte(builder.String()))
}

func buildLoonPayload(userUUID string, servers []map[string]any) string {
	var builder strings.Builder
	for _, server := range servers {
		serverType, normalized := normalizeSubscribeServer(server)
		userUUID := subscribelink.Credential(userUUID, normalized)
		switch serverType {
		case "shadowsocks":
			builder.WriteString(buildLoonShadowsocksLine(userUUID, normalized))
		case "vmess":
			builder.WriteString(buildLoonVmessLine(userUUID, normalized))
		case "vless":
			builder.WriteString(buildLoonVlessLine(userUUID, normalized))
		case "trojan":
			builder.WriteString(buildLoonTrojanLine(userUUID, normalized))
		case "hysteria2":
			builder.WriteString(buildLoonHysteria2Line(userUUID, normalized))
		case "anytls":
			builder.WriteString(buildLoonAnyTLSLine(userUUID, normalized))
		}
	}
	return builder.String()
}

func buildLoonShadowsocksLine(userUUID string, server map[string]any) string {
	parts := []string{
		serverString(server, "name") + "=Shadowsocks",
		serverString(server, "host"),
		subscribePortString(server),
		serverString(server, "cipher"),
		subscribeShadowsocksPassword(userUUID, server),
	}
	if strings.EqualFold(serverString(server, "obfs"), "http") {
		parts = append(parts, "obfs-name="+serverString(server, "obfs"))
		if host := serverString(server, "obfs-host"); host != "" {
			parts = append(parts, "obfs-host="+host)
		}
		if path := serverString(server, "obfs-path"); path != "" {
			parts = append(parts, "obfs-uri="+path)
		}
	}
	parts = append(parts, "fast-open=false", "udp=true")
	return strings.Join(parts, ",") + "\r\n"
}

func buildLoonVmessLine(userUUID string, server map[string]any) string {
	networkSettings := subscribeNetworkSettings(server)
	parts := []string{
		serverString(server, "name") + "=vmess",
		serverString(server, "host"),
		subscribePortString(server),
		firstNonEmptyString(stringValue(networkSettings["security"]), "auto"),
		userUUID,
		"fast-open=false",
		"udp=true",
		"alterId=0",
	}

	switch serverString(server, "network") {
	case "tcp":
		transport := "tcp"
		header := nestedMap(networkSettings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			transport = "http"
			request := nestedMap(header, "request")
			if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
				parts = append(parts, "path="+stringValue(paths[0]))
			}
			if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
				parts = append(parts, "host="+stringValue(hosts[0]))
			}
		}
		parts = append(parts, "transport="+transport)
	case "ws":
		parts = append(parts, "transport=ws")
		if path := stringValue(networkSettings["path"]); path != "" {
			parts = append(parts, "path="+path)
		}
		if host := stringValue(nestedMap(networkSettings, "headers")["Host"]); host != "" {
			parts = append(parts, "host="+host)
		}
	}

	if serverBool(server, "tls") {
		parts = append(parts, "over-tls=true")
		tlsSettings := subscribeTLSSettings(server)
		if serverMapBool(tlsSettings, "allow_insecure", "allowInsecure") {
			parts = append(parts, "skip-cert-verify=true")
		}
		if name := firstNonEmptyString(stringValue(tlsSettings["server_name"]), stringValue(tlsSettings["serverName"])); name != "" {
			parts = append(parts, "tls-name="+name)
		}
	}

	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildLoonVlessLine(userUUID string, server map[string]any) string {
	parts := []string{
		serverString(server, "name") + "=vless",
		serverString(server, "host"),
		subscribePortString(server),
		userUUID,
		"fast-open=false",
		"udp=true",
		"alterId=0",
	}

	networkSettings := subscribeNetworkSettings(server)
	switch serverString(server, "network") {
	case "tcp":
		transport := "tcp"
		header := nestedMap(networkSettings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			transport = "http"
			request := nestedMap(header, "request")
			if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
				parts = append(parts, "path="+stringValue(paths[0]))
			}
			if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
				parts = append(parts, "host="+stringValue(hosts[0]))
			}
		}
		parts = append(parts, "transport="+transport)
	case "ws":
		parts = append(parts, "transport=ws")
		if path := stringValue(networkSettings["path"]); path != "" {
			parts = append(parts, "path="+path)
		}
		if host := stringValue(nestedMap(networkSettings, "headers")["Host"]); host != "" {
			parts = append(parts, "host="+host)
		}
	}

	tls := serverInt64(server, "tls")
	tlsSettings := subscribeTLSSettings(server)
	if tls == 1 {
		parts = append(parts, "over-tls=true")
		if flow := serverString(server, "flow"); flow != "" {
			parts = append(parts, "flow="+flow)
		}
		if serverMapBool(tlsSettings, "allow_insecure") {
			parts = append(parts, "skip-cert-verify=true")
		}
		if name := stringValue(tlsSettings["server_name"]); name != "" {
			parts = append(parts, "tls-name="+name)
		}
	} else if tls == 2 {
		if flow := serverString(server, "flow"); flow != "" {
			parts = append(parts, "flow="+flow)
		}
		if publicKey := stringValue(tlsSettings["public_key"]); publicKey != "" {
			parts = append(parts, "public-key="+publicKey)
		}
		if shortID := stringValue(tlsSettings["short_id"]); shortID != "" {
			parts = append(parts, "short-id="+shortID)
		}
		if sni := stringValue(tlsSettings["server_name"]); sni != "" {
			parts = append(parts, "sni="+sni)
		}
		if serverMapBool(tlsSettings, "allow_insecure") {
			parts = append(parts, "skip-cert-verify=true")
		}
	}

	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildLoonTrojanLine(userUUID string, server map[string]any) string {
	tlsSettings := subscribeTLSSettings(server)
	parts := []string{
		serverString(server, "name") + "=trojan",
		serverString(server, "host"),
		subscribePortString(server),
		userUUID,
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])); sni != "" {
		parts = append(parts, "tls-name="+sni)
	}
	parts = append(parts, "fast-open=false", "udp=true")
	if serverBoolValue(server["allow_insecure"]) || serverMapBool(tlsSettings, "allow_insecure") {
		parts = append(parts, "skip-cert-verify=true")
	}
	if serverString(server, "network") == "ws" {
		networkSettings := subscribeNetworkSettings(server)
		parts = append(parts, "ws=true")
		if path := stringValue(networkSettings["path"]); path != "" {
			parts = append(parts, "ws-path="+path)
		}
		if host := stringValue(nestedMap(networkSettings, "headers")["Host"]); host != "" {
			parts = append(parts, "ws-headers=Host:"+host)
		}
	}
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildLoonHysteria2Line(userUUID string, server map[string]any) string {
	tlsSettings := subscribeTLSSettings(server)
	parts := []string{
		serverString(server, "name") + "=hysteria2",
		serverString(server, "host"),
		firstSubscribePort(server),
		"password=" + userUUID,
		"download-bandwidth=" + strconv.FormatInt(serverInt64(server, "up_mbps"), 10),
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])); sni != "" {
		parts = append(parts, "sni="+sni)
	}
	parts = append(parts, "udp=true")
	if serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure") {
		parts = append(parts, "skip-cert-verify=true")
	}
	if serverString(server, "obfs") != "" && serverString(server, "obfs_password") != "" {
		parts = append(parts, "salamander-password="+serverString(server, "obfs_password"))
	}
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildLoonAnyTLSLine(userUUID string, server map[string]any) string {
	tlsSettings := subscribeTLSSettings(server)
	insecure := serverBoolValue(server["insecure"]) ||
		serverBoolValue(server["allow_insecure"]) ||
		serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
	parts := []string{
		serverString(server, "name") + "=AnyTLS",
		serverString(server, "host"),
		subscribePortString(server),
		userUUID,
		"skip-cert-verify=" + strconv.FormatBool(insecure),
	}
	if sni := firstNonEmptyString(
		serverString(server, "server_name"),
		stringValue(tlsSettings["server_name"]),
		stringValue(tlsSettings["serverName"]),
	); sni != "" {
		parts = append(parts, "sni="+sni)
	}
	parts = append(parts, "udp=true", "block-quic=false")
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildQuantumultXPayload(userUUID string, servers []map[string]any) string {
	var builder strings.Builder
	for _, server := range servers {
		serverType, normalized := normalizeSubscribeServer(server)
		userUUID := subscribelink.Credential(userUUID, normalized)
		switch serverType {
		case "shadowsocks":
			builder.WriteString(buildQuantumultXShadowsocksLine(userUUID, normalized))
		case "vmess":
			builder.WriteString(buildQuantumultXVmessLine(userUUID, normalized))
		case "vless":
			if serverString(normalized, "flow") == "" && serverInt64(normalized, "tls") != 2 {
				builder.WriteString(buildQuantumultXVlessLine(userUUID, normalized))
			}
		case "trojan":
			builder.WriteString(buildQuantumultXTrojanLine(userUUID, normalized))
		case "anytls":
			builder.WriteString(buildQuantumultXAnyTLSLine(userUUID, normalized))
		}
	}
	return base64.StdEncoding.EncodeToString([]byte(builder.String()))
}

func buildQuantumultXShadowsocksLine(userUUID string, server map[string]any) string {
	parts := []string{
		"shadowsocks=" + formatHost(serverString(server, "host")) + ":" + subscribePortString(server),
		"method=" + serverString(server, "cipher"),
		"password=" + subscribeShadowsocksPassword(userUUID, server),
	}
	if strings.EqualFold(serverString(server, "obfs"), "http") {
		parts = append(parts, "obfs=http")
		if host := serverString(server, "obfs-host"); host != "" {
			parts = append(parts, "obfs-host="+host)
		}
		if path := serverString(server, "obfs-path"); path != "" {
			parts = append(parts, "obfs-uri="+path)
		}
	}
	parts = append(parts, "fast-open=false", "udp-relay=true", "tag="+serverString(server, "name"))
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildQuantumultXVmessLine(userUUID string, server map[string]any) string {
	method := "chacha20-poly1305"
	host := ""
	extras := make([]string, 0)
	networkSettings := subscribeNetworkSettings(server)

	if serverString(server, "network") == "tcp" {
		header := nestedMap(networkSettings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			extras = append(extras, "obfs=http")
		}
		request := nestedMap(header, "request")
		if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
			extras = append(extras, "obfs-uri="+stringValue(paths[0]))
		}
		if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
			extras = append(extras, "obfs-host="+stringValue(hosts[0]))
		}
	}

	if serverBool(server, "tls") {
		extras = append(extras, "tls13=true")
		if serverString(server, "network") == "tcp" {
			extras = append(extras, "obfs=over-tls")
		}
		tlsSettings := subscribeTLSSettings(server)
		if serverMapBool(tlsSettings, "allow_insecure", "allowInsecure") {
			extras = append(extras, "tls-verification=false")
		}
		host = firstNonEmptyString(stringValue(tlsSettings["server_name"]), stringValue(tlsSettings["serverName"]))
	}

	if serverString(server, "network") == "ws" {
		if serverBool(server, "tls") {
			extras = append(extras, "obfs=wss")
		} else {
			extras = append(extras, "obfs=ws")
		}
		if path := stringValue(networkSettings["path"]); path != "" {
			extras = append(extras, "obfs-uri="+path)
		}
		if wsHost := stringValue(nestedMap(networkSettings, "headers")["Host"]); wsHost != "" && host == "" {
			host = wsHost
		}
		if security := stringValue(networkSettings["security"]); security != "" && security != "auto" {
			method = security
		}
	}
	if host != "" {
		extras = append(extras, "obfs-host="+host)
	}

	parts := []string{
		"vmess=" + formatHost(serverString(server, "host")) + ":" + subscribePortString(server),
		"method=" + method,
		"password=" + userUUID,
		"fast-open=true",
		"udp-relay=true",
		"tag=" + serverString(server, "name"),
	}
	parts = append(parts, extras...)
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildQuantumultXVlessLine(userUUID string, server map[string]any) string {
	host := ""
	extras := make([]string, 0)
	networkSettings := subscribeNetworkSettings(server)

	if serverString(server, "network") == "tcp" {
		header := nestedMap(networkSettings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			extras = append(extras, "obfs=http")
		}
		request := nestedMap(header, "request")
		if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
			extras = append(extras, "obfs-uri="+stringValue(paths[0]))
		}
		if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
			extras = append(extras, "obfs-host="+stringValue(hosts[0]))
		}
	}

	if serverInt64(server, "tls") == 1 {
		extras = append(extras, "tls13=true")
		if serverString(server, "network") == "tcp" {
			extras = append(extras, "obfs=over-tls")
		}
		tlsSettings := subscribeTLSSettings(server)
		if serverMapBool(tlsSettings, "allow_insecure") {
			extras = append(extras, "tls-verification=false")
		}
		host = stringValue(tlsSettings["server_name"])
	}

	if serverString(server, "network") == "ws" {
		if serverBool(server, "tls") {
			extras = append(extras, "obfs=wss")
		} else {
			extras = append(extras, "obfs=ws")
		}
		if path := stringValue(networkSettings["path"]); path != "" {
			extras = append(extras, "obfs-uri="+path)
		}
		if wsHost := stringValue(nestedMap(networkSettings, "headers")["Host"]); wsHost != "" && host == "" {
			host = wsHost
		}
	}
	if host != "" {
		extras = append(extras, "obfs-host="+host)
	}

	parts := []string{
		"vless=" + formatHost(serverString(server, "host")) + ":" + subscribePortString(server),
		"method=none",
		"password=" + userUUID,
		"fast-open=true",
		"udp-relay=true",
		"tag=" + serverString(server, "name"),
	}
	parts = append(parts, extras...)
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildQuantumultXTrojanLine(userUUID string, server map[string]any) string {
	tlsSettings := subscribeTLSSettings(server)
	host := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"]), serverString(server, "host"))
	parts := []string{
		"trojan=" + formatHost(serverString(server, "host")) + ":" + subscribePortString(server),
		"password=" + userUUID,
		"tls-verification=" + strconv.FormatBool(!(serverBoolValue(server["allow_insecure"]) || serverMapBool(tlsSettings, "allow_insecure"))),
		"fast-open=true",
		"udp-relay=true",
		"tag=" + serverString(server, "name"),
	}
	if serverString(server, "network") == "ws" {
		networkSettings := subscribeNetworkSettings(server)
		parts = append(parts, "obfs=wss")
		if path := stringValue(networkSettings["path"]); path != "" {
			parts = append(parts, "obfs-uri="+path)
		}
		if wsHost := stringValue(nestedMap(networkSettings, "headers")["Host"]); wsHost != "" {
			host = wsHost
		}
		parts = append(parts, "obfs-host="+host)
	} else {
		parts = append(parts, "over-tls=true")
		if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])); sni != "" {
			parts = append(parts, "tls-host="+sni)
		}
	}
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildQuantumultXAnyTLSLine(userUUID string, server map[string]any) string {
	tlsSettings := subscribeTLSSettings(server)
	insecure := serverBoolValue(server["insecure"]) ||
		serverBoolValue(server["allow_insecure"]) ||
		serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
	parts := []string{
		"anytls=" + formatHost(serverString(server, "host")) + ":" + subscribePortString(server),
		"password=" + userUUID,
		"over-tls=true",
	}
	if sni := firstNonEmptyString(
		serverString(server, "server_name"),
		stringValue(tlsSettings["server_name"]),
		stringValue(tlsSettings["serverName"]),
	); sni != "" {
		parts = append(parts, "tls-host="+sni)
	}
	parts = append(parts,
		"tls-verification="+strconv.FormatBool(!insecure),
		"udp-relay=true",
		"tag="+serverString(server, "name"),
	)
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildShadowsocksSIP008Profile(subscribe usersvc.Subscribe, servers []map[string]any) (string, error) {
	bytesUsed := subscribe.U + subscribe.D
	bytesRemaining := subscribe.TransferEnable - bytesUsed
	if bytesRemaining < 0 {
		bytesRemaining = 0
	}

	items := make([]map[string]any, 0)
	for _, server := range servers {
		serverType, normalized := normalizeSubscribeServer(server)
		if serverType != "shadowsocks" || !isSIP008ShadowsocksCipher(serverString(normalized, "cipher")) {
			continue
		}
		items = append(items, map[string]any{
			"id":          serverInt64(normalized, "id"),
			"remarks":     serverString(normalized, "name"),
			"server":      serverString(normalized, "host"),
			"server_port": serverInt64(normalized, "port"),
			"password":    subscribelink.Credential(subscribe.UUID, normalized),
			"method":      serverString(normalized, "cipher"),
		})
	}

	payload := map[string]any{
		"version":         int64(1),
		"bytes_used":      bytesUsed,
		"bytes_remaining": bytesRemaining,
		"servers":         items,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal shadowsocks sip008 profile: %w", err)
	}
	return string(raw), nil
}

func isSIP008ShadowsocksCipher(cipher string) bool {
	switch cipher {
	case "aes-128-gcm", "aes-192-gcm", "aes-256-gcm", "chacha20-ietf-poly1305":
		return true
	default:
		return false
	}
}

func buildClashStandardProfile(cfg config.Config, customFile, defaultFile, userUUID string, servers []map[string]any, replacement bool) (string, error) {
	template, err := loadRuleTemplate(cfg, customFile, defaultFile)
	if err != nil {
		return "", err
	}
	if replacement && !replacementClashTemplate(template) {
		return "", errSubscriptionTemplate
	}

	proxies := make([]any, 0)
	names := make([]string, 0)
	for _, server := range servers {
		proxy, ok := buildClashStandardProxy(userUUID, server)
		if !ok {
			continue
		}
		proxies = append(proxies, proxy)
		names = append(names, stringValue(proxy["name"]))
	}

	template["proxies"] = appendAnySlice(asAnySlice(template["proxies"]), proxies...)
	if err := mergeProxyGroups(template, names); err != nil {
		return "", err
	}

	raw, err := yaml.Marshal(template)
	if err != nil {
		return "", fmt.Errorf("marshal clash profile: %w", err)
	}

	appName := strings.TrimSpace(cfg.AppName)
	if appName == "" {
		appName = "Forest"
	}
	return strings.ReplaceAll(string(raw), "$app_name", appName), nil
}

func loadRuleTemplate(cfg config.Config, customFile, defaultFile string) (map[string]any, error) {
	raw, err := loadRuleTemplateRaw(cfg, customFile, defaultFile)
	if err != nil {
		return nil, err
	}
	template := map[string]any{}
	if err := yaml.Unmarshal(raw, &template); err != nil {
		return nil, fmt.Errorf("decode rule template: %w", err)
	}
	return template, nil
}

func loadRuleTemplateRaw(cfg config.Config, customFile, defaultFile string) ([]byte, error) {
	candidates := make([]string, 0, 4)
	if strings.TrimSpace(customFile) != "" {
		candidates = append(candidates, filepath.Join(cfg.PublicDir, "..", "resources", "rules", customFile))
	}
	if strings.TrimSpace(defaultFile) != "" {
		candidates = append(candidates, filepath.Join(cfg.PublicDir, "..", "resources", "rules", defaultFile))
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		repoRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
		if strings.TrimSpace(customFile) != "" {
			candidates = append(candidates, filepath.Join(repoRoot, "resources", "rules", customFile))
		}
		if strings.TrimSpace(defaultFile) != "" {
			candidates = append(candidates, filepath.Join(repoRoot, "resources", "rules", defaultFile))
		}
	}

	var raw []byte
	var err error
	for _, candidate := range candidates {
		raw, err = os.ReadFile(candidate)
		if err == nil {
			break
		}
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("read rule template: %w", err)
	}
	return raw, nil
}

func buildSurgeProfile(cfg config.Config, customFile, defaultFile, subscribeURL, subscribeDomain string, subscribe usersvc.Subscribe, userUUID string, servers []map[string]any, surfboard, replacement bool) (string, error) {
	raw, err := loadRuleTemplateRaw(cfg, customFile, defaultFile)
	if err != nil {
		return "", err
	}
	if replacement && !replacementSurgeTemplate(string(raw)) {
		return "", errSubscriptionTemplate
	}

	proxies := make([]string, 0, len(servers))
	groupNames := make([]string, 0, len(servers))
	proxyLineBuilder := buildSurgeProxyLine
	if surfboard {
		proxyLineBuilder = buildSurfboardProxyLine
	}
	for _, server := range servers {
		line, ok := proxyLineBuilder(userUUID, server)
		if !ok {
			continue
		}
		proxies = append(proxies, line)
		groupNames = append(groupNames, serverString(normalizeSubscribeServerOnly(server), "name"))
	}

	groupValue := strings.Join(groupNames, ", ")
	if groupValue == "" {
		groupValue = "DIRECT"
	}

	content := string(raw)
	content = strings.ReplaceAll(content, "$subs_link", subscribeURL)
	content = strings.ReplaceAll(content, "$subs_domain", subscribeDomain)
	content = strings.ReplaceAll(content, "$proxies", strings.Join(proxies, ""))
	content = strings.ReplaceAll(content, "$proxy_group", groupValue)
	content = strings.ReplaceAll(content, "$subscribe_info", buildSurgeSubscribeInfo(cfg, subscribe))
	return content, nil
}

func buildSurgeSubscribeInfo(cfg config.Config, subscribe usersvc.Subscribe) string {
	appName := strings.TrimSpace(cfg.AppName)
	if appName == "" {
		appName = "Forest"
	}
	upload := float64(subscribe.U) / (1024 * 1024 * 1024)
	download := float64(subscribe.D) / (1024 * 1024 * 1024)
	total := float64(subscribe.TransferEnable) / (1024 * 1024 * 1024)
	remaining := float64(subscribe.TransferEnable-subscribe.U-subscribe.D) / (1024 * 1024 * 1024)
	if remaining < 0 {
		remaining = 0
	}
	expire := "长期有效"
	if subscribe.ExpiredAt != nil && *subscribe.ExpiredAt > 0 {
		expire = time.Unix(*subscribe.ExpiredAt, 0).Format("2006-01-02 15:04:05")
	}
	return fmt.Sprintf(
		"title=%s订阅信息, content=上传流量：%.2fGB\\n下载流量：%.2fGB\\n剩余流量：%.2fGB\\n套餐流量：%.2fGB\\n到期时间：%s",
		appName,
		upload,
		download,
		remaining,
		total,
		expire,
	)
}

func buildSurgeProxyLine(userUUID string, server map[string]any) (string, bool) {
	serverType, normalized := normalizeSubscribeServer(server)
	userUUID = subscribelink.Credential(userUUID, normalized)
	switch serverType {
	case "shadowsocks":
		return buildSurgeShadowsocksLine(userUUID, normalized), true
	case "vmess":
		if network := serverString(normalized, "network"); network == "grpc" || network == "httpupgrade" || network == "xhttp" || network == "kcp" {
			return "", false
		}
		return buildSurgeVmessLine(userUUID, normalized), true
	case "trojan":
		return buildSurgeTrojanLine(userUUID, normalized), true
	case "hysteria2":
		return buildSurgeHysteria2Line(userUUID, normalized), true
	case "anytls":
		return buildSurgeAnyTLSLine(userUUID, normalized), true
	default:
		return "", false
	}
}

func buildSurfboardProxyLine(userUUID string, server map[string]any) (string, bool) {
	serverType, normalized := normalizeSubscribeServer(server)
	userUUID = subscribelink.Credential(userUUID, normalized)
	if serverType == "anytls" {
		return buildSurfboardAnyTLSLine(userUUID, normalized), true
	}
	return buildSurgeProxyLine(userUUID, normalized)
}

func normalizeSubscribeServerOnly(server map[string]any) map[string]any {
	_, normalized := normalizeSubscribeServer(server)
	return normalized
}

func buildSurgeShadowsocksLine(userUUID string, server map[string]any) string {
	cipher := serverString(server, "cipher")
	password := userUUID
	if strings.Contains(cipher, "2022-blake3") {
		length := 32
		if cipher == "2022-blake3-aes-128-gcm" {
			length = 16
		}
		serverKey := nodeapi.ServerKey(serverInt64(server, "created_at"), length)
		userKey := base64.StdEncoding.EncodeToString([]byte(truncateString(userUUID, length)))
		password = serverKey + ":" + userKey
	}

	parts := []string{
		fmt.Sprintf("%s=ss", serverString(server, "name")),
		serverString(server, "host"),
		strconv.FormatInt(serverInt64(server, "port"), 10),
		"encrypt-method=" + cipher,
		"password=" + password,
	}
	if strings.EqualFold(serverString(server, "obfs"), "http") {
		parts = append(parts, "obfs=http")
		if host := serverString(server, "obfs-host"); host != "" {
			parts = append(parts, "obfs-host="+host)
		}
		if path := serverString(server, "obfs-path"); path != "" {
			parts = append(parts, "obfs-uri="+path)
		}
	} else if strings.EqualFold(serverString(server, "network"), "http") {
		settings := serverMap(server, "network_settings")
		if host := stringValue(settings["Host"]); host != "" {
			parts = append(parts, "obfs=http", "obfs-host="+host)
			if path := firstNonEmptyString(stringValue(settings["path"]), "/"); path != "" {
				parts = append(parts, "obfs-uri="+path)
			}
		}
	}
	parts = append(parts, "fast-open=false", "udp=true")
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildSurgeVmessLine(userUUID string, server map[string]any) string {
	parts := []string{
		fmt.Sprintf("%s=vmess", serverString(server, "name")),
		serverString(server, "host"),
		strconv.FormatInt(serverInt64(server, "port"), 10),
		"username=" + userUUID,
		"vmess-aead=true",
		"tfo=true",
		"udp-relay=true",
	}
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	if serverBool(server, "tls") {
		parts = append(parts, "tls=true")
		parts = append(parts, "skip-cert-verify="+surgeBool(serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")))
		if sni := firstNonEmptyString(stringValue(tlsSettings["server_name"]), stringValue(tlsSettings["serverName"])); sni != "" {
			parts = append(parts, "sni="+sni)
		}
	}
	if serverString(server, "network") == "ws" {
		parts = append(parts, "ws=true")
		settings := firstNonEmptyMap(serverMap(server, "network_settings"), serverMap(server, "networkSettings"))
		if path := stringValue(settings["path"]); path != "" {
			parts = append(parts, "ws-path="+path)
		}
		if host := stringValue(nestedMap(settings, "headers")["Host"]); host != "" {
			parts = append(parts, "ws-headers=Host:"+host)
		}
		if method := stringValue(settings["security"]); method != "" {
			parts = append(parts, "encrypt-method="+method)
		}
	}
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildSurgeTrojanLine(userUUID string, server map[string]any) string {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	parts := []string{
		fmt.Sprintf("%s=trojan", serverString(server, "name")),
		serverString(server, "host"),
		strconv.FormatInt(serverInt64(server, "port"), 10),
		"password=" + userUUID,
		"sni=" + firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		"tfo=true",
		"udp-relay=true",
		"skip-cert-verify=" + surgeBool(serverBoolValue(server["allow_insecure"]) || serverMapBool(tlsSettings, "allow_insecure")),
	}
	if serverString(server, "network") == "ws" {
		settings := serverMap(server, "network_settings")
		parts = append(parts, "ws=true")
		if path := stringValue(settings["path"]); path != "" {
			parts = append(parts, "ws-path="+path)
		}
		if host := stringValue(nestedMap(settings, "headers")["Host"]); host != "" {
			parts = append(parts, "ws-headers=Host:"+host)
		}
	}
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildSurgeHysteria2Line(userUUID string, server map[string]any) string {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	port, ok := clashPrimaryPortString(server)
	if !ok {
		port = strconv.FormatInt(serverInt64(server, "port"), 10)
	}
	parts := []string{
		fmt.Sprintf("%s=hysteria2", serverString(server, "name")),
		serverString(server, "host"),
		port,
		"password=" + userUUID,
		"download-bandwidth=" + strconv.FormatInt(serverInt64(server, "down_mbps"), 10),
		"sni=" + firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		"udp-relay=true",
		"skip-cert-verify=" + surgeBool(serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure")),
	}
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildSurgeAnyTLSLine(userUUID string, server map[string]any) string {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	parts := []string{
		fmt.Sprintf("%s=anytls", serverString(server, "name")),
		serverString(server, "host"),
		strconv.FormatInt(serverInt64(server, "port"), 10),
		"password=" + userUUID,
		"skip-cert-verify=" + surgeBool(serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure")),
		"tfo=true",
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])); sni != "" {
		parts = append(parts, "sni="+sni)
	}
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func buildSurfboardAnyTLSLine(userUUID string, server map[string]any) string {
	tlsSettings := subscribeTLSSettings(server)
	insecure := serverBoolValue(server["insecure"]) ||
		serverBoolValue(server["allow_insecure"]) ||
		serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
	parts := []string{
		fmt.Sprintf("%s=anytls", serverString(server, "name")),
		serverString(server, "host"),
		subscribePortString(server),
		userUUID,
		"skip-cert-verify=" + strconv.FormatBool(insecure),
	}
	if sni := firstNonEmptyString(
		serverString(server, "server_name"),
		stringValue(tlsSettings["server_name"]),
		stringValue(tlsSettings["serverName"]),
	); sni != "" {
		parts = append(parts, "sni="+sni)
	}
	parts = append(parts, "udp-relay=true")
	return strings.Join(filterEmptyStrings(parts), ",") + "\r\n"
}

func surgeBool(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func filterEmptyStrings(values []string) []string {
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			filtered = append(filtered, value)
		}
	}
	return filtered
}

func buildSingBoxProfile(cfg config.Config, customFile, defaultFile, userUUID string, servers []map[string]any, replacement bool) (string, error) {
	raw, err := loadRuleTemplateRaw(cfg, customFile, defaultFile)
	if err != nil {
		return "", err
	}

	template := map[string]any{}
	if err := json.Unmarshal(raw, &template); err != nil {
		return "", fmt.Errorf("decode sing-box profile: %w", err)
	}
	if replacement && !replacementSingBoxTemplate(template) {
		return "", errSubscriptionTemplate
	}

	proxies := make([]map[string]any, 0, len(servers))
	tags := make([]string, 0, len(servers))
	for _, server := range servers {
		proxy, ok := buildSingBoxOutbound(userUUID, server)
		if !ok {
			continue
		}
		proxies = append(proxies, proxy)
		tags = append(tags, stringValue(proxy["tag"]))
	}

	outbounds := asAnySlice(template["outbounds"])
	for _, outboundValue := range outbounds {
		outbound, ok := outboundValue.(map[string]any)
		if !ok || !shouldInjectSingBoxProxyTags(outbound) {
			continue
		}
		current := asAnySlice(outbound["outbounds"])
		for _, tag := range tags {
			if sliceContainsString(current, tag) {
				continue
			}
			current = append(current, tag)
		}
		outbound["outbounds"] = current
	}
	for _, proxy := range proxies {
		outbounds = append(outbounds, proxy)
	}
	template["outbounds"] = outbounds

	rendered, err := json.Marshal(template)
	if err != nil {
		return "", fmt.Errorf("marshal sing-box profile: %w", err)
	}
	return string(rendered), nil
}

func shouldInjectSingBoxProxyTags(outbound map[string]any) bool {
	outboundType := stringValue(outbound["type"])
	tag := stringValue(outbound["tag"])
	return (outboundType == "selector" && tag == "节点选择") ||
		(outboundType == "urltest" && tag == "自动选择") ||
		(outboundType == "selector" && strings.HasPrefix(tag, "#"))
}

func buildSingBoxOutbound(userUUID string, server map[string]any) (map[string]any, bool) {
	serverType, normalized := normalizeSubscribeServer(server)
	userUUID = subscribelink.Credential(userUUID, normalized)
	resolver := singBoxNodeDomainResolver(normalized)
	var proxy map[string]any
	switch serverType {
	case "shadowsocks":
		proxy = buildSingBoxShadowsocksOutbound(userUUID, normalized)
	case "vmess":
		proxy = buildSingBoxVmessOutbound(userUUID, normalized)
	case "vless":
		proxy = buildSingBoxVlessOutbound(userUUID, normalized)
	case "trojan":
		proxy = buildSingBoxTrojanOutbound(userUUID, normalized)
	case "tuic":
		proxy = buildSingBoxTUICOutbound(userUUID, normalized)
	case "hysteria":
		proxy = buildSingBoxHysteriaOutbound(userUUID, normalized)
	case "hysteria2":
		proxy = buildSingBoxHysteria2Outbound(userUUID, normalized)
	case "anytls":
		proxy = buildSingBoxAnyTLSOutbound(userUUID, normalized)
	default:
		return nil, false
	}
	proxy["domain_resolver"] = resolver
	return proxy, true
}

func singBoxNodeDomainResolver(server map[string]any) string {
	return "local"
}

func buildSingBoxShadowsocksOutbound(userUUID string, server map[string]any) map[string]any {
	cipher := serverString(server, "cipher")
	password := userUUID
	if strings.Contains(cipher, "2022-blake3") {
		length := 32
		if cipher == "2022-blake3-aes-128-gcm" {
			length = 16
		}
		serverKey := nodeapi.ServerKey(serverInt64(server, "created_at"), length)
		userKey := base64.StdEncoding.EncodeToString([]byte(truncateString(userUUID, length)))
		password = serverKey + ":" + userKey
	}
	proxy := map[string]any{
		"tag":             serverString(server, "name"),
		"type":            "shadowsocks",
		"server":          serverString(server, "host"),
		"server_port":     serverInt64(server, "port"),
		"method":          cipher,
		"password":        password,
		"domain_resolver": "local",
	}
	if strings.EqualFold(serverString(server, "obfs"), "http") {
		parts := []string{"obfs=http"}
		if host := serverString(server, "obfs-host"); host != "" {
			parts = append(parts, "obfs-host="+host)
		}
		if path := serverString(server, "obfs-path"); path != "" {
			parts = append(parts, "path="+path)
		}
		proxy["plugin"] = "obfs-local"
		proxy["plugin_opts"] = strings.Join(parts, ";")
	}
	return proxy
}

func buildSingBoxVmessOutbound(userUUID string, server map[string]any) map[string]any {
	proxy := map[string]any{
		"tag":             serverString(server, "name"),
		"type":            "vmess",
		"server":          serverString(server, "host"),
		"server_port":     serverInt64(server, "port"),
		"uuid":            userUUID,
		"security":        "auto",
		"alter_id":        int64(0),
		"domain_resolver": "local",
	}
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	if serverBool(server, "tls") {
		tlsConfig := map[string]any{
			"enabled":     true,
			"insecure":    serverMapBool(tlsSettings, "allow_insecure", "allowInsecure"),
			"server_name": firstNonEmptyString(stringValue(tlsSettings["server_name"]), stringValue(tlsSettings["serverName"])),
		}
		if ech := singBoxECHOptions(tlsSettings); len(ech) > 0 {
			tlsConfig["ech"] = ech
		}
		proxy["tls"] = tlsConfig
	}
	if transport := singBoxTransport(server); len(transport) > 0 {
		proxy["transport"] = transport
	}
	return proxy
}

func buildSingBoxVlessOutbound(userUUID string, server map[string]any) map[string]any {
	proxy := map[string]any{
		"tag":             serverString(server, "name"),
		"type":            "vless",
		"server":          serverString(server, "host"),
		"server_port":     serverInt64(server, "port"),
		"uuid":            userUUID,
		"packet_encoding": "xudp",
		"domain_resolver": "local",
	}
	if flow := serverString(server, "flow"); flow != "" {
		proxy["flow"] = flow
	}
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	if serverInt64(server, "tls") != 0 {
		tlsConfig := map[string]any{
			"enabled":     true,
			"insecure":    serverMapBool(tlsSettings, "allow_insecure", "allowInsecure"),
			"server_name": firstNonEmptyString(stringValue(tlsSettings["server_name"]), stringValue(tlsSettings["serverName"])),
			"utls": map[string]any{
				"enabled":     true,
				"fingerprint": firstNonEmptyString(stringValue(tlsSettings["fingerprint"]), "chrome"),
			},
		}
		if serverInt64(server, "tls") == 2 {
			tlsConfig["reality"] = map[string]any{
				"enabled":    true,
				"public_key": stringValue(tlsSettings["public_key"]),
				"short_id":   stringValue(tlsSettings["short_id"]),
			}
		}
		if ech := singBoxECHOptions(tlsSettings); len(ech) > 0 {
			tlsConfig["ech"] = ech
		}
		proxy["tls"] = tlsConfig
	}
	if transport := singBoxTransport(server); len(transport) > 0 {
		proxy["transport"] = transport
	}
	return proxy
}

func buildSingBoxTrojanOutbound(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	tlsConfig := map[string]any{
		"enabled":     true,
		"insecure":    serverBoolValue(server["allow_insecure"]) || serverMapBool(tlsSettings, "allow_insecure"),
		"server_name": firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
	}
	if ech := singBoxECHOptions(tlsSettings); len(ech) > 0 {
		tlsConfig["ech"] = ech
	}

	proxy := map[string]any{
		"tag":             serverString(server, "name"),
		"type":            "trojan",
		"server":          serverString(server, "host"),
		"server_port":     serverInt64(server, "port"),
		"password":        userUUID,
		"tls":             tlsConfig,
		"domain_resolver": "local",
	}
	if transport := singBoxTransport(server); len(transport) > 0 {
		proxy["transport"] = transport
	}
	return proxy
}

func buildSingBoxTUICOutbound(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	uuid := subscribelink.UUID(userUUID, server)
	password := subscribelink.Password(userUUID, server)
	proxy := map[string]any{
		"tag":                serverString(server, "name"),
		"type":               "tuic",
		"server":             serverString(server, "host"),
		"server_port":        serverInt64(server, "port"),
		"uuid":               uuid,
		"password":           password,
		"congestion_control": firstNonEmptyString(serverString(server, "congestion_control"), "cubic"),
		"udp_relay_mode":     firstNonEmptyString(serverString(server, "udp_relay_mode"), "native"),
		"zero_rtt_handshake": serverBoolValue(server["zero_rtt_handshake"]),
		"domain_resolver":    "local",
	}
	proxy["tls"] = map[string]any{
		"enabled":     true,
		"insecure":    serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure"),
		"alpn":        clashALPNList(tlsSettings, true),
		"disable_sni": serverBool(server, "disable_sni"),
		"server_name": firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
	}
	return proxy
}

func buildSingBoxHysteriaOutbound(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	proxy := map[string]any{
		"tag":                   serverString(server, "name"),
		"type":                  "hysteria",
		"server":                serverString(server, "host"),
		"auth_str":              userUUID,
		"up_mbps":               serverInt64(server, "down_mbps"),
		"down_mbps":             serverInt64(server, "up_mbps"),
		"disable_mtu_discovery": true,
		"domain_resolver":       "local",
		"tls": map[string]any{
			"enabled":     true,
			"insecure":    serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure"),
			"server_name": firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		},
	}
	assignSingBoxHysteriaPorts(proxy, server)
	if obfsPassword := serverString(server, "obfs_password"); obfsPassword != "" {
		proxy["obfs"] = obfsPassword
	}
	return proxy
}

func buildSingBoxHysteria2Outbound(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	proxy := map[string]any{
		"tag":             serverString(server, "name"),
		"type":            "hysteria2",
		"server":          serverString(server, "host"),
		"password":        userUUID,
		"domain_resolver": "local",
		"tls": map[string]any{
			"enabled":     true,
			"insecure":    serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure"),
			"server_name": firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		},
	}
	assignSingBoxHysteriaPorts(proxy, server)
	if obfs := serverString(server, "obfs"); obfs != "" {
		proxy["obfs"] = map[string]any{
			"type":     obfs,
			"password": serverString(server, "obfs_password"),
		}
	}
	return proxy
}

func assignSingBoxHysteriaPorts(proxy map[string]any, server map[string]any) {
	rawPort := firstNonEmptyString(serverString(server, "mport"), serverString(server, "port"))
	parts := strings.Split(rawPort, ",")
	if len(parts) == 1 && !strings.Contains(parts[0], "-") {
		if port, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 16); err == nil && port > 0 {
			proxy["server_port"] = int64(port)
		}
		return
	}
	portRanges := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, "-") {
			// A singleton in a hopping list is a range of length one.
			// Omitting it would change the rendered primary port.
			part += "-" + part
		}
		portRanges = append(portRanges, strings.ReplaceAll(part, "-", ":"))
	}
	proxy["server_ports"] = portRanges
}

func buildSingBoxAnyTLSOutbound(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	tlsConfig := map[string]any{
		"enabled":     true,
		"insecure":    serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure"),
		"alpn":        clashALPNList(tlsSettings, false),
		"server_name": firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		"utls": map[string]any{
			"enabled":     true,
			"fingerprint": firstNonEmptyString(stringValue(tlsSettings["fingerprint"]), "chrome"),
		},
	}
	if len(tlsConfig["alpn"].([]string)) == 0 {
		tlsConfig["alpn"] = []string{"h2", "http/1.1"}
	}
	if serverInt64(server, "tls") == 2 {
		tlsConfig["reality"] = map[string]any{
			"enabled":    true,
			"public_key": stringValue(tlsSettings["public_key"]),
			"short_id":   stringValue(tlsSettings["short_id"]),
		}
	}

	proxy := map[string]any{
		"tag":             serverString(server, "name"),
		"type":            "anytls",
		"server":          serverString(server, "host"),
		"server_port":     serverInt64(server, "port"),
		"password":        userUUID,
		"tls":             tlsConfig,
		"domain_resolver": "local",
	}
	if transport := singBoxTransport(server); len(transport) > 0 {
		proxy["transport"] = transport
	}
	return proxy
}

func singBoxTransport(server map[string]any) map[string]any {
	settings := firstNonEmptyMap(serverMap(server, "network_settings"), serverMap(server, "networkSettings"))
	transport := map[string]any{}
	switch serverString(server, "network") {
	case "tcp":
		header := nestedMap(settings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			transport["type"] = "http"
			request := nestedMap(header, "request")
			if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
				transport["host"] = hosts
			}
			if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
				transport["path"] = stringValue(paths[0])
			}
		}
	case "ws":
		transport["type"] = "ws"
		transport["path"] = firstNonEmptyString(stringValue(settings["path"]), "/")
		if host := stringValue(nestedMap(settings, "headers")["Host"]); host != "" {
			transport["headers"] = map[string]any{"Host": []string{host}}
		}
		transport["max_early_data"] = int64(2048)
		transport["early_data_header_name"] = "Sec-WebSocket-Protocol"
	case "grpc":
		transport["type"] = "grpc"
		if serviceName := stringValue(settings["serviceName"]); serviceName != "" {
			transport["service_name"] = serviceName
		}
	case "httpupgrade":
		transport["type"] = "httpupgrade"
		if path := stringValue(settings["path"]); path != "" {
			transport["path"] = path
		}
		if host := stringValue(settings["host"]); host != "" {
			transport["host"] = host
		}
	case "xhttp":
		transport["type"] = "xhttp"
		if path := stringValue(settings["path"]); path != "" {
			transport["path"] = path
		}
		if host := stringValue(settings["host"]); host != "" {
			transport["host"] = host
		}
		if mode := stringValue(settings["mode"]); mode != "" {
			transport["mode"] = mode
		}
	}
	return transport
}

func singBoxECHOptions(settings map[string]any) map[string]any {
	switch strings.TrimSpace(stringValue(settings["ech"])) {
	case "cloudflare":
		return map[string]any{
			"enabled":           true,
			"query_server_name": "cloudflare-ech.com",
		}
	case "custom":
		configs := echConfigValues(settings)
		if len(configs) == 0 {
			return nil
		}
		return map[string]any{
			"enabled": true,
			"config":  configs,
		}
	default:
		return nil
	}
}

func mergeProxyGroups(template map[string]any, proxyNames []string) error {
	groups := asAnySlice(template["proxy-groups"])
	for _, groupValue := range groups {
		group, ok := groupValue.(map[string]any)
		if !ok {
			continue
		}
		merged, hasMatcher, err := resolveProxyGroupMembers(group, proxyNames)
		if err != nil {
			return err
		}
		if !hasMatcher {
			for _, name := range proxyNames {
				if sliceContainsString(merged, name) {
					continue
				}
				merged = append(merged, name)
			}
		}
		group["proxies"] = merged
	}
	template["proxy-groups"] = groups
	return nil
}

func resolveProxyGroupMembers(group map[string]any, proxyNames []string) ([]any, bool, error) {
	existing := asAnySlice(group["proxies"])
	resolved := make([]any, 0, len(existing))
	hasMatcher := false
	groupName := firstNonEmptyString(stringValue(group["name"]), "unnamed")

	for _, value := range existing {
		raw := stringValue(value)
		if raw == "" {
			continue
		}
		matcher, ok, err := compileProxyGroupEntryMatcher(raw)
		if err != nil {
			return nil, false, fmt.Errorf("proxy group %q invalid regex %q: %w", groupName, raw, err)
		}
		if !ok {
			if !sliceContainsString(resolved, raw) {
				resolved = append(resolved, raw)
			}
			continue
		}
		hasMatcher = true
		resolved = appendMatchingProxyNames(resolved, proxyNames, matcher)
	}

	if serverBoolValue(group["include-all"]) || stringValue(group["filter"]) != "" || stringValue(group["exclude-filter"]) != "" {
		includeMatcher, err := compileOptionalProxyGroupMatcher(stringValue(group["filter"]))
		if err != nil {
			return nil, false, fmt.Errorf("proxy group %q invalid filter %q: %w", groupName, stringValue(group["filter"]), err)
		}
		excludeMatcher, err := compileOptionalProxyGroupMatcher(stringValue(group["exclude-filter"]))
		if err != nil {
			return nil, false, fmt.Errorf("proxy group %q invalid exclude-filter %q: %w", groupName, stringValue(group["exclude-filter"]), err)
		}
		hasMatcher = true
		for _, name := range proxyNames {
			if includeMatcher != nil && !includeMatcher.MatchString(name) {
				continue
			}
			if excludeMatcher != nil && excludeMatcher.MatchString(name) {
				continue
			}
			if !sliceContainsString(resolved, name) {
				resolved = append(resolved, name)
			}
		}
	}

	return resolved, hasMatcher, nil
}

func appendMatchingProxyNames(dst []any, proxyNames []string, matcher *regexp.Regexp) []any {
	for _, name := range proxyNames {
		if matcher.MatchString(name) && !sliceContainsString(dst, name) {
			dst = append(dst, name)
		}
	}
	return dst
}

func compileOptionalProxyGroupMatcher(raw string) (*regexp.Regexp, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "/") && strings.HasSuffix(raw, "/") && len(raw) >= 2 {
		raw = strings.TrimSuffix(strings.TrimPrefix(raw, "/"), "/")
	}
	return regexp.Compile(raw)
}

func compileProxyGroupEntryMatcher(raw string) (*regexp.Regexp, bool, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 2 {
		return nil, false, nil
	}
	if strings.HasPrefix(raw, "/") && strings.HasSuffix(raw, "/") {
		pattern := strings.TrimSuffix(strings.TrimPrefix(raw, "/"), "/")
		matcher, err := regexp.Compile(pattern)
		if err != nil {
			return nil, true, err
		}
		return matcher, true, nil
	}
	return nil, false, nil
}

func buildClashStandardProxy(userUUID string, server map[string]any) (map[string]any, bool) {
	serverType, normalized := normalizeSubscribeServer(server)
	userUUID = subscribelink.Credential(userUUID, normalized)
	switch serverType {
	case "shadowsocks":
		cipher := serverString(normalized, "cipher")
		switch cipher {
		case "aes-128-gcm", "aes-192-gcm", "aes-256-gcm", "chacha20-ietf-poly1305":
			return buildClashShadowsocksProxy(userUUID, normalized), true
		default:
			return nil, false
		}
	case "vmess":
		return buildClashVmessProxy(userUUID, normalized), true
	case "vless":
		return buildClashVlessProxy(userUUID, normalized), true
	case "trojan":
		return buildClashTrojanProxy(userUUID, normalized), true
	case "tuic":
		return buildClashTUICProxy(userUUID, normalized), true
	case "hysteria":
		return buildClashHysteriaProxy(userUUID, normalized), true
	case "hysteria2":
		return buildClashHysteria2Proxy(userUUID, normalized), true
	case "anytls":
		return buildClashAnyTLSProxy(userUUID, normalized), true
	default:
		return nil, false
	}
}

func buildClashShadowsocksProxy(userUUID string, server map[string]any) map[string]any {
	proxy := map[string]any{
		"name":     serverString(server, "name"),
		"type":     "ss",
		"server":   serverString(server, "host"),
		"port":     serverInt64(server, "port"),
		"cipher":   serverString(server, "cipher"),
		"password": userUUID,
		"udp":      true,
	}

	if strings.EqualFold(serverString(server, "obfs"), "http") {
		proxy["plugin"] = "obfs"
		opts := map[string]any{"mode": "http"}
		if host := serverString(server, "obfs-host"); host != "" {
			opts["host"] = host
		}
		proxy["plugin-opts"] = opts
	} else if strings.EqualFold(serverString(server, "network"), "http") {
		networkSettings := serverMap(server, "network_settings")
		if host := stringValue(networkSettings["Host"]); host != "" {
			proxy["plugin"] = "obfs"
			proxy["plugin-opts"] = map[string]any{
				"mode": "http",
				"host": host,
			}
		}
	}

	return proxy
}

func buildClashVmessProxy(userUUID string, server map[string]any) map[string]any {
	proxy := map[string]any{
		"name":    serverString(server, "name"),
		"type":    "vmess",
		"server":  serverString(server, "host"),
		"port":    serverInt64(server, "port"),
		"uuid":    userUUID,
		"alterId": int64(0),
		"cipher":  "auto",
		"udp":     true,
	}

	if serverBool(server, "tls") {
		proxy["tls"] = true
		tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
		proxy["skip-cert-verify"] = serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
		proxy["servername"] = firstNonEmptyString(
			stringValue(tlsSettings["server_name"]),
			stringValue(tlsSettings["serverName"]),
		)
		if echOpts := clashECHOptions(tlsSettings); len(echOpts) > 0 {
			proxy["ech-opts"] = echOpts
		}
	}

	network := serverString(server, "network")
	networkSettings := firstNonEmptyMap(serverMap(server, "network_settings"), serverMap(server, "networkSettings"))
	switch network {
	case "tcp":
		header := nestedMap(networkSettings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			proxy["network"] = "http"
			request := nestedMap(header, "request")
			if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
				proxy["http-opts"] = map[string]any{
					"headers": map[string]any{
						"Host": hosts,
					},
				}
			}
			if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
				httpOpts := mapFromAny(proxy["http-opts"])
				httpOpts["path"] = paths
				proxy["http-opts"] = httpOpts
			}
		}
	case "ws":
		proxy["network"] = "ws"
		wsOpts := map[string]any{}
		if path := stringValue(networkSettings["path"]); path != "" {
			wsOpts["path"] = path
		}
		if host := stringValue(nestedMap(networkSettings, "headers")["Host"]); host != "" {
			wsOpts["headers"] = map[string]any{"Host": host}
		}
		if len(wsOpts) > 0 {
			proxy["ws-opts"] = wsOpts
		}
		if security := stringValue(networkSettings["security"]); security != "" {
			proxy["cipher"] = security
		}
	case "grpc":
		proxy["network"] = "grpc"
		if serviceName := stringValue(networkSettings["serviceName"]); serviceName != "" {
			proxy["grpc-opts"] = map[string]any{"grpc-service-name": serviceName}
		}
	}

	return proxy
}

func buildClashTrojanProxy(userUUID string, server map[string]any) map[string]any {
	proxy := map[string]any{
		"name":     serverString(server, "name"),
		"type":     "trojan",
		"server":   serverString(server, "host"),
		"port":     serverInt64(server, "port"),
		"password": userUUID,
		"udp":      true,
	}

	network := serverString(server, "network")
	networkSettings := serverMap(server, "network_settings")
	if network == "grpc" || network == "ws" {
		proxy["network"] = network
		if network == "grpc" {
			if serviceName := stringValue(networkSettings["serviceName"]); serviceName != "" {
				proxy["grpc-opts"] = map[string]any{"grpc-service-name": serviceName}
			}
		}
		if network == "ws" {
			wsOpts := map[string]any{}
			if path := stringValue(networkSettings["path"]); path != "" {
				wsOpts["path"] = path
			}
			if host := stringValue(nestedMap(networkSettings, "headers")["Host"]); host != "" {
				wsOpts["headers"] = map[string]any{"Host": host}
			}
			if len(wsOpts) > 0 {
				proxy["ws-opts"] = wsOpts
			}
		}
	}

	tlsSettings := serverMap(server, "tls_settings")
	proxy["sni"] = firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"]))
	proxy["skip-cert-verify"] = serverBoolValue(server["allow_insecure"]) || serverMapBool(tlsSettings, "allow_insecure")
	if echOpts := clashECHOptions(tlsSettings); len(echOpts) > 0 {
		proxy["ech-opts"] = echOpts
	}
	return proxy
}

func buildClashVlessProxy(userUUID string, server map[string]any) map[string]any {
	proxy := map[string]any{
		"name":   serverString(server, "name"),
		"type":   "vless",
		"server": serverString(server, "host"),
		"port":   serverInt64(server, "port"),
		"uuid":   userUUID,
		"udp":    true,
	}

	if flow := serverString(server, "flow"); flow != "" {
		proxy["flow"] = flow
	}

	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	if clientFingerprint := firstNonEmptyString(stringValue(tlsSettings["fingerprint"]), "chrome"); clientFingerprint != "" {
		proxy["client-fingerprint"] = clientFingerprint
	}

	encryption := buildClashVlessEncryption(server)
	if encryption != "" {
		proxy["encryption"] = encryption
	}

	if serverInt64(server, "tls") != 0 {
		proxy["tls"] = true
		proxy["servername"] = firstNonEmptyString(
			stringValue(tlsSettings["server_name"]),
			stringValue(tlsSettings["serverName"]),
			serverString(server, "host"),
		)
		proxy["skip-cert-verify"] = serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
		if alpn := clashALPNList(tlsSettings, false); len(alpn) > 0 {
			proxy["alpn"] = alpn
		}
		if serverInt64(server, "tls") == 2 {
			realityOpts := map[string]any{}
			if publicKey := stringValue(tlsSettings["public_key"]); publicKey != "" {
				realityOpts["public-key"] = publicKey
			}
			if shortID := stringValue(tlsSettings["short_id"]); shortID != "" {
				realityOpts["short-id"] = shortID
			}
			if len(realityOpts) > 0 {
				proxy["reality-opts"] = realityOpts
			}
		}
		if echOpts := clashECHOptions(tlsSettings); len(echOpts) > 0 {
			proxy["ech-opts"] = echOpts
		}
	}

	applyClashStreamOptions(proxy, server, true)
	return proxy
}

func buildClashTUICProxy(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	uuid := subscribelink.UUID(userUUID, server)
	password := subscribelink.Password(userUUID, server)
	proxy := map[string]any{
		"name":     serverString(server, "name"),
		"type":     "tuic",
		"server":   serverString(server, "host"),
		"port":     serverInt64(server, "port"),
		"uuid":     uuid,
		"password": password,
	}

	if token := serverString(server, "token"); token != "" {
		proxy["token"] = token
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"]), serverString(server, "host")); sni != "" {
		proxy["sni"] = sni
	}
	if alpn := clashALPNList(tlsSettings, true); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if congestion := serverString(server, "congestion_control"); congestion != "" {
		proxy["congestion-controller"] = congestion
	}
	if relayMode := firstNonEmptyString(serverString(server, "udp_relay_mode"), "native"); relayMode != "" {
		proxy["udp-relay-mode"] = relayMode
	}
	if serverBool(server, "disable_sni") {
		proxy["disable-sni"] = true
	}
	if serverBoolValue(server["zero_rtt_handshake"]) || serverBool(server, "reduce_rtt") {
		proxy["reduce-rtt"] = true
	}
	if timeout := serverInt64(server, "request_timeout"); timeout > 0 {
		proxy["request-timeout"] = timeout
	}
	if packetSize := serverInt64(server, "max_udp_relay_packet_size"); packetSize > 0 {
		proxy["max-udp-relay-packet-size"] = packetSize
	}
	if maxOpenStreams := serverInt64(server, "max_open_streams"); maxOpenStreams > 0 {
		proxy["max-open-streams"] = maxOpenStreams
	}
	if heartbeat := serverInt64(server, "heartbeat_interval"); heartbeat > 0 {
		proxy["heartbeat-interval"] = heartbeat
	}
	proxy["skip-cert-verify"] = serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
	return proxy
}

func buildClashHysteriaProxy(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	proxy := map[string]any{
		"name":     serverString(server, "name"),
		"type":     "hysteria",
		"server":   serverString(server, "host"),
		"port":     clashPrimaryPort(server),
		"auth-str": userUUID,
		"protocol": firstNonEmptyString(serverString(server, "protocol"), "udp"),
		"up":       clashMbps(serverInt64(server, "up_mbps")),
		"down":     clashMbps(serverInt64(server, "down_mbps")),
	}
	if ports := clashPortHopping(server); ports != "" {
		proxy["ports"] = ports
	}
	if obfs := serverString(server, "obfs"); obfs != "" {
		proxy["obfs"] = obfs
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"]), serverString(server, "host")); sni != "" {
		proxy["sni"] = sni
	}
	if alpn := clashALPNList(tlsSettings, true); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	proxy["skip-cert-verify"] = serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
	return proxy
}

func buildClashHysteria2Proxy(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	proxy := map[string]any{
		"name":     serverString(server, "name"),
		"type":     "hysteria2",
		"server":   serverString(server, "host"),
		"port":     clashPrimaryPort(server),
		"password": userUUID,
		"up":       clashMbps(serverInt64(server, "up_mbps")),
		"down":     clashMbps(serverInt64(server, "down_mbps")),
	}
	if ports := clashPortHopping(server); ports != "" {
		proxy["ports"] = ports
	}
	if hopInterval := serverInt64(server, "hop_interval"); hopInterval > 0 {
		proxy["hop-interval"] = hopInterval
	}
	if obfs := serverString(server, "obfs"); obfs != "" {
		proxy["obfs"] = obfs
	}
	if obfsPassword := serverString(server, "obfs_password"); obfsPassword != "" {
		proxy["obfs-password"] = obfsPassword
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"]), serverString(server, "host")); sni != "" {
		proxy["sni"] = sni
	}
	if alpn := clashALPNList(tlsSettings, true); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	proxy["skip-cert-verify"] = serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
	return proxy
}

func buildClashAnyTLSProxy(userUUID string, server map[string]any) map[string]any {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	proxy := map[string]any{
		"name":               serverString(server, "name"),
		"type":               "anytls",
		"server":             serverString(server, "host"),
		"port":               serverInt64(server, "port"),
		"password":           userUUID,
		"client-fingerprint": firstNonEmptyString(stringValue(tlsSettings["fingerprint"]), "chrome"),
		"udp":                true,
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"]), serverString(server, "host")); sni != "" {
		proxy["sni"] = sni
	}
	if alpn := clashALPNList(tlsSettings, false); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if interval := serverInt64(server, "idle_session_check_interval"); interval > 0 {
		proxy["idle-session-check-interval"] = interval
	}
	if timeout := serverInt64(server, "idle_session_timeout"); timeout > 0 {
		proxy["idle-session-timeout"] = timeout
	}
	if minIdle := serverInt64(server, "min_idle_session"); minIdle > 0 {
		proxy["min-idle-session"] = minIdle
	}
	proxy["skip-cert-verify"] = serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure", "allowInsecure")
	return proxy
}

func buildSubscribeURI(userUUID string, server map[string]any) string {
	if raw := subscribelink.RawURI(server); raw != "" {
		return strings.TrimRight(raw, "\r\n") + "\r\n"
	}
	serverType, normalized := normalizeSubscribeServer(server)
	switch serverType {
	case "shadowsocks":
		return buildShadowsocksURI(userUUID, normalized)
	case "vmess":
		return buildVmessURI(userUUID, normalized)
	case "vless":
		return buildVlessURI(userUUID, normalized)
	case "trojan":
		return buildTrojanURI(userUUID, normalized)
	case "tuic":
		return buildTuicURI(userUUID, normalized)
	case "hysteria":
		return buildHysteriaURI(userUUID, normalized)
	case "hysteria2":
		return buildHysteriaURI(userUUID, normalized)
	case "anytls":
		return buildAnyTLSURI(userUUID, normalized)
	case "juicity":
		return buildJuicityURI(userUUID, normalized)
	case "mieru":
		return buildMieruURI(userUUID, normalized)
	default:
		return ""
	}
}

func normalizeSubscribeServer(server map[string]any) (string, map[string]any) {
	normalized := copyMap(server)
	serverType := canonicalSubscribeServerType(serverString(normalized, "type"))
	if serverType == "v2node" {
		serverType = canonicalSubscribeServerType(serverString(normalized, "protocol"))
		if serverType == "" {
			serverType = inferLegacyV2nodeProtocol(normalized)
		}
		normalized["type"] = serverType
	}
	if usersvc.NormalizeRoutePort(normalized) == 0 {
		return "", normalized
	}
	if serverType == "hysteria" && serverInt64(normalized, "version") == 2 {
		return "hysteria2", normalized
	}
	return serverType, normalized
}

func canonicalSubscribeServerType(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "<nil>", "null":
		return ""
	case "v2ray":
		return "vmess"
	case "ss":
		return "shadowsocks"
	case "hy", "hy1":
		return "hysteria"
	case "hy2":
		return "hysteria2"
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

func subscribeNetworkSettings(server map[string]any) map[string]any {
	return firstNonEmptyMap(serverMap(server, "networkSettings"), serverMap(server, "network_settings"))
}

func subscribeTLSSettings(server map[string]any) map[string]any {
	return firstNonEmptyMap(serverMap(server, "tlsSettings"), serverMap(server, "tls_settings"))
}

func subscribePortString(server map[string]any) string {
	if port := serverString(server, "port"); port != "" {
		return port
	}
	if port := serverInt64(server, "port"); port > 0 {
		return strconv.FormatInt(port, 10)
	}
	return ""
}

func firstSubscribePort(server map[string]any) string {
	portValue := subscribePortString(server)
	if portValue == "" {
		return ""
	}
	first := strings.TrimSpace(strings.Split(portValue, ",")[0])
	if strings.Contains(first, "-") {
		first = strings.TrimSpace(strings.SplitN(first, "-", 2)[0])
	}
	return first
}

func subscribeShadowsocksPassword(userUUID string, server map[string]any) string {
	cipher := serverString(server, "cipher")
	if !strings.Contains(cipher, "2022-blake3") {
		return userUUID
	}
	length := 32
	if cipher == "2022-blake3-aes-128-gcm" {
		length = 16
	}
	serverKey := nodeapi.ServerKey(serverInt64(server, "created_at"), length)
	userKey := base64.StdEncoding.EncodeToString([]byte(truncateString(userUUID, length)))
	return serverKey + ":" + userKey
}

func buildClashVlessEncryption(server map[string]any) string {
	if !strings.EqualFold(serverString(server, "encryption"), "mlkem768x25519plus") {
		return ""
	}
	encryptionSettings := serverMap(server, "encryption_settings")
	parts := []string{
		"mlkem768x25519plus",
		firstNonEmptyString(stringValue(encryptionSettings["mode"]), "native"),
		firstNonEmptyString(stringValue(encryptionSettings["rtt"]), "1rtt"),
	}
	if padding := stringValue(encryptionSettings["client_padding"]); padding != "" {
		parts = append(parts, padding)
	}
	if password := stringValue(encryptionSettings["password"]); password != "" {
		parts = append(parts, password)
	}
	return strings.Join(parts, ".")
}

func applyClashStreamOptions(proxy map[string]any, server map[string]any, allowXHTTP bool) {
	network := serverString(server, "network")
	networkSettings := firstNonEmptyMap(serverMap(server, "network_settings"), serverMap(server, "networkSettings"))
	switch network {
	case "tcp":
		header := nestedMap(networkSettings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			proxy["network"] = "http"
			httpOpts := map[string]any{}
			request := nestedMap(header, "request")
			if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
				httpOpts["path"] = paths
			}
			headers := map[string]any{}
			if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
				headers["Host"] = hosts
			}
			if len(headers) > 0 {
				httpOpts["headers"] = headers
			}
			if len(httpOpts) > 0 {
				proxy["http-opts"] = httpOpts
			}
		}
	case "ws":
		proxy["network"] = "ws"
		wsOpts := map[string]any{}
		if path := stringValue(networkSettings["path"]); path != "" {
			wsOpts["path"] = path
		}
		if host := stringValue(nestedMap(networkSettings, "headers")["Host"]); host != "" {
			wsOpts["headers"] = map[string]any{"Host": host}
		}
		if len(wsOpts) > 0 {
			proxy["ws-opts"] = wsOpts
		}
	case "grpc":
		proxy["network"] = "grpc"
		if serviceName := stringValue(networkSettings["serviceName"]); serviceName != "" {
			proxy["grpc-opts"] = map[string]any{"grpc-service-name": serviceName}
		}
	case "httpupgrade":
		proxy["network"] = "ws"
		wsOpts := map[string]any{
			"v2ray-http-upgrade": true,
		}
		if path := stringValue(networkSettings["path"]); path != "" {
			wsOpts["path"] = path
		}
		if host := stringValue(networkSettings["host"]); host != "" {
			wsOpts["headers"] = map[string]any{"Host": host}
		}
		proxy["ws-opts"] = wsOpts
	case "xhttp":
		if allowXHTTP {
			proxy["network"] = "xhttp"
			xhttpOpts := map[string]any{}
			if path := stringValue(networkSettings["path"]); path != "" {
				xhttpOpts["path"] = path
			}
			if host := stringValue(networkSettings["host"]); host != "" {
				xhttpOpts["host"] = host
			}
			if mode := firstNonEmptyString(stringValue(networkSettings["mode"]), "auto"); mode != "" {
				xhttpOpts["mode"] = mode
			}
			if headers := mapFromAny(networkSettings["headers"]); len(headers) > 0 {
				xhttpOpts["headers"] = headers
			}
			if len(xhttpOpts) > 0 {
				proxy["xhttp-opts"] = xhttpOpts
			}
		}
	}
}

func clashPrimaryPort(server map[string]any) int64 {
	if port, ok := clashPrimaryPortString(server); ok {
		parsed, _ := strconv.ParseInt(port, 10, 64)
		return parsed
	}
	return serverInt64(server, "port")
}

func clashPrimaryPortString(server map[string]any) (string, bool) {
	for _, raw := range []string{serverString(server, "mport"), serverString(server, "port")} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		for _, segment := range strings.Split(raw, ",") {
			segment = strings.TrimSpace(segment)
			if segment == "" {
				continue
			}
			if strings.Contains(segment, "-") {
				parts := strings.SplitN(segment, "-", 2)
				return strings.TrimSpace(parts[0]), true
			}
			return segment, true
		}
	}
	return "", false
}

func clashPortHopping(server map[string]any) string {
	for _, raw := range []string{serverString(server, "mport"), serverString(server, "port")} {
		raw = strings.TrimSpace(raw)
		if strings.ContainsAny(raw, "-,") {
			return raw
		}
	}
	return ""
}

func clashMbps(value int64) string {
	if value <= 0 {
		return ""
	}
	return fmt.Sprintf("%d Mbps", value)
}

func clashALPNList(settings map[string]any, fallbackH3 bool) []string {
	values := serverStringSlice(settings, "alpn")
	if len(values) == 0 && fallbackH3 {
		return []string{"h3"}
	}
	return values
}

func clashECHOptions(settings map[string]any) map[string]any {
	switch strings.TrimSpace(stringValue(settings["ech"])) {
	case "cloudflare":
		return map[string]any{
			"enable":            true,
			"query-server-name": "cloudflare-ech.com",
		}
	case "custom":
		configs := echConfigValues(settings)
		if len(configs) == 0 {
			return nil
		}
		return map[string]any{
			"enable": true,
			"config": configs,
		}
	default:
		return nil
	}
}

func subscribeECHValue(settings map[string]any) string {
	switch strings.TrimSpace(stringValue(settings["ech"])) {
	case "cloudflare":
		return "cloudflare-ech.com+https://1.1.1.1/dns-query"
	case "custom":
		configs := echConfigValues(settings)
		if len(configs) == 0 {
			return ""
		}
		return configs[0]
	default:
		return ""
	}
}

func echConfigValues(settings map[string]any) []string {
	switch typed := settings["ech_config"].(type) {
	case []string:
		result := make([]string, 0, len(typed))
		for _, value := range typed {
			trimmed := strings.TrimSpace(value)
			if trimmed != "" {
				result = append(result, trimmed)
			}
		}
		return result
	case []any:
		result := make([]string, 0, len(typed))
		for _, value := range typed {
			raw := strings.TrimSpace(fmt.Sprint(value))
			if raw != "" && raw != "<nil>" {
				result = append(result, raw)
			}
		}
		return result
	default:
		raw := strings.TrimSpace(stringValue(settings["ech_config"]))
		if raw == "" {
			return nil
		}
		return []string{raw}
	}
}

func serverStringSlice(server map[string]any, key string) []string {
	values := asAnySlice(server[key])
	result := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := stringValue(value)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	if len(result) > 0 {
		return result
	}
	if raw := stringValue(server[key]); raw != "" && raw != "[]" {
		for _, part := range strings.Split(raw, ",") {
			trimmed := strings.Trim(strings.TrimSpace(part), "[]\"")
			if trimmed != "" {
				result = append(result, trimmed)
			}
		}
	}
	return result
}

func inferLegacyV2nodeProtocol(server map[string]any) string {
	switch {
	case serverString(server, "flow") != "" || serverString(server, "encryption") != "" || len(serverMap(server, "encryption_settings")) > 0:
		return "vless"
	case serverString(server, "cipher") != "":
		return "shadowsocks"
	case server["padding_scheme"] != nil:
		return "anytls"
	case serverString(server, "udp_relay_mode") != "" || serverBool(server, "disable_sni"):
		return "tuic"
	case serverInt64(server, "up_mbps") > 0 || serverInt64(server, "down_mbps") > 0 || serverString(server, "obfs") != "" || serverString(server, "obfs_password") != "":
		if serverInt64(server, "tls") != 0 || len(serverMap(server, "tls_settings")) > 0 {
			return "hysteria2"
		}
		return "hysteria"
	case serverString(server, "server_name") != "" || serverBoolValue(server["allow_insecure"]):
		return "trojan"
	case len(serverMap(server, "tls_settings")) > 0 || len(serverMap(server, "network_settings")) > 0 || len(serverMap(server, "networkSettings")) > 0 || serverString(server, "network") != "":
		return "vmess"
	default:
		return ""
	}
}

func buildShadowsocksURI(userUUID string, server map[string]any) string {
	cipher := serverString(server, "cipher")
	password := userUUID
	if strings.Contains(cipher, "2022-blake3") {
		length := 32
		if cipher == "2022-blake3-aes-128-gcm" {
			length = 16
		}
		serverKey := nodeapi.ServerKey(serverInt64(server, "created_at"), length)
		userKey := base64.StdEncoding.EncodeToString([]byte(truncateString(userUUID, length)))
		password = serverKey + ":" + userKey
	}

	auth := base64.RawURLEncoding.EncodeToString([]byte(cipher + ":" + password))
	uri := fmt.Sprintf("ss://%s@%s:%d", auth, formatHost(serverString(server, "host")), serverInt64(server, "port"))
	if strings.EqualFold(serverString(server, "obfs"), "http") {
		uri += fmt.Sprintf(
			"?plugin=obfs-local;obfs=http;obfs-host=%s;path=%s",
			serverString(server, "obfs-host"),
			serverString(server, "obfs-path"),
		)
	} else if strings.EqualFold(serverString(server, "network"), "http") {
		settings := serverMap(server, "network_settings")
		if host := stringValue(settings["Host"]); host != "" {
			path := firstNonEmptyString(stringValue(settings["path"]), "/")
			uri += fmt.Sprintf("?plugin=obfs-local;obfs=tls;obfs-host=%s;path=%s", host, path)
		}
	}
	return uri + "#" + rawURLEncode(serverString(server, "name")) + "\r\n"
}

func buildVmessURI(userUUID string, server map[string]any) string {
	config := map[string]any{
		"v":    "2",
		"ps":   serverString(server, "name"),
		"add":  formatHost(serverString(server, "host")),
		"port": strconv.FormatInt(serverInt64(server, "port"), 10),
		"id":   userUUID,
		"aid":  "0",
		"scy":  "auto",
		"net":  serverString(server, "network"),
		"type": "none",
		"host": "",
		"path": "",
		"tls":  "",
		"fp":   "chrome",
	}

	if serverBool(server, "tls") {
		tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
		config["tls"] = "tls"
		config["allowInsecure"] = boolToInt(serverMapBool(tlsSettings, "allow_insecure", "allowInsecure"))
		config["sni"] = firstNonEmptyString(
			stringValue(tlsSettings["server_name"]),
			stringValue(tlsSettings["serverName"]),
		)
	}

	networkSettings := firstNonEmptyMap(serverMap(server, "networkSettings"), serverMap(server, "network_settings"))
	switch serverString(server, "network") {
	case "tcp":
		header := nestedMap(networkSettings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			config["type"] = "http"
			request := nestedMap(header, "request")
			if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
				config["host"] = stringValue(hosts[0])
			}
			if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
				config["path"] = stringValue(paths[0])
			}
		}
	case "ws":
		config["path"] = stringValue(networkSettings["path"])
		config["host"] = stringValue(nestedMap(networkSettings, "headers")["Host"])
		if security := stringValue(networkSettings["security"]); security != "" {
			config["scy"] = security
		}
	case "grpc":
		config["path"] = stringValue(networkSettings["serviceName"])
	case "kcp":
		if seed := stringValue(networkSettings["seed"]); seed != "" {
			config["path"] = seed
		}
		config["type"] = firstNonEmptyString(stringValue(nestedMap(networkSettings, "header")["type"]), "none")
	case "httpupgrade":
		config["path"] = stringValue(networkSettings["path"])
		config["host"] = stringValue(networkSettings["host"])
	case "xhttp":
		config["path"] = stringValue(networkSettings["path"])
		config["host"] = stringValue(networkSettings["host"])
		config["mode"] = firstNonEmptyString(stringValue(networkSettings["mode"]), "auto")
		if extra, ok := networkSettings["extra"]; ok && extra != nil {
			if raw, err := json.Marshal(extra); err == nil {
				config["extra"] = string(raw)
			}
		}
	}

	raw, _ := json.Marshal(config)
	return "vmess://" + base64.StdEncoding.EncodeToString(raw) + "\r\n"
}

func buildVlessURI(userUUID string, server map[string]any) string {
	tlsSettings := serverMap(server, "tls_settings")
	config := map[string]string{
		"type":         serverString(server, "network"),
		"encryption":   "none",
		"host":         "",
		"path":         "",
		"headerType":   "none",
		"quicSecurity": "none",
		"serviceName":  "",
		"security":     "",
		"flow":         serverString(server, "flow"),
		"fp":           firstNonEmptyString(stringValue(tlsSettings["fingerprint"]), "chrome"),
		"insecure":     strconv.Itoa(boolToInt(serverMapBool(tlsSettings, "allow_insecure"))),
	}

	if tls := serverInt64(server, "tls"); tls != 0 {
		if tls == 2 {
			config["security"] = "reality"
		} else {
			config["security"] = "tls"
		}
		config["sni"] = stringValue(tlsSettings["server_name"])
		if tls == 2 {
			config["pbk"] = stringValue(tlsSettings["public_key"])
			config["sid"] = stringValue(tlsSettings["short_id"])
		}
		if ech := subscribeECHValue(tlsSettings); ech != "" {
			config["ech"] = ech
		}
	}

	if strings.EqualFold(serverString(server, "encryption"), "mlkem768x25519plus") {
		encryptionSettings := serverMap(server, "encryption_settings")
		parts := []string{
			"mlkem768x25519plus",
			firstNonEmptyString(stringValue(encryptionSettings["mode"]), "native"),
			firstNonEmptyString(stringValue(encryptionSettings["rtt"]), "1rtt"),
		}
		if padding := stringValue(encryptionSettings["client_padding"]); padding != "" {
			parts = append(parts, padding)
		}
		parts = append(parts, stringValue(encryptionSettings["password"]))
		config["encryption"] = strings.Join(parts, ".")
	}

	configureVlessNetwork(server, config)
	return buildURIString("vless", userUUID, server, rawURLEncode(serverString(server, "name")), config)
}

func configureVlessNetwork(server map[string]any, config map[string]string) {
	settings := firstNonEmptyMap(serverMap(server, "network_settings"), serverMap(server, "networkSettings"))
	switch serverString(server, "network") {
	case "tcp":
		header := nestedMap(settings, "header")
		if strings.EqualFold(stringValue(header["type"]), "http") {
			config["headerType"] = "http"
			request := nestedMap(header, "request")
			if hosts := nestedAnySlice(nestedMap(request, "headers"), "Host"); len(hosts) > 0 {
				config["host"] = stringValue(hosts[0])
			}
			if paths := nestedAnySlice(request, "path"); len(paths) > 0 {
				config["path"] = stringValue(paths[0])
			}
		}
	case "ws":
		config["path"] = stringValue(settings["path"])
		config["host"] = stringValue(nestedMap(settings, "headers")["Host"])
	case "grpc":
		config["serviceName"] = stringValue(settings["serviceName"])
	case "kcp":
		config["headerType"] = firstNonEmptyString(stringValue(nestedMap(settings, "header")["type"]), "none")
		if seed := stringValue(settings["seed"]); seed != "" {
			config["seed"] = seed
		}
	case "httpupgrade":
		config["path"] = stringValue(settings["path"])
		config["host"] = stringValue(settings["host"])
	case "xhttp":
		config["path"] = stringValue(settings["path"])
		config["host"] = stringValue(settings["host"])
		config["mode"] = firstNonEmptyString(stringValue(settings["mode"]), "auto")
		if extra, ok := settings["extra"]; ok && extra != nil {
			if raw, err := json.Marshal(extra); err == nil {
				config["extra"] = string(raw)
			}
		}
	}
}

func buildTrojanURI(userUUID string, server map[string]any) string {
	tlsSettings := serverMap(server, "tls_settings")
	params := map[string]string{
		"allowInsecure": strconv.Itoa(boolToInt(serverBoolValue(server["allow_insecure"]) || serverMapBool(tlsSettings, "allow_insecure"))),
		"peer":          firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		"sni":           firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		"type":          serverString(server, "network"),
	}
	if ech := subscribeECHValue(tlsSettings); ech != "" {
		params["ech"] = ech
	}

	if network := serverString(server, "network"); network == "grpc" || network == "ws" {
		settings := serverMap(server, "network_settings")
		if network == "grpc" {
			params["serviceName"] = stringValue(settings["serviceName"])
		}
		if network == "ws" {
			params["path"] = stringValue(settings["path"])
			params["host"] = stringValue(nestedMap(settings, "headers")["Host"])
		}
	}
	return buildURIString("trojan", userUUID, server, rawURLEncode(serverString(server, "name")), params)
}

func buildHysteriaURI(userUUID string, server map[string]any) string {
	remote := formatHost(serverString(server, "host"))
	name := encodeURIComponent(serverString(server, "name"))
	portValue := serverString(server, "port")
	if portValue == "" {
		portValue = strconv.FormatInt(serverInt64(server, "port"), 10)
	}
	parts := strings.Split(portValue, ",")
	firstPort := strings.TrimSpace(parts[0])
	if strings.Contains(firstPort, "-") {
		firstPort = strings.TrimSpace(strings.SplitN(firstPort, "-", 2)[0])
	}

	if serverInt64(server, "version") == 2 || strings.EqualFold(serverString(server, "type"), "hysteria2") {
		tlsSettings := serverMap(server, "tls_settings")
		uri := fmt.Sprintf(
			"hysteria2://%s@%s:%s/?insecure=%d&sni=%s",
			userUUID,
			remote,
			firstPort,
			boolToInt(serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure")),
			firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		)
		if obfs := serverString(server, "obfs"); obfs != "" && serverString(server, "obfs_password") != "" {
			uri += "&obfs=" + url.QueryEscape(obfs) + "&obfs-password=" + url.QueryEscape(serverString(server, "obfs_password"))
		}
		if len(parts) != 1 || strings.Contains(parts[0], "-") {
			uri += "&mport=" + url.QueryEscape(portValue)
		}
		return uri + "#" + name + "\r\n"
	}

	uri := fmt.Sprintf(
		"hysteria://%s:%s/?protocol=udp&auth=%s&insecure=%d&peer=%s&upmbps=%d&downmbps=%d",
		remote,
		firstPort,
		url.QueryEscape(userUUID),
		boolToInt(serverBoolValue(server["insecure"])),
		url.QueryEscape(serverString(server, "server_name")),
		serverInt64(server, "down_mbps"),
		serverInt64(server, "up_mbps"),
	)
	if obfs := serverString(server, "obfs"); obfs != "" && serverString(server, "obfs_password") != "" {
		uri += "&obfs=" + url.QueryEscape(obfs) + "&obfsParam" + url.QueryEscape(serverString(server, "obfs_password"))
	}
	if len(parts) != 1 || strings.Contains(parts[0], "-") {
		uri += "&mport=" + url.QueryEscape(portValue)
	}
	return uri + "#" + name + "\r\n"
}

func buildTuicURI(userUUID string, server map[string]any) string {
	tlsSettings := serverMap(server, "tls_settings")
	params := map[string]string{
		"sni":                firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])),
		"alpn":               "h3",
		"congestion_control": serverString(server, "congestion_control"),
		"allow_insecure":     strconv.Itoa(boolToInt(serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure"))),
		"disable_sni":        strconv.Itoa(boolToInt(serverBool(server, "disable_sni"))),
		"udp_relay_mode":     firstNonEmptyString(serverString(server, "udp_relay_mode"), "native"),
	}
	return fmt.Sprintf(
		"tuic://%s:%s@%s:%d?%s#%s\r\n",
		userUUID,
		userUUID,
		formatHost(serverString(server, "host")),
		serverInt64(server, "port"),
		encodeQuery(params),
		encodeURIComponent(serverString(server, "name")),
	)
}

func buildAnyTLSURI(userUUID string, server map[string]any) string {
	tlsSettings := serverMap(server, "tls_settings")
	params := map[string]string{
		"insecure": strconv.Itoa(boolToInt(serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure"))),
	}
	if sni := firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"])); sni != "" {
		params["sni"] = sni
	}
	return fmt.Sprintf(
		"anytls://%s@%s:%d/?%s#%s\r\n",
		userUUID,
		formatHost(serverString(server, "host")),
		serverInt64(server, "port"),
		encodeQuery(params),
		encodeURIComponent(serverString(server, "name")),
	)
}

func buildJuicityURI(userUUID string, server map[string]any) string {
	tlsSettings := firstNonEmptyMap(serverMap(server, "tls_settings"), serverMap(server, "tlsSettings"))
	params := map[string]string{
		"congestion_control": firstNonEmptyString(serverString(server, "congestion_control"), "bbr"),
		"sni":                firstNonEmptyString(serverString(server, "server_name"), stringValue(tlsSettings["server_name"]), stringValue(tlsSettings["serverName"])),
		"allow_insecure":     strconv.Itoa(boolToInt(serverBoolValue(server["insecure"]) || serverMapBool(tlsSettings, "allow_insecure", "allowInsecure"))),
	}
	return fmt.Sprintf(
		"juicity://%s:%s@%s:%d?%s#%s\r\n",
		userUUID,
		userUUID,
		formatHost(serverString(server, "host")),
		serverInt64(server, "port"),
		encodeQuery(params),
		encodeURIComponent(serverString(server, "name")),
	)
}

func buildMieruURI(userUUID string, server map[string]any) string {
	settings := firstNonEmptyMap(serverMap(server, "network_settings"), serverMap(server, "networkSettings"))
	params := map[string]string{
		"transport":    firstNonEmptyString(stringValue(settings["transport"]), "TCP"),
		"mtu":          strconv.FormatInt(defaultInt64(mapValueInt64(settings["mtu"]), 1400), 10),
		"multiplexing": stringValue(settings["multiplexing"]),
	}
	return fmt.Sprintf(
		"mieru://%s:%s@%s:%d?%s#%s\r\n",
		userUUID,
		userUUID,
		formatHost(serverString(server, "host")),
		serverInt64(server, "port"),
		encodeQuery(params),
		encodeURIComponent(serverString(server, "name")),
	)
}

func buildURIString(scheme, auth string, server map[string]any, name string, params map[string]string) string {
	return fmt.Sprintf(
		"%s://%s@%s:%d?%s#%s\r\n",
		scheme,
		auth,
		formatHost(serverString(server, "host")),
		serverInt64(server, "port"),
		encodeQuery(params),
		name,
	)
}

func encodeQuery(params map[string]string) string {
	values := url.Values{}
	for key, value := range params {
		if strings.TrimSpace(value) == "" {
			continue
		}
		values.Set(key, value)
	}
	return values.Encode()
}

func rawURLEncode(value string) string {
	// PathEscape already encodes a space as %20. A literal plus is part
	// of the node name, including when that name distinguishes two routes.
	return strings.ReplaceAll(url.PathEscape(value), "+", "%2B")
}

func encodeURIComponent(value string) string {
	encoded := url.QueryEscape(value)
	encoded = strings.ReplaceAll(encoded, "+", "%20")
	replacer := strings.NewReplacer("%21", "!", "%2A", "*", "%27", "'", "%28", "(", "%29", ")")
	return replacer.Replace(encoded)
}

func formatHost(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") && !strings.HasSuffix(host, "]") {
		return "[" + host + "]"
	}
	return host
}

func truncateString(value string, length int) string {
	if length <= 0 || len(value) <= length {
		return value
	}
	return value[:length]
}

func formatSubscribeTrafficBytes(value int64) string {
	if value < 0 {
		value = 0
	}

	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	size := float64(value)
	index := 0
	for size >= 1024 && index < len(units)-1 {
		size /= 1024
		index++
	}
	if index == 0 {
		return fmt.Sprintf("%d %s", value, units[index])
	}
	return fmt.Sprintf("%.2f %s", size, units[index])
}

func formatSubscribeDate(unix int64) string {
	return time.Unix(unix, 0).UTC().Format("2006-01-02")
}

func formatShadowrocketTrafficGB(value int64) string {
	gb := float64(value) / float64(1024*1024*1024)
	gb = math.Round(gb*100) / 100
	return strconv.FormatFloat(gb, 'f', -1, 64)
}

func asAnySlice(value any) []any {
	switch typed := value.(type) {
	case nil:
		return []any{}
	case []any:
		return append([]any(nil), typed...)
	case []string:
		result := make([]any, 0, len(typed))
		for _, item := range typed {
			result = append(result, item)
		}
		return result
	default:
		return []any{}
	}
}

func appendAnySlice(dst []any, src ...any) []any {
	return append(dst, src...)
}

func sliceContainsString(values []any, target string) bool {
	for _, value := range values {
		if stringValue(value) == target {
			return true
		}
	}
	return false
}

func copyMap(input map[string]any) map[string]any {
	result := make(map[string]any, len(input))
	for key, value := range input {
		result[key] = value
	}
	return result
}

func mapFromAny(value any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	if typed, ok := value.(map[string]any); ok {
		return typed
	}
	return map[string]any{}
}

func nestedMap(input map[string]any, key string) map[string]any {
	return mapFromAny(input[key])
}

func nestedAnySlice(input map[string]any, key string) []any {
	return asAnySlice(input[key])
}

func firstNonEmptyMap(values ...map[string]any) map[string]any {
	for _, value := range values {
		if len(value) > 0 {
			return value
		}
	}
	return map[string]any{}
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if normalized := sanitizeString(value); normalized != "" {
			return normalized
		}
	}
	return ""
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	return sanitizeString(fmt.Sprintf("%v", value))
}

func sanitizeString(value string) string {
	trimmed := strings.TrimSpace(value)
	switch strings.ToLower(trimmed) {
	case "", "<nil>", "null":
		return ""
	default:
		return trimmed
	}
}

func serverString(server map[string]any, key string) string {
	if server == nil {
		return ""
	}
	value, ok := server[key]
	if !ok || value == nil {
		return ""
	}
	return stringValue(value)
}

func serverInt64(server map[string]any, key string) int64 {
	if server == nil {
		return 0
	}
	return serverInt64Value(server[key])
}

func serverInt64Value(value any) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case int32:
		return int64(typed)
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	case float32:
		return int64(typed)
	case json.Number:
		v, _ := typed.Int64()
		return v
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return parsed
	default:
		return 0
	}
}

func serverBool(server map[string]any, key string) bool {
	return serverBoolValue(server[key])
}

func serverBoolValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func serverMap(server map[string]any, key string) map[string]any {
	if server == nil {
		return map[string]any{}
	}
	if typed, ok := server[key].(map[string]any); ok {
		return typed
	}
	return map[string]any{}
}

func serverMapBool(server map[string]any, keys ...string) bool {
	for _, key := range keys {
		if key == "" {
			continue
		}
		if serverBoolValue(server[key]) {
			return true
		}
	}
	return false
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
