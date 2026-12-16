package httpapi

import (
	"context"
	"forest/go-api/internal/admin"
	"forest/go-api/internal/config"
	"forest/go-api/internal/session"
	"strings"
	"testing"
)

type entryFake struct {
	*fakeDNSAdminService
	reads, writes int
}

func (f *entryFake) EntryBoard(context.Context, int64, int64, int64) (admin.EntryBoard, error) {
	f.reads++
	return admin.EntryBoard{}, nil
}
func (f *entryFake) ManageEntry(context.Context, admin.EntryCommand) (admin.EntryResult, error) {
	f.writes++
	return admin.EntryResult{}, nil
}
func TestEntryOperationsGuard(t *testing.T) {
	f := &entryFake{fakeDNSAdminService: &fakeDNSAdminService{}}
	path := "/api/v1/control/server/address/operations"
	denied := &fakeSessionService{authErr: session.ErrUnauthorized}
	router := NewRouter(config.Config{AdminPath: "control"}, WithSessionService(denied), WithAdminService(f))
	for _, method := range []string{"POST", "GET"} {
		if r := dnsFailoverRequest(router, method, path, "{}"); r.Code != 403 || !denied.lastRequireAdmin || f.writes+f.reads != 0 {
			t.Fatal("access check", r.Code)
		}
	}
	router = NewRouter(config.Config{AdminPath: "control"}, WithSessionService(&fakeSessionService{user: &session.Identity{ID: 1, IsAdmin: 1}}), WithAdminService(f))
	if r := dnsFailoverRequest(router, "GET", path+"?group=1", ""); r.Code != 200 || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") || f.reads != 1 {
		t.Fatal("read", r.Code)
	}
	if r := dnsFailoverRequest(router, "POST", path, `{"Action":"maintain","unknown":1}`); r.Code != 400 || f.writes != 0 {
		t.Fatal("invalid body", r.Code)
	}
	if r := dnsFailoverRequest(router, "POST", path, `{"Action":"maintain","Mode":"preview","Group":1}`); r.Code != 200 || f.writes != 1 {
		t.Fatal("write", r.Code)
	}
	if r := dnsFailoverRequest(router, "DELETE", path, "{}"); r.Code != 405 {
		t.Fatal("verb", r.Code)
	}
}
