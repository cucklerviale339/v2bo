package admin

import (
	"strings"
	"testing"
	"time"

	u "forest/go-api/internal/user"
)

func TestPostgresEntryScopeReceiptAttribution(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','other node','base.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at) VALUES(1,'vmess',8,1,1)`)
	releasePathFixture(t, ctx, f)
	at := time.Now().Unix()
	f.exec(`INSERT INTO v2_entry_observation(user_id,node,group_id,generation,root_id,origin_host,address_id,host,ordinary_revision,relation_version,delivered_at)
 SELECT m.user_id,'vmess-'||j,g.id,g.generation,m.root_id,m.origin_host,
 CASE WHEN m.user_id=13 THEN 2 ELSE 1 END,g.host,0,m.entry_version+CASE WHEN m.user_id=14 THEN 1 ELSE 0 END,
 $2::bigint-CASE WHEN m.user_id=12 THEN 86400 ELSE j END
 FROM v2_dispatch_investigation_member m JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
 CROSS JOIN generate_series(7,8) j WHERE g.id=$1 AND m.user_id IN(11,12,13,14,16)`, g.ID, at)
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('inside.example','["16"]',1,1)`)
	report := func() AddressReport {
		r, err := f.s.NodeAddressReport(ctx, 1, -1, false)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	checkOverview := func() {
		t.Helper()
		o, e := f.s.addressOverview(ctx)
		if e != nil {
			t.Fatal(e)
		}
		for _, issue := range o.Issues {
			if issue.Group == 1 && (issue.Kind == "未命中" || issue.Kind == "全部覆盖") {
				t.Fatal("normal default or fixed assignment flagged as a problem", issue)
			}
		}
	}
	r := report()
	checkOverview()
	if n := r.GroupReceipts[g.Host]; n.Users != 1 || n.Last != at-7 {
		t.Fatal("receipt counts", n)
	}
	if strings.Contains(entryJSON(r), "inside.example") || strings.Contains(entryJSON(r), "Membership") || r.Scope.Bound != 7 {
		t.Fatal("private or unlisted attribution exposed")
	}
	hits := 0
	for _, m := range r.All {
		if matchMember(m, AddressQuery{Filter: "近24小时分组回执", Host: g.Host}, r.Health) {
			if m.ID != 11 {
				t.Fatal("wrong receipt", m.ID)
			}
			hits++
		}
	}
	if hits != 1 {
		t.Fatal("non-distinct count", hits)
	}
	f.exec("UPDATE v2_dispatch_investigation_group SET generation=generation+1 WHERE id=$1", g.ID)
	if report().GroupReceipts[g.Host].Users != 0 {
		t.Fatal("old generation counted")
	}
	f.exec("UPDATE v2_node_address_group SET fixed_host='fixed.example' WHERE id=1")
	r = report()
	checkOverview()
	if len(r.GroupReceipts) != 0 || r.Direct != 0 || r.SourceUsers["统一入口"] != 9 {
		t.Fatal("unattributable fixed host counted", r.SourceUsers)
	}
	if v, err := u.ScopeGroups(ctx, f.db, 1); err != nil || v[16] != g.ID {
		t.Fatal("underlying member lost", err)
	}
}
