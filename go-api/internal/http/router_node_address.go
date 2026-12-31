package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/session"
)

type nodeAddressGroupPayload struct {
	Revision    string                   `json:"revision"`
	FixedHost   *string                  `json:"fixed_host"`
	ID          *json.Number             `json:"id"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Enabled     *json.Number             `json:"enabled"`
	Rules       []nodeAddressRulePayload `json:"rules"`
}

type nodeAddressRulePayload struct {
	ID                 *json.Number `json:"id"`
	Name               string       `json:"name"`
	Host               string       `json:"host"`
	MatchUserIDs       []string     `json:"match_user_ids"`
	MatchUserIDRanges  []string     `json:"match_user_id_ranges"`
	ExtraNodes         []string     `json:"extra_nodes"`
	ExtraNodesPosition string       `json:"extra_nodes_position"`
	Enabled            *json.Number `json:"enabled"`
	Sort               *json.Number `json:"sort"`
}

func handleAddressReport(w http.ResponseWriter, r *http.Request, sessions session.Service, service admin.Service) {
	w.Header().Set("Cache-Control", "private, no-store")
	if _, ok := authenticateRequest(w, r, sessions, true); !ok {
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	reader, ok := service.(interface {
		AddressPage(context.Context, int64, admin.AddressQuery) (any, error)
	})
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	query := r.URL.Query()
	for _, key := range []string{"mode", "rules", "filter", "host", "uid", "probe", "q", "page", "revision", "preview", "fresh", "from", "to"} {
		if len(query[key]) > 1 {
			writeJSON(w, 400, map[string]string{"message": "查询范围重复，请重新选择"})
			return
		}
	}
	for _, key := range []string{"preview", "fresh"} {
		if query.Has(key) && query.Get(key) != "0" && query.Get(key) != "1" {
			writeJSON(w, 400, map[string]string{"message": "预览或刷新参数无效"})
			return
		}
	}
	if len([]rune(query.Get("host"))) > 253 || len([]rune(query.Get("q"))) > 512 {
		writeJSON(w, 400, map[string]string{"message": "入口或搜索内容过长"})
		return
	}
	var id, detail, allocation int64
	for key, val := range map[string]*int64{"id": &id, "rule": &detail, "allocation": &allocation} {
		if !query.Has(key) {
			continue
		}
		v, e := strconv.ParseInt(query.Get(key), 10, 64)
		if e != nil || v < 0 || len(query[key]) != 1 || key == "allocation" && (v == 0 || query.Get("mode") != "members") {
			writeJSON(w, 400, map[string]string{"message": "地址组、规则或分配编号无效"})
			return
		}
		*val = v
	}
	if (id <= 0 && query.Get("mode") != "versions" && query.Get("mode") != "overview" && query.Get("mode") != "carriers") || detail < 0 || id < 0 {
		writeJSON(w, 400, map[string]string{"message": "地址组或规则编号无效"})
		return
	}
	var ruleIDs map[int64]bool
	if query.Has("rules") {
		ruleIDs = make(map[int64]bool)
		for _, s := range strings.Split(query.Get("rules"), ",") {
			rid, e := strconv.ParseInt(s, 10, 64)
			if query.Get("mode") != "members" || detail != 0 || e != nil || rid <= 0 {
				writeJSON(w, 400, map[string]string{"message": "请提供有效的规则编号列表"})
				return
			}
			ruleIDs[rid] = true
		}
	}
	var pageNumber, uid, probe, from, to int64
	for key, val := range map[string]*int64{"page": &pageNumber, "uid": &uid, "probe": &probe, "from": &from, "to": &to} {
		if !query.Has(key) {
			continue
		}
		v, e := strconv.ParseInt(query.Get(key), 10, 64)
		if e != nil || v < 0 || key == "page" && v > 10000000 {
			writeJSON(w, 400, map[string]string{"message": "页码、用户、探针或时间范围无效"})
			return
		}
		*val = v
	}
	page := int(pageNumber)
	report, err := reader.AddressPage(r.Context(), id, admin.AddressQuery{
		From: from, To: to, Page: page, Rule: detail, RuleIDs: ruleIDs, User: uid, Probe: probe,
		Mode: query.Get("mode"), Filter: query.Get("filter"), Host: query.Get("host"), Search: query.Get("q"),
		Allocation: allocation, Revision: query.Get("revision"), Preview: query.Get("preview") == "1", Fresh: query.Get("fresh") == "1",
	})
	if err != nil {
		handleAdminError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": report})
}

func handleAdminNodeAddressGroupFetch(w http.ResponseWriter, r *http.Request, sessionService session.Service, adminService admin.Service) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if _, ok := authenticateRequest(w, r, sessionService, true); !ok {
		return true
	}
	if adminService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "admin service unavailable"})
		return true
	}

	inputs, err := readInputs(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return true
	}
	var id *int64
	if raw := strings.TrimSpace(inputs["id"]); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "地址组不存在"})
			return true
		}
		id = &value
	}

	data, err := adminService.ListNodeAddressGroups(r.Context(), id)
	if err != nil {
		return handleAdminError(w, err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
	return true
}

func handleAdminNodeAddressGroupSave(w http.ResponseWriter, r *http.Request, sessionService session.Service, adminService admin.Service) bool {
	identity, ok := authenticateRequest(w, r, sessionService, true)
	if !ok {
		return true
	}
	if adminService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "admin service unavailable"})
		return true
	}

	var payload nodeAddressGroupPayload
	if err := readJSONBody(r, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return true
	}
	r = r.WithContext(admin.WithAddressActor(r.Context(), identity.ID))
	inputs, err := readInputs(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return true
	}
	if payload.ID == nil {
		payload.ID = jsonNumberFromInput(inputs, "id")
	}
	if strings.TrimSpace(payload.Name) == "" {
		payload.Name = strings.TrimSpace(inputs["name"])
	}
	if strings.TrimSpace(payload.Description) == "" {
		payload.Description = strings.TrimSpace(inputs["description"])
	}
	if payload.Enabled == nil {
		payload.Enabled = jsonNumberFromInput(inputs, "enabled")
	}

	r = r.WithContext(admin.WithAddressRevision(r.Context(), payload.Revision))
	if inputs["toggle_only"] == "1" && payload.ID != nil && payload.Enabled != nil {
		id, e := payload.ID.Int64()
		enabled, e2 := payload.Enabled.Int64()
		svc, has := adminService.(interface {
			ToggleAddress(context.Context, int64, int64) error
		})
		if !has || e != nil || e2 != nil || id < 1 || (enabled != 0 && enabled != 1) {
			writeJSON(w, 400, map[string]string{"message": "状态无效"})
			return true
		}
		if err := svc.ToggleAddress(r.Context(), id, enabled); err != nil {
			return handleAdminError(w, err)
		}
		writeJSON(w, 200, map[string]bool{"data": true})
		return true
	}
	req, ok := buildNodeAddressGroupSaveRequest(w, payload)
	if !ok {
		return true
	}
	saved, err := adminService.SaveNodeAddressGroup(r.Context(), req)
	if err != nil {
		return handleAdminError(w, err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": saved})
	return true
}

func handleAdminNodeAddressGroupDrop(w http.ResponseWriter, r *http.Request, sessionService session.Service, adminService admin.Service) bool {
	identity, ok := authenticateRequest(w, r, sessionService, true)
	if !ok {
		return true
	}
	if adminService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "admin service unavailable"})
		return true
	}

	r = r.WithContext(admin.WithAddressActor(r.Context(), identity.ID))
	inputs, err := readInputs(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return true
	}
	id, err := strconv.ParseInt(strings.TrimSpace(inputs["id"]), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "地址组不存在"})
		return true
	}

	deleted, err := adminService.DeleteNodeAddressGroup(admin.WithAddressRevision(r.Context(), inputs["revision"]), id)
	if err != nil {
		return handleAdminError(w, err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": deleted})
	return true
}

func buildNodeAddressGroupSaveRequest(w http.ResponseWriter, payload nodeAddressGroupPayload) (admin.NodeAddressGroupSaveRequest, bool) {
	id, err := jsonNumberToInt64Pointer(payload.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "地址组格式不正确"})
		return admin.NodeAddressGroupSaveRequest{}, false
	}
	enabled, err := jsonNumberToInt64Pointer(payload.Enabled)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "启用状态格式不正确"})
		return admin.NodeAddressGroupSaveRequest{}, false
	}

	req := admin.NodeAddressGroupSaveRequest{
		Revision:    payload.Revision,
		ID:          id,
		Name:        payload.Name,
		Description: payload.Description,
		FixedHost:   payload.FixedHost,
		Enabled:     enabled,
		Rules:       make([]admin.NodeAddressRuleSaveRequest, 0, len(payload.Rules)),
	}
	for _, item := range payload.Rules {
		rule, ok := buildNodeAddressRuleSaveRequest(w, item)
		if !ok {
			return admin.NodeAddressGroupSaveRequest{}, false
		}
		req.Rules = append(req.Rules, rule)
	}
	return req, true
}

func buildNodeAddressRuleSaveRequest(w http.ResponseWriter, item nodeAddressRulePayload) (admin.NodeAddressRuleSaveRequest, bool) {
	id, err := jsonNumberToInt64Pointer(item.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "规则格式不正确"})
		return admin.NodeAddressRuleSaveRequest{}, false
	}
	enabled, err := jsonNumberToInt64Pointer(item.Enabled)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "规则启用状态格式不正确"})
		return admin.NodeAddressRuleSaveRequest{}, false
	}
	sortValue, err := jsonNumberToInt64Pointer(item.Sort)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "排序格式不正确"})
		return admin.NodeAddressRuleSaveRequest{}, false
	}

	return admin.NodeAddressRuleSaveRequest{
		ID:                 id,
		Name:               item.Name,
		Host:               item.Host,
		MatchUserIDs:       item.MatchUserIDs,
		MatchUserIDRanges:  item.MatchUserIDRanges,
		ExtraNodes:         item.ExtraNodes,
		ExtraNodesPosition: item.ExtraNodesPosition,
		Enabled:            enabled,
		Sort:               sortValue,
	}, true
}
func handleEntryOperations(w http.ResponseWriter, r *http.Request, sessions session.Service, service admin.Service) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := authenticateRequest(w, r, sessions, true)
	if !ok {
		return
	}
	svc, ok := service.(interface {
		EntryBoard(context.Context, int64, int64, int64) (admin.EntryBoard, error)
		ManageEntry(context.Context, admin.EntryCommand) (admin.EntryResult, error)
	})
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ctx := admin.WithAddressActor(r.Context(), actor.ID)
	var response any
	var err error
	switch r.Method {
	case http.MethodGet:
		var ids [3]int64
		query := r.URL.Query()
		for _, k := range []string{"address", "group", "before", "search", "events_only", "detail_only"} {
			if len(query[k]) > 1 {
				writeJSON(w, 400, map[string]string{"message": "分配范围重复，请重新选择"})
				return
			}
		}
		for i, k := range []string{"address", "group", "before"} {
			v := query.Get(k)
			if v == "" {
				continue
			}
			ids[i], err = strconv.ParseInt(v, 10, 64)
			if err != nil || ids[i] < 0 {
				writeJSON(w, 400, map[string]string{"message": "查询参数无效"})
				return
			}
		}
		events, detail := query.Get("events_only"), query.Get("detail_only")
		if (events != "" && events != "0" && events != "1") || (detail != "" && detail != "0" && detail != "1") ||
			(events == "1" && ids[1] != 0) || (detail == "1" && (ids[1] == 0 || ids[2] != 0 || query.Get("search") != "")) {
			writeJSON(w, 400, map[string]string{"message": "分配详情与事件范围不可混用"})
			return
		}
		ctx = admin.WithEntrySearch(ctx, query.Get("search"))
		if events == "1" {
			ctx = admin.WithEventsOnly(ctx)
		}
		if detail == "1" {
			ctx = admin.WithEntryDetail(ctx)
		}
		response, err = svc.EntryBoard(ctx, ids[0], ids[1], ids[2])
	case http.MethodPost:
		var cmd admin.EntryCommand
		if !decodeStrictDNSFailoverJSON(w, r, &cmd) {
			return
		}
		if cmd.Action == "deleteUnused" && (cmd.Mode == "preview" || cmd.Mode == "apply") {
			// Two full projections can outlast the server's 15s default. Bound
			// the transaction separately and reserve time to send the result.
			// Unwrap only here, leaving other handlers and logging unchanged.
			dst := w
			if recorder, ok := w.(*statusRecorder); ok {
				dst = recorder.ResponseWriter
			}
			deadline := time.Now().Add(45 * time.Second)
			control := http.NewResponseController(dst)
			if e := control.SetWriteDeadline(deadline.Add(5 * time.Second)); e != nil && !errors.Is(e, http.ErrNotSupported) {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"message": "无法准备删除核对，请稍后重试"})
				return
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, deadline)
			defer cancel()
		}
		response, err = svc.ManageEntry(ctx, cmd)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err != nil {
		if errors.Is(err, admin.ErrDNSProbeInvalidRequest) || errors.Is(err, admin.ErrInvestigationBusy) {
			writeJSON(w, 400, map[string]string{"message": err.Error()})
		} else {
			writeJSON(w, 500, map[string]string{"message": "入口核对失败，未确认提交结果，请刷新变更记录"})
		}
		return
	}
	writeJSON(w, 200, map[string]any{"data": response})
}

func handleAddressManagement(w http.ResponseWriter, r *http.Request, sessions session.Service, service admin.Service) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := authenticateRequest(w, r, sessions, true)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	svc, ok := service.(interface {
		ManageAddress(context.Context, admin.AddressCommand) (admin.AddressPlan, error)
	})
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var cmd admin.AddressCommand
	if err := readJSONBody(r, &cmd); err != nil {
		writeJSON(w, 400, map[string]string{"message": "地址操作参数无效"})
		return
	}
	response, err := svc.ManageAddress(admin.WithAddressActor(r.Context(), actor.ID), cmd)
	if err != nil {
		writeJSON(w, 400, map[string]string{"message": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"data": response})
}
