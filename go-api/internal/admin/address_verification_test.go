package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"forest/go-api/internal/config"
	u "forest/go-api/internal/user"
)

func TestPostgresAddressCrossGroup(t *testing.T) {
	f := newInvestigationIntegration(t)
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	f.exec(`INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'other group',1,1);
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','group two','base.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(2,'vmess',8,1,1);
 INSERT INTO v2_node_address_rule(group_id,host,match_user_id_ranges,created_at,updated_at) VALUES(2,'range.example','["10-100"]',1,1)`)
	summary, err := f.s.addressOverview(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Groups != 2 || summary.Users != 10 {
		t.Fatalf("overview did not deduplicate: %d / %d", summary.Groups, summary.Users)
	}
	var found bool
	for _, h := range summary.Hosts {
		if h.Host == "range.example" {
			found = true
			if h.Users != 8 || len(h.Owners) != 2 || len(h.Groups) != 2 {
				t.Fatal(h)
			}
		}
	}
	if !found {
		t.Fatal("missing rollup")
	}
	if _, err := f.s.addressPath(f.ctx, 11); err != nil {
		t.Fatal(err)
	}
	page := func() AddressReport {
		v, err := f.s.AddressPage(f.ctx, 1, AddressQuery{})
		if err != nil {
			t.Fatal(err)
		}
		return v.(AddressReport)
	}
	r := page()
	if r.Total != 10 {
		t.Fatal(r.Total)
	}
	f.exec("UPDATE v2_user SET banned=1 WHERE id=11")
	if page().Total != 9 {
		t.Fatal("external account mutation did not invalidate cache")
	}
	f.exec("UPDATE v2_dispatch_investigation_group SET host='different.example' WHERE host='range.example'")
	if page().Hosts["different.example"] == nil {
		t.Fatal("external group did not invalidate cache")
	}
	_, err = f.s.ManageAddress(WithAddressActor(f.ctx, 72), AddressCommand{Operation: "carrier", Mode: "apply", Probe: f.pid, Carrier: "电信"})
	if err != nil {
		t.Fatal(err)
	}
	if page().Carriers[f.pid] != "电信" {
		t.Fatal("carrier assignment")
	}
}
func TestPostgresAddressLifecycle(t *testing.T) {
	f := newInvestigationIntegration(t)
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "")
	f.exec("UPDATE v2_address_observation SET started_at=1")
	f.exec(`INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at) VALUES
 (1,'unused.example','["6"]',1,1),(1,'future.example','["900000"]',1,1)`)
	id := func(h string) int64 {
		var v int64
		if err := f.db.QueryRow("SELECT id FROM v2_node_address_rule WHERE host=$1", h).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	idle, future := id("unused.example"), id("future.example")
	r, err := f.s.NodeAddressReport(f.ctx, 1, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Usage[idle].Eligible || r.Usage[future].Eligible || !r.Usage[future].Future {
		t.Fatal("future and dormant rule classification", r.Usage)
	}
	ctx := u.WithAddressTrace(f.ctx)
	u.ConfirmAddressTrace(ctx, []u.AddressEvidence{{Group: 1, Rule: idle, Direct: true}, {Group: 1, Rule: idle, Direct: true}})
	svc := u.NewDBService(config.Config{}, f.db)
	if err := svc.RecordAddressDelivery(ctx, 11, []string{"unused.example"}); err != nil {
		t.Fatal(err)
	}
	trend, err := f.s.addressTrend(f.ctx, 1, idle)
	if err != nil {
		t.Fatal(err)
	}
	d := trend.([]AddressDay)
	if len(d) != 1 || d[0].Hits != 1 || d[0].Directs != 1 {
		t.Fatal("daily count", d)
	}
	r, err = f.s.NodeAddressReport(f.ctx, 1, 0, false)
	if err != nil || r.Usage[idle].Eligible || r.Usage[idle].LastDirect == 0 {
		t.Fatal("last seen", err, r.Usage)
	}
	result, err := f.s.AddressPage(f.ctx, 1, AddressQuery{Mode: "history", User: 11, From: time.Now().Unix() + 600})
	if err != nil || len(result.([]json.RawMessage)) > 0 {
		t.Fatal("ignored date filter", err)
	}
}

// Run only against a disposable schema created by the integration fixture.
func TestPostgresAddressLoad(t *testing.T) {
	if os.Getenv("FOREST_ADDRESS_LOAD_TEST") != "1" {
		t.Skip("load test disabled")
	}
	f := newInvestigationIntegration(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 SELECT n,'load-'||n||'@example.invalid','unusable',md5(n::text)::uuid,md5(n::text),1,1,1000,1,1 FROM generate_series(2000,51999) n;
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 SELECT n,'[1]','test '||n,'base.example','443',443,'1','tcp',1,1,1 FROM generate_series(101,114) n;
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
 SELECT 1,'vmess',n,1,1 FROM generate_series(101,114) n;
 INSERT INTO v2_node_address_rule(group_id,host,match_user_id_ranges,created_at,updated_at)
 SELECT 1,'range-'||n||'.example',json_build_array((n*1000+2000)||'-'||(n*1000+2999))::text,1,1 FROM generate_series(0,49) n`)
	start := time.Now()
	v, err := f.s.AddressPage(ctx, 1, AddressQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r := v.(AddressReport)
	if r.Total != 50010 || r.Direct < 50000 || len(r.Rules) != 51 {
		t.Fatal("load totals", r.Total, r.Direct, len(r.Rules))
	}
	t.Logf("50010 accounts, 15 nodes, 51 rules cold %v", time.Since(start))
	start = time.Now()
	var wg sync.WaitGroup
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, err := f.s.AddressPage(ctx, 1, AddressQuery{Mode: "members", Search: fmt.Sprint(2000 + i)})
			if err != nil {
				t.Error(err)
				return
			}
			if v.(map[string]any)["Total"] != 1 {
				t.Error("search mismatch")
			}
		}(n)
	}
	wg.Wait()
	t.Logf("eight parallel cached searches %v", time.Since(start))
}
func TestPostgresAddressOwnershipOnly(t *testing.T) {
	f := newInvestigationIntegration(t)
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	group, err := f.s.ListNodeAddressGroups(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := AddressCommand{Operation: "save", Mode: "preview", Group: 1, Revision: group[0].Revision, Value: &NodeAddressRuleRecord{MatchUserIDs: []string{"11"}, Host: "range.example", Enabled: 1}}
	p, err := f.s.ManageAddress(f.ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blocked) != 0 || p.Impact == nil || p.Impact.Affected != 0 || p.Impact.Ownership != 1 || p.Impact.Changed != 1 || len(p.Impact.Rows) != 1 || p.Impact.Rows[0].ID != 11 || p.Impact.Rows[0].Reason != "仅规则归属变化" {
		t.Fatalf("ownership-only change: %+v", p.Impact)
	}
	g := f.group("range.example")
	f.exec("INSERT INTO v2_dispatch_investigation_member(group_id,root_id,user_id,origin_host) VALUES($1,$2,11,'alternate.example')", g.ID, g.RootID)
	summary, err := f.s.addressOverview(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var business int
	for _, entry := range summary.Hosts {
		for _, link := range entry.Links {
			if link.Group == g.ID && link.Kind == "业务" {
				business++
				if link.Members != 8 {
					t.Fatal("duplicate member", link)
				}
			}
		}
	}
	if business != 1 {
		t.Fatal("duplicate group links", business)
	}
}
func TestPostgresAddressConcurrentHistory(t *testing.T) {
	f := newInvestigationIntegration(t)
	service := u.NewDBService(config.Config{}, f.db)
	ctx := u.WithAddressTrace(f.ctx)
	u.ConfirmAddressTrace(ctx, []u.AddressEvidence{{Group: 1, Rule: 1, Direct: true}})
	var wg sync.WaitGroup
	for i := 0; i < 28; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := service.RecordAddressDelivery(ctx, 11, []string{"a.example"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var count, hits int
	if err := f.db.QueryRow("SELECT count(*),(SELECT sum(hits) FROM v2_address_rule_daily WHERE rule_id=1) FROM v2_address_delivery WHERE user_id=11").Scan(&count, &hits); err != nil || count != 20 || hits != 28 {
		t.Fatal("retention or concurrent counts", count, hits, err)
	}
}
func TestPostgresAddressOriginalReferences(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.exec(`UPDATE v2_server_vmess SET host='original.example(UAndroid),ORIGINAL.EXAMPLE.(UApple),fallback.example' WHERE id=7`)
	verify := func() AddressOverview {
		summary, err := f.s.addressOverview(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range summary.Hosts {
			if row.Host != "original.example" {
				continue
			}
			if len(row.Origins) != 1 || row.Origins[0].Group != 1 || len(row.Origins[0].Nodes) != 1 || !row.Origins[0].Conditional || row.Users != 0 || row.Direct != 0 {
				t.Fatalf("original address counted as a delivery or duplicated: %+v", row)
			}
			return summary
		}
		t.Fatal("conditional address missing")
		return summary
	}
	verify()
	f.exec("UPDATE v2_node_address_group SET enabled=0 WHERE id=1")
	off := verify()
	if off.Groups != 0 || off.Users != 0 {
		t.Fatal("inactive group inflated totals")
	}
}
