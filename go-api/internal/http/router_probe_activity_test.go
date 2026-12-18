package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
)

func TestProbeTaskReceiptParsing(t *testing.T) {
	h := make(http.Header)
	for _, bad := range []string{"", "1", "1,2,3", "-1,0,0,1", "1,0,0,1000", "1,0,2,3,4", "1,2,3,99999999999", "0,1.5,1,0"} {
		h.Set("X-Forest-Monitor-Tasks", bad)
		h.Set("X-Forest-DNS-Tasks", "14")
		r := parseProbeReceipt(h)
		if r.Monitor != nil || r.DNS == nil || *r.DNS != 14 {
			t.Fatal(bad, r)
		}
	}
	h.Set("X-Forest-Monitor-Tasks", "997,1,1,1")
	h.Set("X-Forest-DNS-Tasks", "-1")
	if r := parseProbeReceipt(h); r.DNS != nil || r.Monitor == nil || *r.Monitor != ([4]int{997, 1, 1, 1}) {
		t.Fatal(r)
	}
	h.Add("X-Forest-Monitor-Tasks", "0,0,0,0")
	if r := parseProbeReceipt(h); r.Monitor != nil {
		t.Fatal("ambiguous receipt")
	}
}

type activityProbeStub struct {
	*fakeDNSProbeService
	receipts []admin.ProbeReceipt
	results  int
}

func (s *activityProbeStub) RecordProbeReceipt(_ context.Context, _ int64, r admin.ProbeReceipt) error {
	s.receipts = append(s.receipts, r)
	return context.DeadlineExceeded
}
func (s *activityProbeStub) RecordProbeResultTime(_ context.Context, _ int64) error {
	s.results++
	return context.DeadlineExceeded
}

func TestProbeWorkTelemetryIsOptional(t *testing.T) {
	s := &activityProbeStub{fakeDNSProbeService: &fakeDNSProbeService{}}
	router := NewRouter(config.Config{}, WithDNSProbeService(s))
	req := func(path, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/v1/probe/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer good-secret")
		r.Header.Set("X-Forest-Monitor-Tasks", "0,0,0,0")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("telemetry failure affected protocol: %d %s", rec.Code, rec.Body.String())
		}
	}
	req("heartbeat", `{"version":"test","arch":"amd64"}`)
	if len(s.receipts) != 1 || s.receipts[0].Monitor == nil {
		t.Fatal(s.receipts)
	}
	body := `{"results":[{"target_id":1,"result_id":"1","success":false,"error":"timeout"}]}`
	s.reportResult = admin.DNSProbeReportResult{Duplicates: 1}
	req("results", body)
	s.reportResult = admin.DNSProbeReportResult{Skipped: 1}
	req("results", body)
	if s.results != 0 {
		t.Fatal("duplicate or stale result advanced last report")
	}
	s.reportResult = admin.DNSProbeReportResult{Accepted: 1}
	req("results", body)
	if s.results != 1 {
		t.Fatal("accepted failed TCP check was not a report")
	}
}

func TestProbeTaskBudgetKeepsContinuousChecks(t *testing.T) {
	tasks := make([]admin.DNSProbeTask, 0, 1003)
	for i := int64(0); i < 4; i++ {
		tasks = append(tasks, admin.DNSProbeTask{TargetID: -10000 - i, Kind: "run"})
	}
	for i := int64(1); i <= 999; i++ {
		tasks = append(tasks, admin.DNSProbeTask{TargetID: -i, Kind: []string{"entry", "port", "pool"}[i%3]})
	}
	got := prioritizeContinuousChecks(tasks)
	if len(got) != 1000 || got[999].TargetID != -10000 {
		t.Fatalf("pending tasks out of order, length=%d", len(got))
	}
	for i := 0; i < 999; i++ {
		if got[i].TargetID != -int64(i+1) {
			t.Fatalf("continuous task lost at %d", i)
		}
	}
	for i := range tasks {
		tasks[i].Kind = "pool"
	}
	if len(prioritizeContinuousChecks(tasks)) != len(tasks) {
		t.Fatal("invalid continuous configuration silently truncated")
	}
}
