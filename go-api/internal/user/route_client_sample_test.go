package user

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func TestScopedClientSampleDoesNotTruncateOrRetainUnsafeValues(t *testing.T) {
	for _, ua := range []string{"", "  App/1.0  ", "中文 客户端", strings.Repeat("界", 170), "A(compatible; App UA)"} {
		if got := routeSampleUA(ua); got == nil || *got != strings.TrimSpace(ua) {
			t.Fatal("valid client lost")
		}
	}
	for _, ua := range []string{strings.Repeat("界", 171), strings.Repeat("a", 513), "A\x00B", "A\x01B", "A\xffB",
		"App (https://profile.example/config)", "A?TOKEN=value", "A Auth_Data=value", "Bearer fixture", "Authorization: ...", "password=..."} {
		if routeSampleUA(ua) != nil {
			t.Fatal("unsafe UA was retained or truncated into another match")
		}
	}
	if ctx := WithDeliveredRouteClient(context.Background(), ClientSampleSubscription); ctx.Value(clientDeliveryKey{}) != nil {
		t.Fatal("a request without a route trace produced a sample")
	}
}

func TestScopedClientSampleStaysWithRequest(t *testing.T) {
	s := &DBService{}
	ctx := WithAddressTrace(context.Background())
	trace := ctx.Value(addressTraceKey{}).(*addressTrace)
	trace.reset(s, 1)
	trace.routes = map[string]RouteDecision{"trojan-1": {Node: "trojan-1", User: 1}}
	trace.client = &routeClientHint{ua: routeSampleUA("one"), epoch: 2, created: 30}
	if WithDeliveredRouteClient(ctx, "unknown").Value(clientDeliveryKey{}) != nil {
		t.Fatal("arbitrary channel accepted")
	}
	sample := WithDeliveredRouteClient(ctx, ClientSampleProvider).Value(clientDeliveryKey{}).(clientDelivery)
	if sample.hint != trace.client || sample.channel != "provider" || sample.completedNS <= 0 {
		t.Fatal("sample missing request identity")
	}
	trace.reset(s, 2)
	if trace.client != nil || WithDeliveredRouteClient(ctx, ClientSampleApp).Value(clientDeliveryKey{}) != nil {
		t.Fatal("reused client hint")
	}
}

// Runs in the private schema of TestScopedPostgresSubscriptions. Its last
// check renamed the optional legacy access table to test_log_hidden.
func testPostgresRouteClientSamples(t *testing.T, ctx context.Context, db *sql.DB, s *DBService) {
	t.Helper()
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE test_log_hidden RENAME TO v2_subscribe_access_log;
 INSERT INTO v2_subscribe_access_log VALUES (5,7,'head',150),(6,7,'metadata',199),(7,8,'rejected',250)`)
	check := func(uid, at int64, expected string, known bool) {
		t.Helper()
		rows, err := readRouteAccounts(ctx, db, []routeNode{{host: "ios.example(Uios)"}}, at, []int64{uid}, nil, routeReport)
		if err != nil || len(rows) != 1 || rows[0].uaKnown != known || rows[0].ua != expected {
			t.Fatalf("client sample at %d for user %d does not match (known=%v): %v", at, uid, known, err)
		}
	}
	check(7, 300, "ios", true) // last valid legacy sample is the second row at 130
	check(8, 300, "", false)
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "300")
	delivery := func(ua, channel string, ns int64) (context.Context, RouteReceipt) {
		t.Helper()
		r := WithAddressTrace(ctx)
		nodes, err := s.Servers(r, 7, ua)
		if err != nil || len(nodes) == 0 {
			t.Fatal("sample request failed", err)
		}
		item, ok := RouteTraceOf(r, nodes[0])
		if !ok {
			t.Fatal("missing receipt identity")
		}
		r = WithDeliveredRouteClient(r, channel)
		client := r.Value(clientDeliveryKey{}).(clientDelivery)
		client.completedNS = ns
		return context.WithValue(r, clientDeliveryKey{}, client), item.Receipt(true)
	}
	record := func(r context.Context, entry RouteReceipt) {
		t.Helper()
		if err := s.RecordRouteDelivery(r, 7, []RouteReceipt{entry}); err != nil {
			t.Fatal(err)
		}
	}
	first, a := delivery("ios", ClientSampleProvider, 1)
	second, b := delivery("desktop", ClientSampleApp, 2)
	record(second, b)
	record(first, a) // Delayed write, same second.
	check(7, 299, "ios", true)
	check(7, 300, "desktop", true)
	check(8, 300, "", false)
	var current string
	if err := db.QueryRowContext(ctx, `SELECT channel FROM v2_entry_client_sample WHERE user_id=7`).Scan(&current); err != nil || current != "app" {
		t.Fatal(current, err)
	}
	actual, err := RouteDecisions(ctx, db, 300, []int64{7}, nil)
	if err != nil || len(actual) != 3 {
		t.Fatalf("desktop still got the iOS-only node: %v", err)
	}
	explicit := "ios"
	actual, err = RouteDecisions(ctx, db, 300, []int64{7}, &explicit)
	if err != nil || len(actual) != 4 || actual[2].Unknown {
		t.Fatalf("explicit client did not take precedence: %v", err)
	}
	if _, err := s.Servers(second, 7, "refreshed"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRouteDelivery(second, 7, []RouteReceipt{b}); err == nil {
		t.Fatal("stale sample accepted on reused request")
	}
	check(7, 300, "desktop", true)
	exec(`ALTER TABLE v2_subscribe_access_log RENAME TO test_log_hidden`)
	check(7, 300, "desktop", true)
	exec(`ALTER TABLE test_log_hidden RENAME TO v2_subscribe_access_log`)
	record(delivery("", ClientSampleSubscription, 3))
	check(7, 300, "", true)
	record(delivery(strings.Repeat("x", 513), ClientSampleNodes, 4))
	check(7, 300, "", false)
	record(delivery("new", ClientSampleApp, 5))
	check(7, 300, "new", true)
	check(7, 300+90*86400+1, "", false)
	stale, c := delivery("stale", ClientSampleProvider, 6)
	exec(`UPDATE v2_entry_routing SET epoch=epoch+1 WHERE id=1`)
	record(stale, c)
	check(7, 300, "ios", true)
	retired, original := delivery("previous-client", ClientSampleNodes, 7)
	exec(`DELETE FROM v2_user WHERE id=7`)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM v2_entry_client_sample WHERE user_id=7`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("sample survived account deletion: %d %v", n, err)
	}
	exec(`INSERT INTO v2_user(id,created_at) VALUES(7,301)`)
	record(retired, original)
	check(7, 302, "", false)
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM v2_entry_client_sample WHERE user_id=7`).Scan(&n); err != nil || n != 0 {
		t.Fatal("delayed client sample crossed an account re-creation", err)
	}
}
