package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/huaweidns"
	"forest/go-api/internal/session"
)

func handleAdminHuaweiDNS(w http.ResponseWriter, r *http.Request, sessions session.Service, service admin.DNSManagementService, path string) {
	w.Header().Set("Cache-Control", "no-store")
	var method string
	switch path {
	case "config", "domain/list", "record/list", "record/lines":
		method = http.MethodGet
	case "config/save", "config/test", "record/save", "record/status", "record/delete":
		method = http.MethodPost
	default:
		http.NotFound(w, r)
		return
	}
	if !requireHTTPMethod(w, r, method) {
		return
	}
	identity, ok := authenticateSupportSession(w, r, sessions, true)
	if !ok || !subscribeGuardAuthenticated(w, r, identity.ID) {
		return
	}
	svc, ok := service.(admin.HuaweiDNSService)
	if !ok {
		handleAdminError(w, admin.ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	respond := func(value any, err error) {
		if err != nil {
			code := http.StatusBadRequest
			switch {
			case errors.Is(err, huaweidns.ErrChanged):
				code = http.StatusConflict
			case errors.Is(err, huaweidns.ErrUnknown):
				code = http.StatusBadGateway
			}
			writeJSON(w, code, map[string]any{"message": err.Error()})
			return
		}
		switch value.(type) {
		case huaweidns.Page[huaweidns.Zone], huaweidns.Page[huaweidns.Record], huaweidns.Lines:
			writeJSON(w, http.StatusOK, value)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"data": value})
		}
	}
	switch path {
	case "config":
		respond(svc.GetHuaweiDNSConfig())
		return
	case "config/test", "config/save":
		var cfg admin.HuaweiDNSConfigRequest
		if !decodeSupportJSON(w, r, &cfg) {
			return
		}
		if path == "config/test" {
			respond(true, svc.TestHuaweiDNSConfig(ctx, cfg))
		} else {
			respond(svc.SaveHuaweiDNSConfig(ctx, cfg))
		}
		return
	}
	client, err := svc.HuaweiDNS()
	if err != nil {
		respond(nil, err)
		return
	}
	if method == http.MethodGet {
		args := r.URL.Query()
		query := huaweidns.Query{
			ZoneID: args.Get("domain_id"), Domain: args.Get("domain"),
			Keyword: args.Get("keyword"), Type: args.Get("record_type"), SearchBy: args.Get("search_by"),
			Current: 1, PageSize: 20,
		}
		if args.Has("current") {
			query.Current, _ = strconv.ParseInt(args.Get("current"), 10, 64)
		}
		if args.Has("page_size") {
			query.PageSize, _ = strconv.ParseInt(args.Get("page_size"), 10, 64)
		}
		switch path {
		case "domain/list":
			respond(client.Zones(ctx, query))
		case "record/list":
			respond(client.Records(ctx, query))
		case "record/lines":
			respond(client.Lines(ctx, query.ZoneID, query.Domain))
		}
		return
	}
	switch path {
	case "record/save":
		var req huaweidns.SaveRequest
		if decodeSupportJSON(w, r, &req) {
			respond(client.Save(ctx, req))
		}
	case "record/delete":
		var req huaweidns.Reference
		if decodeSupportJSON(w, r, &req) {
			respond(client.Delete(ctx, req))
		}
	case "record/status":
		var req huaweidns.StatusRequest
		if decodeSupportJSON(w, r, &req) {
			respond(client.SetStatus(ctx, req))
		}
	}
}
