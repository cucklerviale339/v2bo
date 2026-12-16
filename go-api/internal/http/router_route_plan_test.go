package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
	"forest/go-api/internal/session"
)

type planAPIFake struct {
	*fakeDNSAdminService
	reads, writes, modeReads int
	last                     admin.RouteQuery
	action                   admin.RouteCommand
	fail                     error
}

func (f *planAPIFake) RoutePlanActive(context.Context) (bool, error) {
	f.modeReads++
	return true, f.fail
}
func (f *planAPIFake) RoutePlanRead(_ context.Context, kind string, q admin.RouteQuery) (any, error) {
	f.reads++
	f.last = q
	return map[string]any{"kind": kind}, f.fail
}
func (f *planAPIFake) ManageRoutes(_ context.Context, c admin.RouteCommand) (admin.RouteResult, error) {
	f.writes++
	f.action = c
	return admin.RouteResult{Action: c.Action}, f.fail
}
func planAPI(s session.Service, f *planAPIFake) http.Handler {
	return NewRouter(config.Config{AdminPath: "control"}, WithSessionService(s), WithAdminService(f))
}

const planAPIRoot = "/api/v1/control/server/routePlan/"

func TestRoutePlanRechecksCurrentAdministrator(t *testing.T) {
	f := &planAPIFake{fakeDNSAdminService: &fakeDNSAdminService{}}
	for _, s := range []session.Service{
		onlineRevokedSession{},
		&fakeSessionService{authErr: session.ErrUnauthorized},
		&fakeSessionService{},
		&fakeSessionService{user: &session.Identity{ID: 42, IsStaff: 1}},
		&fakeSessionService{user: &session.Identity{ID: 0, IsAdmin: 1}},
	} {
		handler := planAPI(s, f)
		for _, p := range []string{"state", "board", "migration", "members", "change", "selection", "command"} {
			method := "GET"
			if p == "command" || p == "selection" {
				method = "POST"
			}
			r := dnsFailoverRequest(handler, method, planAPIRoot+p, `{"mode":"preview","action":"automatic"}`)
			if r.Code != 403 || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("%s %d", p, r.Code)
			}
		}
	}
	if f.reads+f.writes+f.modeReads != 0 {
		t.Fatal("unauthorized read or write")
	}
}

func TestRoutePlanSelectionIsStrictAndReadOnly(t *testing.T) {
	f := &planAPIFake{fakeDNSAdminService: &fakeDNSAdminService{}}
	h := planAPI(&fakeSessionService{user: &session.Identity{ID: 42, IsAdmin: 1}}, f)
	path := planAPIRoot + "selection"
	if r := dnsFailoverRequest(h, "GET", path, ""); r.Code != 405 {
		t.Fatal(r.Code)
	}
	for _, body := range []string{
		`{"address":1,"items":["5"]}`, `{"address":1,"valid":true,"items":[]}`,
		`{"address":0,"valid":false,"items":["5"]}`, `{"address":1,"valid":true,"items":["5"],"group":5}`,
		`{"address":1,"valid":false,"items":[5]}`, `{"address":1,"valid":true,"items":["5"]}{}`,
	} {
		if r := dnsFailoverRequest(h, "POST", path, body); r.Code != 400 || f.reads != 0 || f.writes != 0 {
			t.Fatal(r.Code, body)
		}
	}
	r := dnsFailoverRequest(h, "POST", path, `{"address":1,"valid":true,"items":["5","user@example.invalid"]}`)
	if r.Code != 200 || f.reads != 1 || f.writes != 0 || f.last.Address != 1 || !f.last.Valid || len(f.last.Selection) != 2 || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
		t.Fatal(r.Code, f.last)
	}
}

func TestRoutePlanReadAndWriteContracts(t *testing.T) {
	f := &planAPIFake{fakeDNSAdminService: &fakeDNSAdminService{}}
	s := &fakeSessionService{user: &session.Identity{ID: 42, IsAdmin: 1}}
	h := planAPI(s, f)
	for _, v := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "command", "", 405}, {"POST", "state", "{}", 405}, {"GET", "invalid", "", 404},
		{"GET", "members?address=1&unbound=true", "", 400}, {"GET", "members?group=-1", "", 400}, {"GET", "members?user=15&user=20", "", 400}, {"GET", "members?hours=large", "", 400},
		{"POST", "command", "null", 400}, {"POST", "command", `{"mode":"apply","action":"move"}{}`, 400},
		{"POST", "command", `{"mode":"preview","action":"automatic","actor":99}`, 400},
		{"POST", "command", `{"mode":"preview","action":"move","evidence":"forged"}`, 400},
		{"POST", "command", `{"mode":"preview","action":"move","users":[1.2]}`, 400},
		{"POST", "command", `{"mode":"force","action":"move"}`, 400},
	} {
		r := dnsFailoverRequest(h, v.method, planAPIRoot+v.path, v.body)
		if r.Code != v.code || f.reads+f.writes != 0 {
			t.Fatalf("%s %d want %d", v.path, r.Code, v.code)
		}
	}
	req := httptest.NewRequest("POST", planAPIRoot+"command", strings.NewReader(`{"mode":"preview","action":"automatic"}`))
	req.Header.Set("Authorization", "Bearer good")
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 415 || f.writes != 0 {
		t.Fatal(w.Code)
	}
	r := dnsFailoverRequest(h, "GET", planAPIRoot+"members?user=15&address=1&valid=1&ua=", "")
	if r.Code != 200 || f.reads != 1 || !s.lastRequireAdmin || f.last.User != 15 || f.last.Address != 1 || !f.last.Valid || f.last.UA == nil || *f.last.UA != "" {
		t.Fatal(r.Code, f.last)
	}
	r = dnsFailoverRequest(h, "POST", planAPIRoot+"command", `{"mode":"preview","action":"move","address":1,"users":[15],"target":28}`)
	if r.Code != 200 || f.writes != 1 || f.action.Mode != "preview" || f.action.Target != 28 || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
		t.Fatal(r.Code, f.action)
	}
	f.fail = errors.New("postgres: detail-not-for-clients")
	if r = dnsFailoverRequest(h, "GET", planAPIRoot+"board", ""); r.Code != 500 || strings.Contains(r.Body.String(), "detail-not-for-clients") {
		t.Fatal(r.Code)
	}
	f.fail = admin.ErrInvestigationBusy
	if r = dnsFailoverRequest(h, "GET", planAPIRoot+"board", ""); r.Code != 409 {
		t.Fatal(r.Code)
	}
}

func TestRoutePlanRetiredEditorsUnavailable(t *testing.T) {
	f := &planAPIFake{fakeDNSAdminService: &fakeDNSAdminService{}}
	s := &fakeSessionService{user: &session.Identity{ID: 42, IsAdmin: 1}}
	h := planAPI(s, f)
	for _, path := range []string{"/server/insider/save", "/server/insider/drop", "/server/address/operations", "/server/vmess/save", "/server/manage/updateHost", "/dns-failover/dispatch-investigation/apply", "/dns-failover/dispatch-auto-split"} {
		r := dnsFailoverRequest(h, "POST", "/api/v1/control"+path, "{}")
		if r.Code != 409 || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
			t.Fatal(path, r.Code)
		}
	}
	f.fail = errors.New("configuration unavailable")
	if r := dnsFailoverRequest(h, "POST", "/api/v1/control/server/address/operations", "{}"); r.Code != 503 {
		t.Fatal(r.Code)
	}
}
