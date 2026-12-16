package httpapi

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"forest/go-api/internal/config"
	"forest/go-api/internal/platform/postgres"
	"forest/go-api/internal/session"
	usersvc "forest/go-api/internal/user"
)

// The HTTP identity and profile are fixtures. Authorization of individual
// nodes, group membership, rendering, request tracing and receipts all use the
// real DBService against freshly populated tables in a private test schema.
type scopedClientFixture struct {
	*fakeUserService
	store *usersvc.DBService
}

func (s *scopedClientFixture) Servers(ctx context.Context, id int64, ua string) ([]map[string]any, error) {
	return s.store.Servers(ctx, id, ua)
}
func (s *scopedClientFixture) ClientEntryGroups(ctx context.Context, id int64) ([]usersvc.ClientEntryGroup, error) {
	return s.store.ClientEntryGroups(ctx, id)
}
func (s *scopedClientFixture) RecordRouteDelivery(ctx context.Context, id int64, e []usersvc.RouteReceipt) error {
	return s.store.RecordRouteDelivery(ctx, id, e)
}
func (s *scopedClientFixture) MarkRouteDeliveryFailure(ctx context.Context) error {
	return s.store.MarkRouteDeliveryFailure(ctx)
}

func TestScopedPostgresClientResponsesAndProviderIsolation(t *testing.T) {
	dsn := os.Getenv("DNS_FAILOVER_TEST_DSN")
	if dsn == "" {
		t.Skip("DNS_FAILOVER_TEST_DSN not set")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("test DSN must be a PostgreSQL URL")
	}
	root, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	schema := fmt.Sprintf("client_route_test_%d", time.Now().UnixNano())
	if _, err := root.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := root.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	params := parsed.Query()
	params.Set("search_path", schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("pgx", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE v2_user(id bigint primary key,group_id int default 5,plan_id int default 1,banned smallint default 0,
 created_at int default 1,u bigint default 0,d bigint default 0,transfer_enable bigint default 100,expired_at bigint);
CREATE TABLE v2_runtime_kv(k text primary key,v text,expire_at bigint);
INSERT INTO v2_user(id) SELECT generate_series(10,15);
UPDATE v2_user SET expired_at=100 WHERE id=14`)
	for _, kind := range []string{"shadowsocks", "vmess", "trojan", "tuic", "hysteria", "vless", "anytls", "v2node"} {
		exec("CREATE TABLE v2_server_" + kind + ` (id bigint primary key,name text,host text,port text,group_id text default '[5]',"show" smallint default 1,sort int,network text default 'tcp')`)
	}
	if err := postgres.EnsureNodeAddressSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := postgres.EnsureClientEntrySchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO v2_server_trojan(id,name,host,port) VALUES
(1,'First','original.example','443,8443'),(2,'Second','shared.example','443');
INSERT INTO v2_client_entry_group(id,code,name,display_name,strategy,remote_enabled,created_at,updated_at) VALUES
(1,'asia','Asia','Asia','ordered-fallback',1,1,1),(2,'second','Secondary','Secondary','ordered-fallback',0,1,1);
INSERT INTO v2_client_entry_group_member(entry_group_id,server_type,server_id,created_at,updated_at) VALUES
(1,'trojan',1,1,1),(1,'trojan',2,1,1),(2,'trojan',2,1,1);
INSERT INTO v2_client_entry_group_ip(entry_group_id,ip,created_at,updated_at) VALUES(1,'legacy-a.example',1,1),(1,'legacy-b.example',1,1);
INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(10,'Scope',1,1);
INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(10,'trojan',1,1,1);
INSERT INTO v2_dispatch_investigation_group(id,address_id,name,kind,host,monitor_id,epoch_at,created_at) VALUES(101,10,'One','candidate','shared.example',1,2,2);
INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
 SELECT 10,id,101,2,'test' FROM v2_user;
INSERT INTO v2_insider_rule(id,match_user_ids,host,extra_nodes,extra_nodes_position,created_at,updated_at) VALUES
(1,'["11"]','global.example','[]','replace',1,1),
(2,'["12","14"]','','["trojan://example@extra.example:443#Additional"]','replace',1,1),
(3,'["13"]','','["trojan://example@extra.example:443#Additional"]','before',1,1),
(4,'["15"]','','["trojan://example@extra.example:443#Duplicate","trojan://second@extra.example:443#Duplicate"]','replace',1,1);`)
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "500")
	cfg := config.Config{AppURL: "https://panel.example", ShowInfoToServerEnable: true}
	svc := &scopedClientFixture{
		fakeUserService: &fakeUserService{resolvedClientUserID: 10, subscribe: usersvc.Subscribe{Token: "fixture", UUID: "example"}},
		store:           usersvc.NewDBService(cfg, db),
	}
	auth := &fakeSessionService{user: &session.Identity{ID: 10}}
	resolver := &fakeClientEntryRemoteResolver{ipsByCode: map[string][]string{"asia": {"legacy-remote.example"}}}
	router := NewRouter(cfg, WithUserService(svc), WithSessionService(auth), WithClientEntryRemoteResolver(resolver))
	type counts struct{ group, plain, inside, extra, unknown int }
	count := func(uid int64) counts {
		t.Helper()
		var got counts
		err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE precise AND source='group' AND group_id=101 AND address_id=10 AND node='trojan-1'),
count(*) FILTER (WHERE precise AND source='default' AND node='trojan-2'),
count(*) FILTER (WHERE precise AND source='insider' AND rule_id=1),
count(*) FILTER (WHERE precise AND source='extra' AND group_id=0 AND rule_id IN (2,3,4)),
count(*) FILTER (WHERE NOT precise) FROM v2_entry_receipt WHERE user_id=$1`, uid).Scan(&got.group, &got.plain, &got.inside, &got.extra, &got.unknown)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	agent := ""
	request := func(id int64, path, etag string, status int, want counts) *httptest.ResponseRecorder {
		t.Helper()
		auth.user.ID = id
		svc.resolvedClientUserID = id
		req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		req.Header.Set("User-Agent", agent)
		if strings.HasPrefix(path, "/api/v1/user/") {
			req.Header.Set("Authorization", "fixture")
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		before := count(id)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("id %d path %s status %d, want %d", id, path, res.Code, status)
		}
		after := count(id)
		delta := counts{after.group - before.group, after.plain - before.plain, after.inside - before.inside, after.extra - before.extra, after.unknown - before.unknown}
		if delta != want {
			t.Fatalf("id %d path %s receipt counts %+v, want %+v", id, path, delta, want)
		}
		if strings.Contains(path, "/forest/") && !strings.Contains(res.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("cacheable personalized response %s", path)
		}
		return res
	}
	const provider = "/api/v1/client/forest/entry-provider?token=fixture&code="
	const runtime = "/api/v1/user/forest/runtime-profile"
	const subscribe = "/api/v1/client/subscribe?token=fixture&flag="
	const fetch = "/api/v1/user/server/fetch"
	sample := func(uid int64, channel, ua string) {
		t.Helper()
		var gotChannel, gotUA string
		err := db.QueryRowContext(ctx, `SELECT channel,user_agent FROM v2_entry_client_sample WHERE user_id=$1`, uid).Scan(&gotChannel, &gotUA)
		if channel == "" && err == sql.ErrNoRows {
			return
		}
		if err != nil || gotChannel != channel || gotUA != ua {
			t.Fatalf("user %d sample %s %q: %v; expected %s %q", uid, gotChannel, gotUA, err, channel, ua)
		}
	}
	legacy := request(10, provider+"asia", "", 200, counts{}).Body.String()
	if !strings.Contains(legacy, "legacy-a.example") || !strings.Contains(legacy, "legacy-b.example") || !strings.Contains(legacy, "legacy-remote.example") || resolver.lastGroup.Code != "asia" {
		t.Fatal("legacy candidate expansion changed before activation")
	}
	resolver.lastGroup = usersvc.ClientEntryGroup{}
	exec("UPDATE v2_entry_routing SET enabled=true,epoch=4,switched_at=200 WHERE id=1")
	profile := request(10, runtime, "", 200, counts{}).Body.String()
	if !strings.Contains(profile, "Secondary") || !strings.Contains(profile, "Asia") {
		t.Fatal("a current presentation group disappeared")
	}
	both := counts{group: 1, plain: 1}
	// A real net/http handler suppresses the response body on HEAD even when
	// Write reports success. Exercise each tracked route through this path.
	func() {
		server := httptest.NewServer(router)
		defer server.Close()
		for _, path := range []string{provider + "asia", "/api/v1/client/app/getConfig?token=fixture", subscribe + "general", fetch} {
			before := count(10)
			req, err := http.NewRequestWithContext(ctx, http.MethodHead, server.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if path == fetch {
				req.Header.Set("Authorization", "fixture")
			}
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || len(raw) != 0 || res.StatusCode != http.StatusOK || count(10) != before {
				t.Fatalf("HEAD changed receipt evidence or response body %s status %d", path, res.StatusCode)
			}
		}
	}()
	sample(10, "", "")
	agent = "Provider client"
	request(10, provider+"asia", "", 200, both)
	sample(10, "provider", agent)
	agent = "App client"
	request(10, "/api/v1/client/app/getConfig?token=fixture", "", 200, both)
	sample(10, "app", agent)
	agent = "Subscription client"
	request(10, subscribe+"general", "", 200, both)
	sample(10, "subscription", agent)
	agent = "Nodes client"
	etag := request(10, fetch, "", 200, both).Header().Get("ETag")
	sample(10, "nodes", agent)
	if etag == "" {
		t.Fatal("missing entity tag for sample test")
	}
	agent = "Metadata only"
	request(10, fetch, etag, 304, counts{})
	request(10, runtime, "", 200, counts{})
	request(10, subscribe+"shadowrocket-module", "", 200, counts{})
	request(10, provider+"missing", "", 404, counts{})
	sample(10, "nodes", "Nodes client")
	sample(11, "", "")
	agent = ""
	request(10, provider+"asia", "", 200, both)
	sample(10, "provider", "")
	for _, path := range []string{provider + "asia", "/api/v1/client/app/getConfig?token=fixture", subscribe + "clash", subscribe + "sing-box", subscribe + "surge", subscribe + "loon", subscribe + "quantumult%20x", subscribe + "shadowrocket", subscribe + "general"} {
		res := request(10, path, "", 200, both)
		if strings.Contains(res.Body.String(), "legacy-") || strings.Contains(res.Body.String(), "original.example") {
			t.Fatalf("a prior candidate was exposed at %s", path)
		}
	}
	tag := request(10, fetch, "", 200, both).Header().Get("ETag")
	if tag == "" {
		t.Fatal("no profile version")
	}
	request(10, fetch, tag, 304, counts{})
	request(10, subscribe+"shadowrocket-module", "", 200, counts{})
	request(10, provider+"second", "", 200, counts{plain: 1})
	request(11, provider+"asia", "", 200, counts{inside: 2})
	request(11, fetch, tag, 200, counts{inside: 2})
	request(12, provider+"asia", "", 404, counts{})
	only := request(12, runtime, "", 200, counts{}).Body.String()
	if strings.Contains(only, "Asia") || !strings.Contains(only, forestExtraCode) {
		t.Fatal("replacement exposed original presentation groups")
	}
	request(12, provider+forestExtraCode, "", 200, counts{extra: 1})
	for _, path := range []string{"/api/v1/client/app/getConfig?token=fixture", subscribe + "clash", subscribe + "sing-box", subscribe + "sing-box%201.12.0", subscribe + "surge", subscribe + "surfboard", subscribe + "shadowrocket", subscribe + "general"} {
		request(12, path, "", 200, counts{extra: 1})
	}
	request(12, subscribe+"shadowsocks", "", 422, counts{})
	request(13, provider+"asia", "", 200, both)
	request(13, provider+forestExtraCode, "", 200, counts{extra: 1})
	request(13, subscribe+"clash", "", 200, counts{group: 1, plain: 1, extra: 1})
	request(14, provider+forestExtraCode, "", 404, counts{})
	request(14, fetch, "", 200, counts{})
	sample(14, "", "")
	request(15, fetch, "", 200, counts{extra: 2})
	request(15, subscribe+"general", "", 200, counts{unknown: 1})
	if resolver.lastGroup.Code != "" {
		t.Fatal("active profiles consulted legacy remote candidates")
	}
	var failure int64
	if err := db.QueryRowContext(ctx, "SELECT failure_at FROM v2_entry_receipt_issue WHERE id=1").Scan(&failure); err != nil || failure != 0 {
		t.Fatalf("receipt gap %d: %v", failure, err)
	}
}
