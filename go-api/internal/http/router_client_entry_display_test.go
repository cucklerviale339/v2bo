package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
	"forest/go-api/internal/session"
	usersvc "forest/go-api/internal/user"
)

type displayAdminFixture struct {
	*fakeAdminService
	active  bool
	modeErr error
}

func (s *displayAdminFixture) RoutePlanActive(context.Context) (bool, error) {
	return s.active, s.modeErr
}

func TestScopedClientDisplayAPIPreservesSources(t *testing.T) {
	svc := &displayAdminFixture{fakeAdminService: &fakeAdminService{}, active: true}
	svc.clientEntryGroups = []admin.ClientEntryGroupRecord{{
		ID: 7, Code: "asia", Name: "original", DisplayName: "客户端", Show: 1, HideMemberNodes: true,
		IPs:           []admin.ClientEntryGroupIPRecord{{IP: "old.example"}},
		RemoteEnabled: true, RemoteHost: "archive.example", RemoteGroupRef: "old-group",
		Members: []admin.ClientEntryGroupMemberRecord{{ServerType: "vmess", ServerID: 9}},
	}}
	resolver := &fakeClientEntryRemoteResolver{err: errors.New("unexpected lookup")}
	app := NewRouter(config.Config{AdminPath: "localadmin"},
		WithSessionService(&fakeSessionService{user: &session.Identity{ID: 1, IsAdmin: 1}}),
		WithAdminService(svc), WithClientEntryRemoteResolver(resolver))
	call := func(path, body string, status int) string {
		t.Helper()
		method := http.MethodPost
		if path == "fetch" {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, "/api/v1/localadmin/server/client-entry/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "jwt-admin")
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		} else {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s: got %d, expected %d: %s", path, rec.Code, status, rec.Body.String())
		}
		return rec.Body.String()
	}
	body := call("fetch", "", 200)
	var result struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil || len(result.Data) != 1 {
		t.Fatalf("missing group: %v", err)
	}
	group := result.Data[0]
	if len(group) != 8 || group["legacy_source_count"] != float64(2) || group["code"] != "asia" || group["hide_member_nodes"] != true || !strings.Contains(body, `"server_id":9`) {
		t.Fatal(body)
	}
	for _, field := range []string{"remote_", "effective_", "old.example", "archive.example", "old-group", "static_entries", `"match"`, `"ips"`} {
		if strings.Contains(body, field) {
			t.Fatalf("old source field %s in display response", field)
		}
	}
	call("resolve", "id=7", 409)
	call("drop", "id=7", 409)
	if svc.lastClientEntryDrop != 0 || resolver.lastGroup.Code != "" {
		t.Fatal("a historical source was touched")
	}
	const save = `{"auth_data":"jwt-admin","id":7,"code":"asia","name":"original","display_name":"新分组","show":0,"hide_member_nodes":true,"members":[{"server_type":"vmess","server_id":9,"sort":1}]}`
	for _, stale := range []string{`"ips":[]`, `"match":[]`, `"remote_enabled":false`, `"remote_host":"retired.example"`, `"effective_entries":[]`, `"remote_refresh_sec":null`} {
		call("save", strings.TrimSuffix(save, "}")+","+stale+"}", 409)
	}
	call("save", "id=7&match[0]=retired.example", 409)
	call("save", `{"id":7,"code":"asia","show":1,"name":"A","display_name":"A","hide_member_nodes":false}`, 400)
	if svc.lastClientEntrySave.Code != "" {
		t.Fatal("stale or incomplete save was accepted")
	}
	call("save", save, 200)
	out := svc.lastClientEntrySave
	if out.ID == nil || *out.ID != 7 || out.Code != "asia" || out.Name != "original" || out.DisplayName != "新分组" || out.Show == nil || *out.Show != 0 ||
		!out.HideMemberNodes || len(out.Members) != 1 || out.Members[0].ServerID != 9 || len(out.IPs) != 0 || out.RemoteEnabled || out.RemoteHost != "" {
		t.Fatal("display save was not isolated")
	}
	const create = `{"name":"同名","display_name":"同名","show":1,"hide_member_nodes":false,"members":[]}`
	call("save", create, 200)
	code := svc.lastClientEntrySave.Code
	call("save", create, 200)
	if code == "" || code == svc.lastClientEntrySave.Code || svc.lastClientEntrySave.Members == nil {
		t.Fatal("empty member list or duplicate generated provider code")
	}
	svc.clientEntryGroups = []admin.ClientEntryGroupRecord{{ID: 7, Code: "second", Name: "second", Show: 1}}
	if !strings.Contains(call("fetch", "", 200), `"members":[]`) {
		t.Fatal("empty members are not explicit")
	}
	call("drop", "id=7", 200)
	if svc.lastClientEntryDrop != 7 {
		t.Fatal("display-only group could not be deleted")
	}
	svc.modeErr = errors.New("mode unavailable")
	for path, payload := range map[string]string{"fetch": "", "resolve": "id=7", "save": save, "drop": "id=7"} {
		call(path, payload, 503)
	}
	if resolver.lastGroup.Code != "" {
		t.Fatal("remote fetch on mode failure")
	}
}

func TestScopedHeadHasNoLegacyDelivery(t *testing.T) {
	svc := &deliveryUser{}
	nodes := []map[string]any{{"host": usersvc.InvestigationHost{Value: "sample.example", GroupID: 7, Generation: 2}, "port": 443}}
	type result struct {
		calls  int
		failed bool
	}
	written := make(chan result, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w, done := trackDispatchDelivery(w, r, svc, 42, nodes)
		w.Header().Set("Subscription-Userinfo", "total=100")
		_, _ = w.Write([]byte(`{"proxies":[{"server":"sample.example","port":443}]}`))
		done()
		written <- result{svc.calls, svc.failure}
	}))
	defer server.Close()
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequest(method, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || res.Header.Get("Subscription-Userinfo") != "total=100" {
			t.Fatalf("metadata %s %v", method, err)
		}
		got := <-written
		if got.failed || method == http.MethodHead && (got.calls != 0 || len(body) != 0) ||
			method == http.MethodGet && (got.calls != 1 || len(body) == 0) {
			t.Fatalf("delivery %s %+v", method, got)
		}
	}
}
