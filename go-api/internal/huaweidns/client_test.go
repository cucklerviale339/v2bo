package huaweidns

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testZoneID   = "0000aabbcc1122334455667788990011"
	testRecordID = "90071992547409931231231231231234"
	zoneJSON     = `{"id":"` + testZoneID + `","zone_type":"public","name":"example.com.","status":"ACTIVE","record_num":2}`
	recordJSON   = `{"id":"` + testRecordID + `","zone_id":"` + testZoneID + `","name":"www.example.com.","zone_name":"example.com.","type":"A","records":["192.0.2.1","192.0.2.2"],"weight":0,"line":"Dianxin","status":"ACTIVE","updated_at":"2026-10-24T10:20:00.000","ttl":300}`
	zonePath     = "/v2/zones/" + testZoneID
	listPath     = "/v2.1/zones/" + testZoneID + "/recordsets"
	recordPath   = listPath + "/" + testRecordID
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type step struct {
	method, path string
	body         string
	verify       func(*http.Request)
}

func mock(t *testing.T, steps ...step) *Client {
	t.Helper()
	c := New("test-ak", "test-sk", 10)
	n := 0
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Helper()
		if n >= len(steps) {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		s := steps[n]
		n++
		if r.Method != s.method || r.URL.Path != s.path || r.URL.Host != host || r.URL.Scheme != "https" || r.Header.Get("X-Sdk-Date") == "" || !strings.HasPrefix(r.Header.Get("Authorization"), "SDK-HMAC-SHA256 Access=test-ak, SignedHeaders=host;x-sdk-date, Signature=") {
			t.Fatalf("step %d: %s %s", n, r.Method, r.URL)
		}
		if s.verify != nil {
			s.verify(r)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(s.body)), Request: r}, nil
	})
	t.Cleanup(func() {
		if n != len(steps) {
			t.Errorf("got %d requests, want %d", n, len(steps))
		}
	})
	return c
}

func zoneStep() step           { return step{"GET", zonePath, zoneJSON, nil} }
func getStep(body string) step { return step{"GET", recordPath, body, nil} }
func ref(t *testing.T, body string) Reference {
	t.Helper()
	var row Record
	if err := json.Unmarshal([]byte(body), &row); err != nil {
		t.Fatal(err)
	}
	if err := row.normalize(Zone{ID: testZoneID, Name: "example.com", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	return Reference{ZoneID: testZoneID, Domain: "example.com", ID: testRecordID, Version: row.Version}
}

func TestSignatureAndQueryEncoding(t *testing.T) {
	c := New("test-ak", "test-sk", 10)
	for _, tt := range []struct{ method, path, body, want string }{
		{"GET", "/v2/zones?limit=1&name=host%20name%2B1&offset=0&type=public", "", "b1c6e9ceb84985faeaf45573cd3ccd806122dd6de02900eb757ffba789ee22cb"},
		{"POST", "/v2.1/zones/abc/recordsets", "{}", "d0f33ca2e39953516b7ad31ec21291eb03d731f0247084eff8b0a36cc4dd05c2"},
	} {
		req, err := http.NewRequest(tt.method, "https://"+host+tt.path, strings.NewReader(tt.body))
		if err != nil {
			t.Fatal(err)
		}
		c.sign(req, []byte(tt.body), time.Date(2026, 1, 2, 11, 4, 5, 0, time.FixedZone("UTC+8", 8*3600)))
		if !strings.HasSuffix(req.Header.Get("Authorization"), "Signature="+tt.want) || req.Header.Get("X-Sdk-Date") != "20260102T030405Z" {
			t.Fatalf("invalid signature for %s", tt.method)
		}
	}
	c = mock(t, step{"GET", "/v2/zones", `{"zones":[` + zoneJSON + `],"metadata":{"total_count":17}}`, func(r *http.Request) {
		if r.URL.RawQuery != "limit=1&name=host%20name%2B1&offset=1&sort_dir=desc&sort_key=created_at&type=public" {
			t.Fatal(r.URL.RawQuery)
		}
	}})
	page, err := c.Zones(t.Context(), Query{Current: 2, PageSize: 1, Keyword: "host name+1"})
	if err != nil || page.Total != 17 || len(page.Data) != 1 || page.Data[0].ID != testZoneID || page.Data[0].Name != "example.com" {
		t.Fatal(page, err)
	}
}

func TestRecordsetSearchAndVersion(t *testing.T) {
	result := `{"recordsets":[` + recordJSON + `],"metadata":{"total_count":1}}`
	checkOrder := func(r *http.Request) {
		t.Helper()
		q := r.URL.Query()
		if q.Get("sort_key") != "created_at" || q.Get("sort_dir") != "desc" {
			t.Fatalf("expected newest recordsets first, got %v", q)
		}
	}
	c := mock(t, zoneStep(), step{"GET", listPath, result, func(r *http.Request) {
		checkOrder(r)
		q := r.URL.Query()
		if q.Get("name") != "www" || q.Get("type") != "A" || q.Get("offset") != "20" {
			t.Fatal(q)
		}
	}}, zoneStep(), step{"GET", "/v2.1/recordsets", result, func(r *http.Request) {
		checkOrder(r)
		q := r.URL.Query()
		if q.Get("zone_id") != testZoneID || q.Get("zone_type") != "public" || q.Get("records") != "192.0.2.1" || q.Has("name") {
			t.Fatal(q)
		}
	}})
	q := Query{ZoneID: testZoneID, Domain: "EXAMPLE.COM.", Type: "a", Keyword: "www", Current: 2, PageSize: 20}
	byName, err := c.Records(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	q.SearchBy = "value"
	q.Keyword = "192.0.2.1"
	byValue, err := c.Records(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Page[Record]{byName, byValue} {
		if p.Total != 1 || len(p.Data) != 1 {
			t.Fatal(p)
		}
		v := p.Data[0]
		if v.Version == "" || v.Version != ref(t, recordJSON).Version || v.ID != testRecordID || v.Name != "www" || v.Line != "Dianxin" || len(v.Records) != 2 || v.ReadOnly != "" || v.Weight == nil || *v.Weight != 0 {
			t.Fatal(v)
		}
	}
}

func TestHuaweiNamesRoundTrip(t *testing.T) {
	for _, full := range []string{"example.com.", "*.example.com.", "_service._tcp.example.com.", "example.com.example.com.", "www.example.com.example.com."} {
		var row Record
		if err := json.Unmarshal([]byte(recordJSON), &row); err != nil {
			t.Fatal(err)
		}
		row.Name = full
		if err := row.normalize(Zone{ID: testZoneID, Name: "example.com", Status: "ACTIVE"}); err != nil {
			t.Fatal(err)
		}
		if got, err := fqdn(row.Name, row.ZoneName); err != nil || got != full {
			t.Errorf("full=%q, editor=%q, saved=%q, err=%v", full, row.Name, got, err)
		}
	}
}

func TestHuaweiEditPreservesValuesAndUsesExistingTTL(t *testing.T) {
	// Listing and detail APIs may return the same answers in different orders.
	detail := strings.NewReplacer("192.0.2.1", "192.0.2.2", "192.0.2.2", "192.0.2.1").Replace(recordJSON)
	c := mock(t, zoneStep(), getStep(detail), step{"PUT", recordPath, `{"id":"` + testRecordID + `","status":"PENDING_UPDATE"}`, func(r *http.Request) {
		var body recordBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.TTL != 300 || body.Line != "" || body.Name != "www.example.com." || !slices.Equal(body.Records, []string{"192.0.2.1", "192.0.2.2"}) {
			t.Fatal(body)
		}
	}})
	res, err := c.Save(t.Context(), SaveRequest{Reference: ref(t, recordJSON), Name: "www", Type: "A", Records: []string{"192.0.2.1", "192.0.2.2"}})
	if err != nil || res.Status != "PENDING_UPDATE" {
		t.Fatal(res, err)
	}
}

func TestHuaweiUnconfirmedResponsesNeverRetry(t *testing.T) {
	for _, response := range []string{"", "{}", `{"id":"` + testRecordID + `"}`, `{"id":"wrong","status":"ACTIVE"}`, `{"id":"` + testRecordID + `","status":"ERROR"}`} {
		c := mock(t, zoneStep(), getStep(recordJSON), step{"DELETE", recordPath, response, nil})
		if _, err := c.Delete(t.Context(), ref(t, recordJSON)); !errors.Is(err, ErrUnknown) {
			t.Errorf("expected unconfirmed write, got %v", err)
		}
	}
}

func TestHuaweiLineSources(t *testing.T) {
	c := mock(t, zoneStep(), step{"GET", "/v2.1/zones/" + testZoneID + "/lines", `{"lines":[{"line":"cn","line_name":"中国"}]}`, nil},
		step{"GET", "/v2.1/system-lines", `{"lines":[{"id":"cn","father_id":"REGION","name":"中国大陆"}],"metadata":{"total_count":2}}`, nil},
		step{"GET", "/v2.1/system-lines", `{"lines":[{"id":"ct","father_id":"cn","name":"电信"}],"metadata":{"total_count":2}}`, func(r *http.Request) {
			if r.URL.Query().Get("locale") != "zh-cn" || r.URL.Query().Get("offset") != "1" {
				t.Fatal(r.URL)
			}
		}},
		step{"GET", "/v2.1/customlines", `{"lines":[{"line_id":"custom","name":"例子","status":"ACTIVE"},{"line_id":"off","status":"DISABLE"}]}`, func(r *http.Request) {
			if r.URL.Query().Get("show_detail") != "false" {
				t.Fatal("custom lines require summary mode")
			}
		}},
		step{"GET", "/v2.1/linegroups", `{"linegroups":[{"line_id":"group","name":"线路组"}]}`, nil})
	out, err := c.Lines(t.Context(), testZoneID, "example.com")
	if err != nil || len(out.Unavailable) != 0 || len(out.Data) != 5 || out.Data[0].ID != "default_view" || out.Data[2].Parent != "cn" || out.Data[3].ID != "custom" || out.Data[4].ID != "group" {
		t.Fatal(out, err)
	}
	if out.Data[1] != (Line{ID: "cn", Name: "中国大陆", Parent: "REGION", Source: "system"}) ||
		out.Data[3].Source != "custom" || out.Data[4].Source != "group" {
		t.Fatalf("lost line ownership or hierarchy: %+v", out.Data)
	}
}

func TestHuaweiCreateEditDeleteAndStatus(t *testing.T) {
	zero := int64(0)
	rr := ref(t, recordJSON)
	c := mock(t, zoneStep(), step{"POST", listPath, recordJSON, func(r *http.Request) {
		var body recordBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.TTL != 10 || body.Name != "*.example.com." || body.Weight == nil || *body.Weight != 0 || body.Line != "default_view" || !slices.Equal(body.Records, []string{"192.0.2.10", "192.0.2.11"}) {
			t.Fatal(body)
		}
	}}, zoneStep(), getStep(recordJSON), step{"PUT", recordPath, recordJSON, func(r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"name":"www.example.com.","type":"A","ttl":300,"records":["192.0.2.1","192.0.2.3"]}` {
			t.Fatalf("unexpected edit: %s", b)
		}
	}}, zoneStep(), getStep(recordJSON), step{"PUT", "/v2.1/recordsets/" + testRecordID + "/statuses/set", recordJSON, func(r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"status":"DISABLE"}` {
			t.Fatal(string(b))
		}
	}}, zoneStep(), getStep(recordJSON), step{"DELETE", recordPath, recordJSON, nil})
	created, err := c.Save(t.Context(), SaveRequest{Reference: Reference{ZoneID: testZoneID, Domain: "example.com"}, Name: "*", Type: "a", Weight: &zero, Records: []string{"192.0.2.10", "192.0.2.11"}})
	if err != nil || created.ID != testRecordID {
		t.Fatal(created, err)
	}
	_, err = c.Save(t.Context(), SaveRequest{Reference: rr, Name: "www", Type: "A", Line: "Dianxin", Records: []string{"192.0.2.1", "192.0.2.3"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.SetStatus(t.Context(), StatusRequest{Reference: rr, Status: "DISABLE"}); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Delete(t.Context(), rr); err != nil {
		t.Fatal(err)
	}
}

func TestNoMutationOnDriftOrProtectedRecord(t *testing.T) {
	for _, item := range []struct {
		name, body string
		stale      bool
	}{
		{"system", strings.Replace(recordJSON, `"type":"A"`, `"type":"A","default":true`, 1), false},
		{"alias", strings.Replace(recordJSON, `"type":"A"`, `"type":"A","alias_target":{"resource_type":"cloud"}`, 1), false},
		{"health", strings.Replace(recordJSON, `"type":"A"`, `"type":"A","health_check_id":"external"`, 1), false},
		{"pending", strings.Replace(recordJSON, "ACTIVE", "PENDING_UPDATE", 1), false},
		{"stale", strings.Replace(recordJSON, "192.0.2.2", "192.0.2.7", 1), true},
		{"moved", strings.Replace(recordJSON, testZoneID, "other", 1), true},
		{"renamed", strings.Replace(recordJSON, "www.example.com.", "www.elsewhere.com.", 1), true},
	} {
		t.Run(item.name, func(t *testing.T) {
			c := mock(t, zoneStep(), getStep(item.body))
			r := ref(t, recordJSON)
			if !item.stale {
				r = ref(t, item.body)
			}
			if _, err := c.Delete(t.Context(), r); err == nil {
				t.Fatal("expected refusal")
			}
		})
	}
	r := ref(t, recordJSON)
	c := mock(t, zoneStep(), getStep(recordJSON))
	if _, err := c.Save(t.Context(), SaveRequest{Reference: r, Name: "www", Type: "A", Line: "another", Records: []string{"192.0.2.1"}}); err == nil {
		t.Fatal("changed line")
	}
	c = mock(t, step{"GET", zonePath, strings.Replace(zoneJSON, "public", "private", 1), nil})
	if _, err := c.SetStatus(t.Context(), StatusRequest{Reference: r, Status: "DISABLE"}); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
}

func TestInvalidInputsNeverReachCloud(t *testing.T) {
	c := mock(t)
	for _, bad := range []string{"", "../x", "x/y", "?zone", "x#1", "%2f", "a\r\nb"} {
		if _, err := c.Records(t.Context(), Query{ZoneID: bad, Domain: "example.com", Current: 1, PageSize: 10}); err == nil {
			t.Fatal("bad path")
		}
	}
	badTTL := int64(0)
	badWeight := int64(1001)
	for _, alter := range []func(*SaveRequest){
		func(x *SaveRequest) { x.Name = "bad.other." }, func(x *SaveRequest) { x.TTL = &badTTL }, func(x *SaveRequest) { x.Weight = &badWeight }, func(x *SaveRequest) { x.Line = "../" },
		func(x *SaveRequest) { x.ID = "x" }, func(x *SaveRequest) { x.Version = "missing-id" }, func(x *SaveRequest) { x.Type = "SOA" }, func(x *SaveRequest) { x.Type = "NS"; x.Name = "@" },
		func(x *SaveRequest) { x.Type = "AAAA" }, func(x *SaveRequest) { x.Records = nil }, func(x *SaveRequest) { x.Records = []string{"192.0.2.1", "192.0.2.1"} },
	} {
		q := SaveRequest{Reference: Reference{ZoneID: testZoneID, Domain: "example.com"}, Type: "A", Name: "www", Records: []string{"192.0.2.5"}}
		alter(&q)
		if _, err := c.Save(t.Context(), q); err == nil {
			t.Fatal(q)
		}
	}
	for _, kind := range []string{"CNAME", "TXT", "MX", "AAAA", "NS", "CAA", "SRV"} {
		v := map[string][2]string{
			"CNAME": {"www.example.org", "www.example.org."}, "TXT": {"a b", `"a b"`}, "MX": {"10 mail.example.org", "10 mail.example.org."},
			"AAAA": {"2001:db8::2", "2001:db8::2"}, "NS": {"ns.example.com.", "ns.example.com."}, "CAA": {`0 issue "example.com"`, `0 issue "example.com"`}, "SRV": {"0 0 443 x.example.com.", "0 0 443 x.example.com."},
		}[kind]
		got, err := values(kind, []string{v[0]})
		if err != nil || !slices.Equal(got, []string{v[1]}) {
			t.Fatal(kind, got, err)
		}
	}
}

func TestErrorsAndRedirectsNeverExposeSecretsOrRetryWrites(t *testing.T) {
	for _, code := range []int{301, 400, 401, 403, 404, 409, 429, 500} {
		c := New("test-ak", "test-sk", 10)
		calls := 0
		c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: code, Header: http.Header{"Location": {"https://other.invalid/"}}, Body: io.NopCloser(strings.NewReader(`{"error_code":"DNS.123","message":"test-ak test-sk Authorization"}`)), Request: r}, nil
		})
		err := c.call(context.Background(), "POST", listPath, nil, struct{}{}, nil)
		if calls != 1 || err == nil || strings.Contains(err.Error(), "test-") || strings.Contains(err.Error(), "Authorization") || code == 500 && !errors.Is(err, ErrUnknown) {
			t.Fatalf("code %d calls %d err %v", code, calls, err)
		}
	}
}
