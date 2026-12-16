package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"forest/go-api/internal/config"
	"forest/go-api/internal/nodeapi"
	"forest/go-api/internal/subscribeguard"
	"forest/go-api/internal/subscribelink"
	usersvc "forest/go-api/internal/user"
)

func handleClientAppGetVersion(w http.ResponseWriter, r *http.Request, cfg config.Config) bool {
	ua := strings.ToLower(strings.TrimSpace(r.UserAgent()))
	if strings.Contains(ua, "tidalab/4.0.0") || strings.Contains(ua, "tunnelab/4.0.0") {
		data := map[string]any{
			"version":      cfg.MacOSVersion,
			"download_url": cfg.MacOSDownloadURL,
		}
		if strings.Contains(ua, "win64") {
			data["version"] = cfg.WindowsVersion
			data["download_url"] = cfg.WindowsDownloadURL
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": data})
		return true
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"windows_version":      cfg.WindowsVersion,
			"windows_download_url": cfg.WindowsDownloadURL,
			"macos_version":        cfg.MacOSVersion,
			"macos_download_url":   cfg.MacOSDownloadURL,
			"android_version":      cfg.AndroidVersion,
			"android_download_url": cfg.AndroidDownloadURL,
		},
	})
	return true
}

func handleClientAppGetConfig(w http.ResponseWriter, r *http.Request, cfg config.Config, service usersvc.Service) bool {
	disableResponseCache(w)
	userID, ok := authenticateClientUser(w, r, service)
	if !ok {
		return true
	}

	subscribe, err := service.Subscribe(r.Context(), userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return true
	}

	r = r.WithContext(usersvc.WithAddressTrace(r.Context()))
	servers, err := service.Servers(r.Context(), userID, strings.TrimSpace(r.UserAgent()))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return true
	}

	if rejectUnavailableSubscription(w, r, "clash", subscribe.UUID, servers) {
		return true
	}
	_, replace := usersvc.ScopedRouteTrace(r.Context())
	body, err := buildClashStandardProfile(cfg, "custom.app.clash.yaml", "app.clash.yaml", subscribe.UUID, servers, replace)
	if err != nil {
		writeProfileError(w, err)
		return true
	}

	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w, finishDelivery := trackDispatchDelivery(w, r, service, userID, servers)
	defer finishDelivery()
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
	return true
}

func handleClientSubscribe(w http.ResponseWriter, r *http.Request, cfg config.Config, service usersvc.Service) bool {
	disableResponseCache(w)
	r = withClientSubscribePathToken(cfg, r)
	r = withRecoveredClientSubscribeQuery(r)
	userID, ok := authenticateClientUser(w, r, service)
	if !ok {
		return true
	}

	subscribe, err := service.Subscribe(r.Context(), userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return true
	}

	r = r.WithContext(usersvc.WithAddressTrace(r.Context()))
	servers, err := service.Servers(r.Context(), userID, strings.TrimSpace(r.UserAgent()))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return true
	}
	if recorder, ok := service.(interface {
		RecordSubscribeAccess(context.Context, int64, string, string) error
	}); ok {
		_ = recorder.RecordSubscribeAccess(r.Context(), userID, subscribeAccessClientIP(r), r.UserAgent())
	}

	flag := clientSubscribeFlag(r)
	if isShadowrocketModuleSubscribeFlag(flag) {
		writeSubscribeMetadataHeaders(w, cfg, subscribe)
		writeSubscribeDownloadHeadersWithExtension(w, cfg, ".module")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		writePlainText(w, http.StatusOK, buildShadowrocketDoHModule(cfg))
		return true
	}
	if rejectUnavailableSubscription(w, r, flag, subscribe.UUID, servers) {
		return true
	}
	_, replace := usersvc.ScopedRouteTrace(r.Context())
	w, finishDelivery := trackDispatchDelivery(w, r, service, userID, servers)
	defer finishDelivery()
	servers = prependLegacySubscribeInfoServers(cfg, flag, subscribe, servers)

	writeSubscribeMetadataHeaders(w, cfg, subscribe)

	if isSingboxSubscribeFlag(flag) {
		writeSubscribeDownloadHeadersWithExtension(w, cfg, ".json")
		customFile, defaultFile := singBoxTemplateFiles(flag)
		body, err := buildSingBoxProfile(cfg, customFile, defaultFile, subscribe.UUID, servers, replace)
		if err != nil {
			writeProfileError(w, err)
			return true
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
		return true
	}

	if isSurgeSubscribeFlag(flag) || isSurfboardSubscribeFlag(flag) {
		writeSubscribeDownloadHeadersWithExtension(w, cfg, ".conf")
		subscribeURL := managedSubscribeURL(r, cfg)
		subscribeDomain := managedSubscribeDomain(subscribeURL, r)
		isSurfboard := isSurfboardSubscribeFlag(flag)
		customFile := "custom.surge.conf"
		defaultFile := "default.surge.conf"
		if isSurfboard {
			customFile = "custom.surfboard.conf"
			defaultFile = "default.surfboard.conf"
		}
		body, err := buildSurgeProfile(cfg, customFile, defaultFile, subscribeURL, subscribeDomain, subscribe, subscribe.UUID, servers, isSurfboard, replace)
		if err != nil {
			writeProfileError(w, err)
			return true
		}
		writePlainText(w, http.StatusOK, body)
		return true
	}

	if isClashLikeSubscribeFlag(flag) {
		writeSubscribeDownloadHeaders(w, cfg)
		customFile, defaultFile := clashLikeTemplateFiles(flag)
		body, err := buildClashStandardProfile(cfg, customFile, defaultFile, subscribe.UUID, servers, replace)
		if err != nil {
			writeProfileError(w, err)
			return true
		}
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
		return true
	}

	if isLoonSubscribeFlag(flag) {
		writePlainText(w, http.StatusOK, buildLoonPayload(subscribe.UUID, servers))
		return true
	}

	if isQuantumultXSubscribeFlag(flag) {
		writePlainText(w, http.StatusOK, buildQuantumultXPayload(subscribe.UUID, servers))
		return true
	}

	if isV2RayTunSubscribeFlag(flag) {
		writeV2RayTunHeaders(w, cfg)
		writePlainText(w, http.StatusOK, buildGeneralSubscribePayload(subscribe.UUID, servers))
		return true
	}

	if isShadowsocksSubscribeFlag(flag) {
		body, err := buildShadowsocksSIP008Profile(subscribe, servers)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
			return true
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
		return true
	}

	if isSagerNetSubscribeFlag(flag) {
		writePlainText(w, http.StatusOK, buildSagerNetPayload(subscribe.UUID, servers))
		return true
	}

	if isShadowrocketSubscribeFlag(flag) {
		writePlainText(w, http.StatusOK, buildShadowrocketPayload(subscribe, servers))
		return true
	}

	writePlainText(w, http.StatusOK, buildGeneralSubscribePayload(subscribe.UUID, servers))
	return true
}

func subscribeAccessClientIP(r *http.Request) string {
	if state, ok := r.Context().Value(subscriptionGuardKey{}).(*subscriptionGuardRequest); ok {
		return state.event.IP
	}
	return subscribeguard.ClientIP(r, nil)
}

func withClientSubscribePathToken(cfg config.Config, r *http.Request) *http.Request {
	token, ok := clientSubscribePathToken(cfg, r.URL.Path)
	if !ok || strings.TrimSpace(token) == "" || strings.TrimSpace(r.URL.Query().Get("token")) != "" {
		return r
	}
	next := r.Clone(r.Context())
	urlCopy := *r.URL
	query := urlCopy.Query()
	query.Set("token", token)
	urlCopy.RawQuery = query.Encode()
	next.URL = &urlCopy
	return next
}

func withRecoveredClientSubscribeQuery(r *http.Request) *http.Request {
	query := r.URL.Query()
	token := strings.TrimSpace(query.Get("token"))
	index := strings.Index(token, "?")
	if index < 0 {
		return r
	}

	recoveredToken := strings.TrimSpace(token[:index])
	if recoveredToken == "" {
		return r
	}

	extraQuery, err := url.ParseQuery(token[index+1:])
	if err != nil || len(extraQuery) == 0 {
		return r
	}

	next := r.Clone(r.Context())
	urlCopy := *r.URL
	query.Set("token", recoveredToken)
	for key, values := range extraQuery {
		if strings.TrimSpace(key) == "" || query.Get(key) != "" {
			continue
		}
		for _, value := range values {
			query.Add(key, value)
		}
	}
	urlCopy.RawQuery = query.Encode()
	next.URL = &urlCopy
	return next
}

func handleServerV2Config(w http.ResponseWriter, r *http.Request, cfg config.Config, service nodeapi.Service) bool {
	server, ok := lookupNodeServerV2Legacy(w, r, cfg, service)
	if !ok {
		return true
	}

	routes, err := service.Routes(r.Context(), server.RouteIDs)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "fail", "message": err.Error()})
		return true
	}

	return writeJSONWithETag(w, r, buildV2ServerConfig(cfg, server, routes))
}

func lookupNodeServerV2Legacy(w http.ResponseWriter, r *http.Request, cfg config.Config, service nodeapi.Service) (nodeapi.ServerRecord, bool) {
	if service == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "node service unavailable"})
		return nodeapi.ServerRecord{}, false
	}

	inputs, err := readInputs(r)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "fail", "message": err.Error()})
		return nodeapi.ServerRecord{}, false
	}

	token := strings.TrimSpace(inputs["token"])
	switch {
	case token == "":
		writeJSON(w, http.StatusOK, map[string]any{"status": "fail", "message": "token is null"})
		return nodeapi.ServerRecord{}, false
	case strings.TrimSpace(cfg.ServerToken) == "" || token != strings.TrimSpace(cfg.ServerToken):
		writeJSON(w, http.StatusOK, map[string]any{"status": "fail", "message": "token is error"})
		return nodeapi.ServerRecord{}, false
	}

	nodeID, err := strconv.ParseInt(strings.TrimSpace(inputs["node_id"]), 10, 64)
	if err != nil || nodeID <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "fail", "message": "server is not exist"})
		return nodeapi.ServerRecord{}, false
	}

	server, err := service.LookupServer(r.Context(), nodeapi.ServerLookupRequest{
		NodeID:   nodeID,
		NodeType: "v2node",
	})
	if err != nil || server.ID <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "fail", "message": "server is not exist"})
		return nodeapi.ServerRecord{}, false
	}

	return server, true
}

func authenticateClientUser(w http.ResponseWriter, r *http.Request, service usersvc.Service) (int64, bool) {
	if service == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "user service unavailable"})
		return 0, false
	}

	token, err := readInputValue(r, "token")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return 0, false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "token is null"})
		return 0, false
	}

	userID, err := service.ResolveClientUserID(r.Context(), token)
	if err != nil {
		if errors.Is(err, usersvc.ErrClientTokenInvalid) || errors.Is(err, usersvc.ErrNotFound) {
			writeJSON(w, http.StatusForbidden, map[string]any{"message": "token is error"})
			return 0, false
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return 0, false
	}
	if userID <= 0 {
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "token is error"})
		return 0, false
	}
	if !subscribeGuardAuthenticated(w, r, userID) {
		return 0, false
	}
	return userID, true
}

func clientSubscribeFlag(r *http.Request) string {
	flag := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("flag")))
	if flag != "" {
		return flag
	}
	return strings.ToLower(strings.TrimSpace(r.UserAgent()))
}

func writeSubscribeMetadataHeaders(w http.ResponseWriter, cfg config.Config, subscribe usersvc.Subscribe) {
	expire := int64(0)
	if subscribe.ExpiredAt != nil {
		expire = *subscribe.ExpiredAt
	}

	w.Header().Set("subscription-userinfo", fmt.Sprintf(
		"upload=%d; download=%d; total=%d; expire=%d",
		subscribe.U,
		subscribe.D,
		subscribe.TransferEnable,
		expire,
	))
	w.Header().Set("profile-update-interval", "24")
	appName := strings.TrimSpace(cfg.AppName)
	if appName == "" {
		appName = "Forest"
	}
	w.Header().Set("profile-title", "base64:"+base64.StdEncoding.EncodeToString([]byte(appName)))
	if strings.TrimSpace(cfg.AppURL) != "" {
		w.Header().Set("profile-web-page-url", strings.TrimSpace(cfg.AppURL))
	}
}

func writeSubscribeDownloadHeaders(w http.ResponseWriter, cfg config.Config) {
	writeSubscribeDownloadHeadersWithExtension(w, cfg, "")
}

func writeSubscribeDownloadHeadersWithExtension(w http.ResponseWriter, cfg config.Config, extension string) {
	appName := strings.TrimSpace(cfg.AppName)
	if appName == "" {
		appName = "Forest"
	}
	filename := appName
	if extension != "" && !strings.HasSuffix(strings.ToLower(filename), strings.ToLower(extension)) {
		filename += extension
	}
	w.Header().Set("content-disposition", "attachment;filename*=UTF-8''"+url.PathEscape(filename))
}

func writeV2RayTunHeaders(w http.ResponseWriter, cfg config.Config) {
	appName := strings.TrimSpace(cfg.AppName)
	if appName == "" {
		appName = "Forest"
	}
	w.Header().Set("profile-title", appName)
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(appName, `"`, "")+`"`)
}

func isClashLikeSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "clash") ||
		strings.Contains(flag, "meta") ||
		strings.Contains(flag, "stash") ||
		strings.Contains(flag, "req-ios") ||
		strings.Contains(flag, "verge") ||
		strings.Contains(flag, "nyanpasu")
}

func clashLikeTemplateFiles(flag string) (string, string) {
	if isStashSubscribeFlag(flag) {
		return "custom.stash.yaml", "default.stash.yaml"
	}
	return "custom.clash.yaml", "default.clash.yaml"
}

func isStashSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "stash")
}

func isShadowrocketModuleSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "shadowrocket-module") || strings.Contains(flag, "shadowrocket_module") || strings.Contains(flag, "sr-module")
}

func isShadowrocketSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "shadowrocket")
}

func isLoonSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "loon")
}

func isQuantumultXSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "quantumult x") ||
		strings.Contains(flag, "quantumult%20x") ||
		strings.Contains(flag, "quantumultx")
}

func isV2RayTunSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "v2raytun")
}

func isShadowsocksSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "shadowsocks")
}

func isSagerNetSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "sagernet")
}

func isSurgeSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "surge")
}

func isSurfboardSubscribeFlag(flag string) bool {
	return strings.Contains(flag, "surfboard")
}

func isSingboxSubscribeFlag(flag string) bool {
	flag = strings.ToLower(strings.TrimSpace(flag))
	return flag == "sing" ||
		strings.Contains(flag, "sing-box") ||
		strings.Contains(flag, "singbox") ||
		strings.Contains(flag, "hiddify") ||
		strings.Contains(flag, "sfa")
}

func singBoxTemplateFiles(flag string) (string, string) {
	if singBoxUsesLegacyTemplate(flag) {
		return "custom.sing-box.old.json", "default.sing-box.old.json"
	}
	return "custom.sing-box.json", "default.sing-box.json"
}

func singBoxUsesLegacyTemplate(flag string) bool {
	version, ok := parseSingBoxVersion(flag)
	if !ok {
		return true
	}
	return compareVersion(version, "1.12.0") < 0
}

func parseSingBoxVersion(flag string) (string, bool) {
	flag = strings.ToLower(strings.TrimSpace(flag))
	for _, marker := range []string{"sing-box", "singbox"} {
		index := strings.Index(flag, marker)
		if index < 0 {
			continue
		}
		rest := strings.TrimSpace(flag[index+len(marker):])
		if rest == "" {
			return "", false
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return "", false
		}
		version := strings.TrimSpace(fields[0])
		if version == "" {
			return "", false
		}
		return version, true
	}
	return "", false
}

func compareVersion(left, right string) int {
	leftParts := parseVersionParts(left)
	rightParts := parseVersionParts(right)
	size := len(leftParts)
	if len(rightParts) > size {
		size = len(rightParts)
	}
	for i := 0; i < size; i++ {
		var lv, rv int
		if i < len(leftParts) {
			lv = leftParts[i]
		}
		if i < len(rightParts) {
			rv = rightParts[i]
		}
		switch {
		case lv < rv:
			return -1
		case lv > rv:
			return 1
		}
	}
	return 0
}

func parseVersionParts(raw string) []int {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	result := make([]int, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			result = append(result, 0)
			continue
		}
		value, err := strconv.Atoi(part)
		if err != nil {
			result = append(result, 0)
			continue
		}
		result = append(result, value)
	}
	return result
}

func managedSubscribeURL(r *http.Request, cfg config.Config) string {
	baseURL := firstConfiguredSubscribeBaseURL(cfg.SubscribeURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(cfg.AppURL)
	}
	if baseURL == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); forwarded != "" {
			scheme = strings.TrimSpace(strings.Split(forwarded, ",")[0])
		}
		host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
		if host == "" {
			host = strings.TrimSpace(r.Host)
		}
		if host == "" {
			host = strings.TrimSpace(r.URL.Host)
		}
		if host != "" {
			baseURL = scheme + "://" + host
		}
	}

	reference := &url.URL{
		Path:     r.URL.Path,
		RawPath:  r.URL.RawPath,
		RawQuery: r.URL.RawQuery,
	}
	if baseURL == "" {
		return reference.String()
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return baseURL
	}
	return parsed.ResolveReference(reference).String()
}

func managedSubscribeDomain(subscribeURL string, r *http.Request) string {
	if parsed, err := url.Parse(subscribeURL); err == nil {
		if host := parsed.Hostname(); host != "" {
			return host
		}
	}
	if parsedHost, _, found := strings.Cut(strings.TrimSpace(r.Host), ":"); found && parsedHost != "" {
		return parsedHost
	}
	return strings.TrimSpace(r.Host)
}

func firstConfiguredSubscribeBaseURL(raw string) string {
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			return part
		}
	}
	return ""
}

func prependLegacySubscribeInfoServers(cfg config.Config, flag string, subscribe usersvc.Subscribe, servers []map[string]any) []map[string]any {
	if !cfg.ShowInfoToServerEnable || strings.TrimSpace(flag) == "" || isSingboxSubscribeFlag(flag) || isSurgeSubscribeFlag(flag) || isSurfboardSubscribeFlag(flag) || len(servers) == 0 {
		return servers
	}

	var template map[string]any
	for _, server := range servers {
		if subscribelink.RawURI(server) == "" {
			template = copyMap(server)
			break
		}
	}
	if template == nil {
		return servers
	}
	infoServers := make([]map[string]any, 0, 3)

	remainingTraffic := subscribe.TransferEnable - subscribe.U - subscribe.D
	if remainingTraffic < 0 {
		remainingTraffic = 0
	}
	infoServers = append(infoServers, cloneSubscribeInfoServer(template, "剩余流量："+formatSubscribeTrafficBytes(remainingTraffic)))

	if subscribe.ResetDay != nil && *subscribe.ResetDay > 0 {
		infoServers = append(infoServers, cloneSubscribeInfoServer(template, fmt.Sprintf("距离下次重置剩余：%d 天", *subscribe.ResetDay)))
	}

	expiredDate := "长期有效"
	if subscribe.ExpiredAt != nil && *subscribe.ExpiredAt > 0 {
		expiredDate = formatSubscribeDate(*subscribe.ExpiredAt)
	}
	infoServers = append(infoServers, cloneSubscribeInfoServer(template, "套餐到期："+expiredDate))

	result := make([]map[string]any, 0, len(infoServers)+len(servers))
	result = append(result, infoServers...)
	result = append(result, servers...)
	return result
}

func cloneSubscribeInfoServer(template map[string]any, name string) map[string]any {
	item := copyMap(template)
	item["name"] = name
	return item
}

func buildV2ServerConfig(cfg config.Config, server nodeapi.ServerRecord, routes []map[string]any) map[string]any {
	protocol := strings.ToLower(strings.TrimSpace(fieldString(server, "protocol")))
	payload := map[string]any{
		"listen_ip":               fieldString(server, "listen_ip"),
		"server_port":             fieldInt64(server, "server_port"),
		"network":                 fieldString(server, "network"),
		"network_settings":        fieldMap(server, "network_settings"),
		"protocol":                protocol,
		"tls":                     fieldInt64(server, "tls"),
		"tls_settings":            normalizeV2TLSettings(fieldMap(server, "tls_settings")),
		"encryption":              fieldString(server, "encryption"),
		"encryption_settings":     fieldMap(server, "encryption_settings"),
		"flow":                    fieldString(server, "flow"),
		"cipher":                  fieldString(server, "cipher"),
		"congestion_control":      fieldString(server, "congestion_control"),
		"zero_rtt_handshake":      fieldBool(server, "zero_rtt_handshake"),
		"up_mbps":                 fieldInt64(server, "up_mbps"),
		"down_mbps":               fieldInt64(server, "down_mbps"),
		"obfs":                    fieldString(server, "obfs"),
		"obfs_password":           fieldString(server, "obfs_password"),
		"padding_scheme":          server.Fields["padding_scheme"],
		"ignore_client_bandwidth": fieldInt64(server, "up_mbps") == 0 && fieldInt64(server, "down_mbps") == 0,
		"base_config": map[string]any{
			"push_interval":             defaultInt64(cfg.ServerPushInterval, 60),
			"pull_interval":             defaultInt64(cfg.ServerPullInterval, 60),
			"node_report_min_traffic":   cfg.ServerNodeReportMinTraffic,
			"device_online_min_traffic": cfg.ServerDeviceOnlineMinTraffic,
		},
		"sensitive_audit": buildSensitiveAuditConfig(cfg),
	}
	if sendThrough := fieldString(server, "send_through"); sendThrough != "" {
		payload["send_through"] = sendThrough
	}

	switch protocol {
	case "juicity", "mieru":
		payload["external_protocol"] = true
		defaultTrafficMode := "observer"
		if protocol == "mieru" {
			defaultTrafficMode = "metrics"
		}
		payload["traffic_mode"] = firstNonEmptyString(fieldString(server, "traffic_mode"), defaultTrafficMode)
		payload["password_mode"] = firstNonEmptyString(fieldString(server, "password_mode"), "uuid")
	}

	if protocol == "mieru" {
		settings := fieldMap(server, "network_settings")
		payload["transport"] = firstNonEmptyString(stringValue(settings["transport"]), "TCP")
		payload["mtu"] = defaultInt64(mapValueInt64(settings["mtu"]), 1400)
		payload["multiplexing"] = stringValue(settings["multiplexing"])
	}

	switch fieldString(server, "cipher") {
	case "2022-blake3-aes-128-gcm":
		payload["server_key"] = nodeapi.ServerKey(fieldInt64(server, "created_at"), 16)
	case "2022-blake3-aes-256-gcm":
		payload["server_key"] = nodeapi.ServerKey(fieldInt64(server, "created_at"), 32)
	}

	if len(routes) > 0 {
		payload["routes"] = routes
	}
	return payload
}

func defaultInt64(value, fallback int64) int64 {
	if value <= 0 {
		return fallback
	}
	return value
}

func normalizeV2TLSettings(values map[string]any) map[string]any {
	if len(values) == 0 {
		return values
	}
	next := cloneMap(values)
	for _, key := range []string{"server_port", "xver"} {
		if value, ok := next[key]; ok && value != nil {
			next[key] = strings.TrimSpace(fmt.Sprint(value))
		}
	}
	return next
}
