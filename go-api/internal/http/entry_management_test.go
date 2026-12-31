package httpapi

import (
	"context"
	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
	"forest/go-api/internal/session"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type testFocusedAllocation struct {
	*fakeInvestigation
	reads int
}

func (s *testFocusedAllocation) GetInvestigationAllocation(ctx context.Context, id int64) (admin.InvestigationView, error) {
	s.reads++
	return admin.InvestigationView{Groups: []admin.InvestigationGroup{{ID: id}}}, nil
}
func (s *testFocusedAllocation) GetEntryHistory(ctx context.Context, page int64, category string) (admin.InvestigationView, error) {
	if page != 2 || category != "management" {
		return admin.InvestigationView{}, context.Canceled
	}
	return admin.InvestigationView{ActiveGroupCount: 7}, nil
}
func (s *testFocusedAllocation) GetInvestigation(ctx context.Context, page int64) (admin.InvestigationView, error) {
	return admin.InvestigationView{}, context.DeadlineExceeded
}
func (s *testFocusedAllocation) AddressPage(ctx context.Context, id int64, q admin.AddressQuery) (any, error) {
	return map[string]any{"group": q.Allocation, "rev": q.Revision}, nil
}

func TestEntryDetailScopeHTTP(t *testing.T) {
	f := &entryFake{fakeDNSAdminService: &fakeDNSAdminService{}}
	router := NewRouter(config.Config{AdminPath: "control"}, WithSessionService(&fakeSessionService{user: &session.Identity{ID: 1, IsAdmin: 1}}), WithAdminService(f))
	path := "/api/v1/control/server/address/operations?"
	for _, q := range []string{"detail_only=1", "group=0&detail_only=1", "group=1&detail_only=2", "group=1&detail_only=1&detail_only=0", "group=1&detail_only=1&events_only=1", "group=1&detail_only=1&before=10", "group=1&detail_only=1&search=host", "events_only=invalid"} {
		if r := dnsFailoverRequest(router, "GET", path+q, ""); r.Code != 400 || f.reads != 0 {
			t.Fatal(q, r.Code, f.reads)
		}
	}
	if r := dnsFailoverRequest(router, "GET", path+"address=3&group=520&detail_only=1", ""); r.Code != 200 || f.reads != 1 || f.writes != 0 {
		t.Fatal(r.Code, f.reads, f.writes)
	}
}

func TestEntryFocusedHTTP(t *testing.T) {
	s := &testFocusedAllocation{fakeInvestigation: &fakeInvestigation{fakeDNSAdminService: &fakeDNSAdminService{}}}
	router := NewRouter(config.Config{AdminPath: "control"}, WithSessionService(&fakeSessionService{user: &session.Identity{ID: 1, IsAdmin: 1}}), WithAdminService(s))
	path := "/api/v1/control/dns-failover/dispatch-investigation"
	for _, tc := range []struct {
		q    string
		code int
	}{{"0", 400}, {"-2", 400}, {"1&allocation=3", 400}, {"x", 400}, {"520", 200}} {
		r := dnsFailoverRequest(router, "GET", path+"?allocation="+tc.q, "")
		if r.Code != tc.code || tc.code == 200 && !strings.Contains(r.Body.String(), `"id":520`) {
			t.Fatal(r.Code, r.Body.String())
		}
	}
	if s.reads != 1 {
		t.Fatal(s.reads)
	}
	if r := dnsFailoverRequest(router, "GET", path+"?scope=entry&category=management&page=2", ""); r.Code != 200 || !strings.Contains(r.Body.String(), `"active_group_count":7`) {
		t.Fatal(r.Code, r.Body.String())
	}
	r := dnsFailoverRequest(router, "PUT", path+"/groups?ack=1", `{"id":520,"revision":1,"name":"feedback","visible_before":["11"],"user_ids":[]}`)
	if r.Code != 200 || s.calls != 1 || !strings.Contains(r.Body.String(), `"saved":true`) || s.edit.VisibleBefore == nil {
		t.Fatal("read after write", r.Code, r.Body.String())
	}
	addr := "/api/v1/control/server/address/report?id=3&mode=members"
	for _, q := range []string{"allocation=0", "allocation=1&allocation=2", "allocation=xx", "rule=xx", "id=1", "host=a&host=b", "rules=1&rules=2", "uid=-1", "from=wrong", "to=-2", "preview=2", "page=wrong", "mode=members"} {
		if r := dnsFailoverRequest(router, "GET", addr+"&"+q, ""); r.Code != 400 {
			t.Fatal("invalid id", q, r.Code)
		}
	}
	r = dnsFailoverRequest(router, "GET", addr+"&allocation=92&revision=abc", "")
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"group":92`) || !strings.Contains(r.Body.String(), `"rev":"abc"`) {
		t.Fatal(r.Code, r.Body.String())
	}
}

type testFeedbackSplitHTTP struct {
	*fakeInvestigation
	trigger admin.InvestigationAction
}

func (s *testFeedbackSplitHTTP) GetInvestigationAllocation(_ context.Context, id int64) (admin.InvestigationView, error) {
	return admin.InvestigationView{Groups: []admin.InvestigationGroup{{
		ID: id, Revision: 4, ValidSubscriptionCount: 3,
		FeedbackSplit: &admin.FeedbackSplitStatus{
			CanTrigger: true, Preview: "expected-plan", Required: 2, Available: 3, Port: 443,
			Branches: []admin.FeedbackSplitBranch{
				{Kind: "recent", Members: 1},
				{Kind: "observation", Members: 2, Original: true},
			},
		},
	}}}, nil
}

func (s *testFeedbackSplitHTTP) TriggerInvestigation(_ context.Context, req admin.InvestigationAction) error {
	s.calls++
	s.trigger = req
	return nil
}

func TestEntryFeedbackSplitHTTP(t *testing.T) {
	s := &testFeedbackSplitHTTP{fakeInvestigation: &fakeInvestigation{fakeDNSAdminService: &fakeDNSAdminService{}}}
	router := NewRouter(config.Config{AdminPath: "control"}, WithSessionService(&fakeSessionService{user: &session.Identity{ID: 1, IsAdmin: 1}}), WithAdminService(s))
	const path = "/api/v1/control/dns-failover/dispatch-investigation"
	r := dnsFailoverRequest(router, "GET", path+"?allocation=520", "")
	if r.Code != 200 || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("bad split preview", r.Code, r.Header())
	}
	for _, field := range []string{`"feedback_split":`, `"preview":"expected-plan"`, `"kind":"observation","members":2,"original":true`, `"can_trigger":true`} {
		if !strings.Contains(r.Body.String(), field) {
			t.Fatal("missing split detail", field)
		}
	}
	const trigger = path + "/trigger?ack=1"
	for _, body := range []string{
		`{"id":520,"revision":4,"feedback_preview":9}`,
		`{"id":520,"revision":4,"feedback_preview":"expected-plan","branches":[{"members":3}]}`,
	} {
		if r = dnsFailoverRequest(router, "POST", trigger, body); r.Code != 400 || s.calls != 0 {
			t.Fatal("accepted invalid split request", r.Code, s.calls)
		}
	}
	r = dnsFailoverRequest(router, "POST", trigger, `{"id":520,"revision":4,"feedback_preview":"expected-plan"}`)
	want := admin.InvestigationAction{ID: 520, Revision: 4, FeedbackPreview: "expected-plan"}
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"saved":true`) || s.calls != 1 || s.trigger != want {
		t.Fatal("split request lost its preview", r.Code, s.calls, s.trigger)
	}
}

type entryDeadlineRecorder struct {
	*httptest.ResponseRecorder
	until time.Time
	fail  bool
}

func (w *entryDeadlineRecorder) SetWriteDeadline(t time.Time) error {
	w.until = t
	if w.fail {
		return context.Canceled
	}
	return nil
}

type entryTimedService struct {
	*entryFake
	deadline time.Time
	targets  []int64
}

func (s *entryTimedService) ManageEntry(ctx context.Context, cmd admin.EntryCommand) (admin.EntryResult, error) {
	s.deadline, _ = ctx.Deadline()
	s.targets = cmd.Targets
	return s.entryFake.ManageEntry(ctx, cmd)
}

func TestEntryUnusedResponseBudget(t *testing.T) {
	const path = "/api/v1/control/server/address/operations"
	const change = `{"Action":"deleteUnused","Mode":"apply","Group":15,"Targets":[15,22]}`
	for _, tc := range []struct {
		body                        string
		log, denied, fail, extended bool
		want                        int
	}{
		{change, true, false, false, true, 200},
		{change, false, false, false, true, 200},
		{strings.Replace(change, "apply", "preview", 1), true, false, false, true, 200},
		{change, true, true, false, false, 403},
		{change, true, false, true, false, 503},
		{`{"Action":"maintain","Mode":"preview","Group":1}`, true, false, false, false, 200},
		{`{"Action":"deleteUnused","extra":1}`, true, false, false, false, 400},
	} {
		f := &entryTimedService{entryFake: &entryFake{fakeDNSAdminService: &fakeDNSAdminService{}}}
		auth := &fakeSessionService{user: &session.Identity{ID: 1, IsAdmin: 1}}
		if tc.denied {
			auth.authErr = session.ErrUnauthorized
		}
		cfg := config.Config{AdminPath: "control", AccessLogEnabled: tc.log}
		router := NewRouter(cfg, WithSessionService(auth), WithAdminService(f))
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer good")
		req.Header.Set("Content-Type", "application/json")
		w := &entryDeadlineRecorder{ResponseRecorder: httptest.NewRecorder(), fail: tc.fail}
		before := time.Now()
		router.ServeHTTP(w, req)
		if w.Code != tc.want || (w.Code != 200 && f.writes != 0) {
			t.Fatal("wrong status or unexpected write", w.Code, f.writes)
		}
		if tc.extended {
			if f.writes != 1 || !slices.Equal(f.targets, []int64{15, 22}) || f.deadline.Before(before.Add(45*time.Second)) ||
				f.deadline.After(time.Now().Add(45*time.Second)) || w.until.Sub(f.deadline) != 5*time.Second {
				t.Fatal("lost selection or deadline", tc.log, w.until, f.deadline, f.targets)
			}
		} else if !f.deadline.IsZero() || (!tc.fail && !w.until.IsZero()) {
			t.Fatal("extended unrelated request")
		}
	}
}
