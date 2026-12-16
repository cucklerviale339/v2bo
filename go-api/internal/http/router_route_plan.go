package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/session"
	"github.com/jackc/pgx/v5/pgconn"
)

type routePlanService interface {
	RoutePlanActive(context.Context) (bool, error)
	RoutePlanRead(context.Context, string, admin.RouteQuery) (any, error)
	ManageRoutes(context.Context, admin.RouteCommand) (admin.RouteResult, error)
}

const routePath = "/server/routePlan/"

func retiredRoutePath(path string) bool {
	if path == "/server/manage/updateHost" || strings.HasPrefix(path, "/dns-failover/dispatch-auto-split") || strings.HasPrefix(path, "/dns-failover/dispatch-investigation") {
		return true
	}
	if strings.HasPrefix(path, "/server/address/") {
		return path != "/server/address/fetch"
	}
	if path == "/server/insider/save" || path == "/server/insider/drop" {
		return true
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 3 || parts[0] != "server" {
		return false
	}
	_, ok := managedServerRouterTypes[strings.TrimSpace(parts[1])]
	switch strings.TrimSpace(parts[2]) {
	case "save", "drop", "copy", "update":
		return ok
	}
	return false
}

func rejectRetiredRoute(w http.ResponseWriter, r *http.Request, service admin.Service, sessions session.Service, path string) bool {
	svc, ok := service.(routePlanService)
	if !ok || !retiredRoutePath(path) {
		return false
	}
	if _, ok := authenticateRequest(w, r, sessions, true); !ok {
		return true
	}
	active, err := svc.RoutePlanActive(r.Context())
	if err != nil {
		writeJSON(w, 503, map[string]string{"message": "暂时无法读取下发模式"})
		return true
	}
	if !active {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusConflict, map[string]string{"message": "旧分配操作已停用。请前往节点管理、内鬼管理或备用监控的谁是卧底重新预览。"})
	return true
}

func parseRouteQuery(values url.Values) (admin.RouteQuery, error) {
	var q admin.RouteQuery
	for _, v := range values {
		if len(v) != 1 {
			return q, errors.New("同一查询参数不能重复")
		}
	}
	for name, ptr := range map[string]*int64{"address": &q.Address, "group": &q.Group, "rule": &q.Rule, "user": &q.User, "id": &q.Change} {
		if v := values.Get(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return q, errors.New("编号格式不正确")
			}
			*ptr = n
		}
	}
	for name, ptr := range map[string]*int{"page": &q.Page, "size": &q.Size, "hours": &q.Hours} {
		if v := values.Get(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil || n < 0 {
				return q, errors.New("分页或时间范围无效")
			}
			*ptr = int(n)
		}
	}
	on := func(key string) bool { v := values.Get(key); return v == "1" || v == "true" }
	q.All = on("all")
	q.History = on("history")
	q.Valid = on("valid")
	q.Unbound = on("unbound")
	if q.Unbound && q.Address != 0 {
		return q, errors.New("未绑定查询不能同时指定范围")
	}
	q.Filter = values.Get("filter")
	q.Search = values.Get("q")
	q.Source = values.Get("source")
	q.Host = values.Get("host")
	if values.Has("ua") {
		ua := values.Get("ua")
		q.UA = &ua
	}
	if len(q.Host) > 255 || len(q.Search) > 16384 || len(values.Get("ua")) > 1024 {
		return q, errors.New("搜索内容过长")
	}
	return q, nil
}
func handleRoutePlan(w http.ResponseWriter, r *http.Request, sessions session.Service, service admin.Service, kind string) {
	w.Header().Set("Cache-Control", "private, no-store")
	// A demoted administrator or a just-closed session must not be able
	// to commit an earlier preview using the normal identity cache.
	actor, ok := authenticateSupportSession(w, r, sessions, true)
	if !ok {
		return
	}
	if actor.ID <= 0 {
		handleSessionError(w, session.ErrUnauthorized)
		return
	}
	if !subscribeGuardAuthenticated(w, r, actor.ID) {
		return
	}
	svc, ok := service.(routePlanService)
	if !ok {
		writeJSON(w, 503, map[string]string{"message": "分组管理暂不可用"})
		return
	}
	var result any
	var err error
	if kind == "command" || kind == "selection" {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"message": "请使用 JSON 格式提交分组操作"})
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
		decoder.DisallowUnknownFields()
		decoder.UseNumber()
		if kind == "selection" {
			var list struct {
				Feedback bool     `json:"feedback"`
				Address  int64    `json:"address"`
				Valid    *bool    `json:"valid"`
				Items    []string `json:"items"`
			}
			if r.URL.RawQuery != "" || decoder.Decode(&list) != nil || decoder.Decode(&struct{}{}) != io.EOF || list.Address < 0 || (list.Address == 0) != list.Feedback || list.Valid == nil || len(list.Items) < 1 || len(list.Items) > 50000 {
				writeJSON(w, 400, map[string]string{"message": "请核对名单、节点范围与订阅筛选，最多 50,000 项"})
				return
			}
			result, err = svc.RoutePlanRead(r.Context(), kind, admin.RouteQuery{Feedback: list.Feedback, Address: list.Address, Valid: *list.Valid, Selection: list.Items})
		} else {
			var cmd admin.RouteCommand
			if err = decoder.Decode(&cmd); err != nil || decoder.Decode(&struct{}{}) != io.EOF || cmd.Action == "" || (cmd.Mode != "preview" && cmd.Mode != "apply") {
				writeJSON(w, 400, map[string]string{"message": "请核对操作参数及成员编号"})
				return
			}
			result, err = svc.ManageRoutes(admin.WithAddressActor(r.Context(), actor.ID), cmd)
		}
	} else {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		var q admin.RouteQuery
		switch kind {
		case "state", "board", "members", "migration", "change":
		default:
			writeJSON(w, 404, map[string]string{"message": "不存在的下发查询"})
			return
		}
		values, parseErr := url.ParseQuery(r.URL.RawQuery)
		if parseErr != nil {
			writeJSON(w, 400, map[string]string{"message": "查询格式无效"})
			return
		}
		if q, err = parseRouteQuery(values); err == nil {
			result, err = svc.RoutePlanRead(r.Context(), kind, q)
		}
	}
	if err != nil {
		status := 400
		msg := err.Error()
		var pg *pgconn.PgError
		switch {
		case errors.As(err, &pg):
			status = 409
			msg = "数据或关联状态发生变化，请刷新后重新预览"
		case errors.Is(err, admin.ErrInvestigationBusy), errors.Is(err, context.DeadlineExceeded), errors.Is(err, sql.ErrConnDone):
			status = 409
			msg = "其他操作尚未完成，请稍后重新预览"
		case strings.Contains(msg, "SQLSTATE"), strings.Contains(msg, "sql:"), strings.Contains(msg, "failed to connect"), strings.Contains(msg, "postgres:"):
			status = 500
			msg = "读取或保存分组数据失败，请稍后重试"
		}
		writeJSON(w, status, map[string]string{"message": msg})
		return
	}
	writeJSON(w, 200, map[string]any{"data": result})
}
