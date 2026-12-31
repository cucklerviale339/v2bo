package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
	"forest/go-api/internal/huaweidns"
	"forest/go-api/internal/session"
)

type huaweiRoutesStub struct {
	fakeDNSAdminService
	calls      int
	lastQuery  huaweidns.Query
	lastSave   huaweidns.SaveRequest
	lastStatus huaweidns.StatusRequest
	lastDelete huaweidns.Reference
	lastCfg    admin.HuaweiDNSConfigRequest
}

func (s *huaweiRoutesStub) GetHuaweiDNSConfig() (admin.HuaweiDNSStatus, error) {
	s.calls++
	return admin.HuaweiDNSStatus{Configured: true, TTL: 10, Masked: "****demo"}, nil
}
func (s *huaweiRoutesStub) SaveHuaweiDNSConfig(_ context.Context, q admin.HuaweiDNSConfigRequest) (admin.HuaweiDNSStatus, error) {
	s.lastCfg = q
	return s.GetHuaweiDNSConfig()
}
func (s *huaweiRoutesStub) TestHuaweiDNSConfig(_ context.Context, q admin.HuaweiDNSConfigRequest) error {
	s.calls++
	s.lastCfg = q
	return nil
}
func (s *huaweiRoutesStub) HuaweiDNS() (admin.HuaweiDNSClient, error) { return s, nil }
func (s *huaweiRoutesStub) Zones(_ context.Context, q huaweidns.Query) (huaweidns.Page[huaweidns.Zone], error) {
	s.calls++
	s.lastQuery = q
	return huaweidns.Page[huaweidns.Zone]{Total: 3, Data: []huaweidns.Zone{{ID: "90071992547409930a", Name: "example.com"}}}, nil
}
func (s *huaweiRoutesStub) Records(_ context.Context, q huaweidns.Query) (huaweidns.Page[huaweidns.Record], error) {
	s.calls++
	s.lastQuery = q
	return huaweidns.Page[huaweidns.Record]{Total: 1, Data: []huaweidns.Record{{ID: "000123456789", Records: []string{"a", "b"}}}}, nil
}
func (s *huaweiRoutesStub) Lines(_ context.Context, id, domain string) (huaweidns.Lines, error) {
	s.calls++
	s.lastQuery = huaweidns.Query{ZoneID: id, Domain: domain}
	return huaweidns.Lines{Data: []huaweidns.Line{{ID: "default_view", Name: "默认"}}}, nil
}
func (s *huaweiRoutesStub) Save(_ context.Context, q huaweidns.SaveRequest) (huaweidns.Result, error) {
	s.calls++
	s.lastSave = q
	if q.Version == "changed" {
		return huaweidns.Result{}, huaweidns.ErrChanged
	}
	return huaweidns.Result{ID: q.ID}, nil
}
func (s *huaweiRoutesStub) SetStatus(_ context.Context, q huaweidns.StatusRequest) (huaweidns.Result, error) {
	s.calls++
	s.lastStatus = q
	return huaweidns.Result{ID: q.ID}, nil
}
func (s *huaweiRoutesStub) Delete(_ context.Context, q huaweidns.Reference) (huaweidns.Result, error) {
	s.calls++
	s.lastDelete = q
	return huaweidns.Result{ID: q.ID}, nil
}

func TestHuaweiDNSRoutes(t *testing.T) {
	s := &huaweiRoutesStub{}
	sessions := &fakeSessionService{user: &session.Identity{ID: 9, IsAdmin: 1}}
	router := NewRouter(config.Config{AppName: "forest-go", AdminPath: "localadmin"}, WithSessionService(sessions), WithAdminService(s))
	const path = "/api/v1/localadmin/dns/huawei/"
	request := func(method, route, body string, auth bool, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path+route, strings.NewReader(body))
		if auth {
			req.Header.Set("Authorization", "mock-admin")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		if out.Code != want || !strings.Contains(out.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("%s %s: code=%d %s", method, route, out.Code, out.Body.String())
		}
		if strings.Contains(out.Body.String(), "secret-value") {
			t.Fatal("secret echoed in API response")
		}
		return out.Body.String()
	}
	request("GET", "config", "", false, http.StatusForbidden)
	sessions.user.IsAdmin = 0
	request("GET", "config", "", true, http.StatusForbidden)
	sessions.user.IsAdmin = 1
	request("GET", "record/delete", "", true, 405)
	request("POST", "config/save", `{"ak":"demo","sk":"secret-value","unexpected":"secret-value"}`, true, 400)
	request("POST", "config/save", `{"ak":"demo","sk":"secret-value"}{}`, true, 400)
	request("POST", "config/save", `{"ak":"demo","sk":"`+strings.Repeat("s", 35000)+`"}`, true, 400)
	request("POST", "record/delete", `{"record_id":1234}`, true, 400)
	request("POST", "record/save", "", true, 415)
	if s.calls != 0 {
		t.Fatal("invalid request reached service")
	}
	if body := request("GET", "config", "", true, 200); !strings.Contains(body, `"ddns_ttl":10`) || !sessions.lastRequireAdmin {
		t.Fatal(body)
	}
	for _, p := range []string{"config/test", "config/save"} {
		request(http.MethodPost, p, `{"ak":"demo","sk":"secret-value","ddns_ttl":10}`, true, 200)
		if s.lastCfg.TTL == nil || *s.lastCfg.TTL != 10 || s.lastCfg.SK != "secret-value" {
			t.Fatal("configuration missing")
		}
	}
	body := request("GET", "domain/list?page_size=40&current=2&keyword=abc", "", true, 200)
	if !strings.Contains(body, `"total":3`) || !strings.Contains(body, `"id":"90071992547409930a"`) || s.lastQuery.Current != 2 || s.lastQuery.PageSize != 40 || s.lastQuery.Keyword != "abc" {
		t.Fatal(body, s.lastQuery)
	}
	body = request("GET", "record/list?domain=example.com&domain_id=001122&search_by=value&keyword=192.0.2.1", "", true, 200)
	if !strings.Contains(body, `"records":["a","b"]`) || s.lastQuery.ZoneID != "001122" || s.lastQuery.SearchBy != "value" {
		t.Fatal(body, s.lastQuery)
	}
	body = request("GET", "record/lines?domain=example.com&domain_id=001122", "", true, 200)
	if !strings.Contains(body, "default_view") || s.lastQuery.Domain != "example.com" {
		t.Fatal(body)
	}
	const reference = `"domain_id":"001122","domain":"example.com","record_id":"000abc","version":"ok"`
	request("POST", "record/save", `{`+reference+`,"sub_domain":"@","record_type":"A","records":["192.0.2.1","192.0.2.2"],"ttl":10,"record_line_id":"default_view","weight":0}`, true, 200)
	if s.lastSave.ZoneID != "001122" || s.lastSave.ID != "000abc" || len(s.lastSave.Records) != 2 || s.lastSave.Weight == nil || *s.lastSave.Weight != 0 {
		t.Fatal(s.lastSave)
	}
	request("POST", "record/status", `{`+reference+`,"status":"DISABLE"}`, true, 200)
	request("POST", "record/delete", `{`+reference+`}`, true, 200)
	if s.lastDelete != s.lastSave.Reference || s.lastDelete != s.lastStatus.Reference || s.lastStatus.Status != "DISABLE" {
		t.Fatal(s.lastDelete)
	}
	request("POST", "record/save", `{"version":"changed"}`, true, 409)
	if s.lastDNSPodRecordSave.Domain != "" || s.lastDNSPodDeleteDomain != "" || s.lastDNSPodConfigSave.SecretKey != "" {
		t.Fatal("dispatched to DNSPod")
	}
}
