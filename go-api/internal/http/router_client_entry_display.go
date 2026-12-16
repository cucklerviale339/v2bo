package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"forest/go-api/internal/admin"
)

type clientEntryModeReader interface {
	RoutePlanActive(context.Context) (bool, error)
}

func clientEntryAdminMode(w http.ResponseWriter, r *http.Request, service admin.Service) (bool, bool) {
	disableResponseCache(w)
	reader, ok := service.(clientEntryModeReader)
	if !ok {
		return false, true
	} // Legacy service implementations have no route plan.
	active, err := reader.RoutePlanActive(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"message": "暂时无法读取下发模式，请稍后重试"})
		return false, false
	}
	return active, true
}

func rejectClientEntrySource(w http.ResponseWriter) bool {
	writeJSON(w, http.StatusConflict, map[string]string{"message": "客户端分组只管理展示和节点关联。历史地址和远程来源已停用，请刷新后台。"})
	return true
}

// Allowlist the new response shape. No raw source settings or computed
// effective address can reach an editor in the new mode.
func displayClientEntryGroup(group admin.ClientEntryGroupRecord) map[string]any {
	members := group.Members
	if members == nil {
		members = []admin.ClientEntryGroupMemberRecord{}
	}
	return map[string]any{
		"id": group.ID, "code": group.Code, "name": group.Name, "display_name": group.DisplayName,
		"show": group.Show, "hide_member_nodes": group.HideMemberNodes, "members": members,
		"legacy_source_count": admin.ClientEntrySourceCount(group),
	}
}

// An old form with an empty match list can erase the only historical source.
// Accept the entire presentation state explicitly, even for an empty group.
func saveDisplayClientEntry(w http.ResponseWriter, r *http.Request, service admin.Service) bool {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return true
	}
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		return rejectClientEntrySource(w)
	}
	for key := range r.URL.Query() {
		if key != "auth_data" {
			return rejectClientEntrySource(w)
		}
	}
	var body struct {
		Auth            json.RawMessage `json:"auth_data"`
		ID              *int64          `json:"id"`
		Code            string          `json:"code"`
		Name            string          `json:"name"`
		DisplayName     string          `json:"display_name"`
		HideMemberNodes *bool           `json:"hide_member_nodes"`
		Show            *int64          `json:"show"`
		Members         []struct {
			ServerType string `json:"server_type"`
			ServerID   int64  `json:"server_id"`
			Sort       *int64 `json:"sort"`
		} `json:"members"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return rejectClientEntrySource(w)
	}
	body.Code = strings.TrimSpace(body.Code)
	body.Name = strings.TrimSpace(body.Name)
	body.DisplayName = strings.TrimSpace(body.DisplayName)
	if body.ID != nil && (*body.ID <= 0 || body.Code == "") || body.Code == forestExtraCode ||
		body.Show == nil || (*body.Show != 0 && *body.Show != 1) || body.HideMemberNodes == nil ||
		body.Name == "" || body.DisplayName == "" || body.Members == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "请核对客户端分组名称、展示选项和完整的节点关联"})
		return true
	}
	if body.Code == "" {
		// Display names can be repeated or contain only non-ASCII characters.
		// The generated provider identifier stays fixed across future edits.
		body.Code = "client-" + strings.ToLower(rand.Text())
	}
	req := admin.ClientEntryGroupSaveRequest{
		ID: body.ID, Code: body.Code, Name: body.Name, DisplayName: body.DisplayName,
		HideMemberNodes: *body.HideMemberNodes, Show: body.Show, Strategy: fixedClientEntryStrategy,
		Members: make([]admin.ClientEntryGroupMemberSaveRequest, 0, len(body.Members)),
	}
	for _, m := range body.Members {
		kind := strings.TrimSpace(m.ServerType)
		if _, ok := managedServerRouterTypes[kind]; !ok || m.ServerID <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": "节点关联无效，请刷新后重试"})
			return true
		}
		req.Members = append(req.Members, admin.ClientEntryGroupMemberSaveRequest{ServerType: kind, ServerID: m.ServerID, Sort: m.Sort})
	}
	saved, err := service.SaveClientEntryGroup(r.Context(), req)
	if err != nil {
		if errors.Is(err, admin.ErrClientEntryHistory) || errors.Is(err, admin.ErrClientEntryChanged) {
			writeJSON(w, http.StatusConflict, map[string]string{"message": err.Error()})
			return true
		}
		return handleAdminError(w, err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": saved})
	return true
}
