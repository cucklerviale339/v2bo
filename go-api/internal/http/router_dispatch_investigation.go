package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"forest/go-api/internal/admin"
)

type investigationService interface {
	GetInvestigation(context.Context, int64) (admin.InvestigationView, error)
	SaveInvestigation(context.Context, admin.InvestigationSettings) error
	EditInvestigation(context.Context, admin.InvestigationEdit) error
	ConfirmInvestigation(context.Context, admin.InvestigationAction) error
	TriggerInvestigation(context.Context, admin.InvestigationAction) error
}

func handleInvestigation(w http.ResponseWriter, r *http.Request, service admin.Service, path string) {
	w.Header().Set("Cache-Control", "private, no-store")
	edit := path == "dispatch-investigation/groups"
	action := path == "dispatch-investigation/confirm" || path == "dispatch-investigation/trigger" || path == "dispatch-investigation/release"
	if (action && r.Method != http.MethodPost) || (edit && r.Method != http.MethodPut) || (!action && !edit && r.Method != http.MethodPut && r.Method != http.MethodGet) {
		if action {
			w.Header().Set("Allow", "POST")
		} else if edit {
			w.Header().Set("Allow", "PUT")
		} else {
			w.Header().Set("Allow", "GET, PUT")
		}
		writeJSON(w, 405, map[string]any{"message": "不支持此请求"})
		return
	}
	s, ok := service.(investigationService)
	if !ok {
		writeJSON(w, 503, map[string]any{"message": "入口筛选服务暂不可用"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var err error
	if path == "dispatch-investigation/release" {
		var req admin.InvestigationRelease
		if !decodeStrictDNSFailoverJSON(w, r, &req) {
			return
		}
		releaser, ok := service.(interface {
			ReleaseInvestigation(context.Context, admin.InvestigationRelease) error
		})
		if !ok {
			writeJSON(w, 503, map[string]any{"message": "全站入口管理暂不可用"})
			return
		}
		err = releaser.ReleaseInvestigation(ctx, req)
	} else if action {
		var req admin.InvestigationAction
		if !decodeStrictDNSFailoverJSON(w, r, &req) {
			return
		}
		if path == "dispatch-investigation/confirm" {
			err = s.ConfirmInvestigation(ctx, req)
		} else {
			err = s.TriggerInvestigation(ctx, req)
		}
	} else if edit {
		var req admin.InvestigationEdit
		if !decodeStrictDNSFailoverJSON(w, r, &req) {
			return
		}
		err = s.EditInvestigation(ctx, req)
	} else if r.Method == http.MethodPut {
		var req admin.InvestigationSettings
		if !decodeStrictDNSFailoverJSON(w, r, &req) {
			return
		}
		err = s.SaveInvestigation(ctx, req)
	}
	if err != nil {
		code := 500
		message := "保存失败，请刷新后重试"
		if errors.Is(err, admin.ErrDNSProbeInvalidRequest) {
			code = 400
			message = err.Error()
		} else if errors.Is(err, admin.ErrInvestigationBusy) {
			code = http.StatusConflict
			message = err.Error()
			w.Header().Set("Retry-After", "2")
		} else {
			log.Printf("Entry investigation request failed action=%s: %v", path, err)
			if errors.Is(err, context.DeadlineExceeded) {
				code = http.StatusGatewayTimeout
				message = "处理请求超时，请刷新分组状态后重试"
			}
		}
		writeJSON(w, code, map[string]any{"message": message})
		return
	}
	// A completed write must not be reported as failed just because
	// refreshing unrelated history or cached monitor data times out.
	if (edit || action || r.Method == http.MethodPut) && r.URL.Query().Get("ack") == "1" {
		writeJSON(w, 200, map[string]any{"data": map[string]bool{"saved": true}})
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Has("allocation") {
		id, e := strconv.ParseInt(r.URL.Query().Get("allocation"), 10, 64)
		if e != nil || id <= 0 || len(r.URL.Query()["allocation"]) != 1 {
			writeJSON(w, 400, map[string]string{"message": "请选择有效分配"})
			return
		}
		reader, ok := s.(interface {
			GetInvestigationAllocation(context.Context, int64) (admin.InvestigationView, error)
		})
		if !ok {
			writeJSON(w, 503, map[string]string{"message": "分配读取服务暂不可用"})
			return
		}
		view, e := reader.GetInvestigationAllocation(ctx, id)
		if e != nil {
			handleAdminError(w, e)
			return
		}
		writeJSON(w, 200, map[string]any{"data": view})
		return
	}
	page := int64(1)
	if raw := r.URL.Query().Get("page"); raw != "" {
		page, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || page < 1 || page > 100000 {
			writeJSON(w, 400, map[string]any{"message": "页码无效"})
			return
		}
	}
	category := r.URL.Query().Get("category")
	if category != "" && category != "all" && category != "screening" && category != "lifecycle" && category != "management" {
		writeJSON(w, 400, map[string]any{"message": "历史分类无效"})
		return
	}
	var view admin.InvestigationView
	if r.Method == http.MethodGet && r.URL.Query().Get("scope") == "entry" {
		reader, ok := s.(interface {
			GetEntryHistory(context.Context, int64, string) (admin.InvestigationView, error)
		})
		if !ok {
			writeJSON(w, 503, map[string]string{"message": "入口历史读取服务暂不可用"})
			return
		}
		if category == "" {
			category = "all"
		}
		view, err = reader.GetEntryHistory(ctx, page, category)
	} else if categorized, ok := s.(interface {
		GetInvestigationCategory(context.Context, int64, string) (admin.InvestigationView, error)
	}); ok && category != "" {
		view, err = categorized.GetInvestigationCategory(ctx, page, category)
	} else {
		view, err = s.GetInvestigation(ctx, page)
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"message": "入口筛选数据读取失败"})
		return
	}
	writeJSON(w, 200, map[string]any{"data": view})
}
