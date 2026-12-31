package admin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	u "forest/go-api/internal/user"
)

func TestAddressMonitorMissingStaleAndPartial(t *testing.T) {
	now := time.Now().Unix()
	pass, fail := true, false
	healthy := DispatchMonitorState{Online: true, ReportedAt: &now, Success: &pass}
	bad := DispatchMonitorState{Online: true, ReportedAt: &now, Success: &fail}
	stale := DispatchMonitorState{Online: true, Stale: true, ReportedAt: &now}
	for _, tc := range []struct {
		states       []DispatchMonitorState
		want, reason string
	}{
		{nil, "数据不足", "未配置探针"},
		{[]DispatchMonitorState{stale}, "数据不足", "数据过期"},
		{[]DispatchMonitorState{bad, stale}, "局部异常", "数据过期"},
		{[]DispatchMonitorState{healthy, bad}, "局部异常", ""},
		{[]DispatchMonitorState{healthy}, "正常", ""},
		{[]DispatchMonitorState{bad}, "异常", ""},
		{[]DispatchMonitorState{{Online: false}}, "数据不足", "离线"},
		{[]DispatchMonitorState{{Online: true, Stale: true}}, "数据不足", "缺少数据"},
		{[]DispatchMonitorState{{Online: true, Success: &pass}}, "数据不足", "缺少数据"},
	} {
		m := DispatchMonitor{Enabled: true, States: tc.states}
		if monitorLabel(m) != tc.want || !strings.Contains(entryHealthDetail(m), tc.reason) {
			t.Fatal("wrong evidence label", monitorLabel(m), entryHealthDetail(m))
		}
	}
}

func TestAddressAllocationAndHostMustMatchSameRoute(t *testing.T) {
	m := u.AddressMember{ID: 10, Valid: true, Rule: 42, BoundGroup: 42, Routes: []u.AddressRoute{
		{Host: "shared.test", GroupID: 11, Root: 42, Source: "业务分组"},
		{Host: "other.test", GroupID: 42, Root: 11, Source: "业务分组", ReceivedAt: 90},
	}}
	for _, v := range []struct {
		host   string
		group  int64
		filter string
		want   bool
	}{
		{"shared.test", 11, "有效订阅", true}, {"shared.test", 42, "有效订阅", false},
		{"other.test", 11, "有效订阅", false}, {"", 42, "近24小时分组回执", true},
		{"", 11, "近24小时分组回执", false}, {"", 43, "有效订阅", false},
	} {
		if got := matchMember(m, AddressQuery{Host: v.host, Allocation: v.group, Filter: v.filter}, nil); got != v.want {
			t.Errorf("wrong group drilldown: %+v result=%v", v, got)
		}
	}
}

func TestPostgresAddressMaskedAndRenewalProtection(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	f.exec(`INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at) VALUES
 (1,'fallback.example','["11","12","13"]',1,1),(1,'hold.example','["14"]',1,1)`)
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('private.example','["11","14"]',1,1)`)
	f.exec("UPDATE v2_user SET banned=1 WHERE id=13")
	f.exec("UPDATE v2_address_observation SET started_at=1")
	// Includes sites without a conversion and sites where every member has left.
	for i := 0; i < 2; i++ {
		if i == 1 {
			migrateFixture(t, ctx, f)
		}
		r, err := f.s.NodeAddressReport(ctx, 1, -1, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []struct {
			host    string
			visible int
			valid   int
		}{
			{"fallback.example", 2, 1}, {"hold.example", 0, 0},
		} {
			var id int64
			if err := f.db.QueryRow("SELECT id FROM v2_node_address_rule WHERE host=$1", v.host).Scan(&id); err != nil {
				t.Fatal(err)
			}
			x := r.Rules[id]
			if x == nil || x.Accounts != v.visible || x.Valid != v.valid || !x.Protected || r.Usage[id].Eligible || r.Usage[id].Future {
				t.Fatalf("visible and protected counts disagree for %s: %+v %+v", v.host, x, r.Usage[id])
			}
			p, err := f.s.ManageAddress(ctx, AddressCommand{Group: 1, Rule: id, Mode: "inspect", Operation: "delete"})
			if err != nil {
				t.Fatal(err)
			}
			msg := strings.Join(p.Warnings, " ")
			if !strings.Contains(msg, "另有受保护") || strings.Contains(msg, "private.example") || strings.Contains(msg, "3 个账号") {
				t.Fatal("wrong masked notice", msg)
			}
			if v.visible > 0 && !strings.Contains(msg, fmt.Sprintf("%d 个账号的直发或回退地址将改变，其中 %d 人订阅有效", v.visible, v.valid)) {
				t.Fatal("missing warning", msg)
			}
		}
	}
	for _, mode := range []string{"path", "history"} {
		if _, e := f.s.AddressPage(ctx, 1, AddressQuery{Mode: mode, User: 11}); e == nil {
			t.Fatal("private profile returned", mode)
		}
		if _, e := f.s.AddressPage(ctx, 1, AddressQuery{Mode: mode, User: 12}); e != nil {
			t.Fatal("ordinary profile unavailable", mode, e)
		}
	}
	// A masked login is not a path to reporting private or historical entries.
	f.exec("UPDATE v2_insider_rule SET enabled=0")
	if _, e := f.s.AddressPage(ctx, 1, AddressQuery{Mode: "path", User: 11}); e != nil {
		t.Fatal(e)
	}
}

func TestPostgresAddressBoardProtectsUnderlyingMember(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	migrateFixture(t, ctx, f)
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('private.example','["11"]',1,1)`)
	b, e := f.s.EntryBoard(ctx, 1, g.ID, 0)
	if e != nil || len(b.Groups) != 1 {
		t.Fatal("board", e)
	}
	v := b.Groups[0]
	if !v.Protected || v.Effective != 7 || v.Roster != 7 || v.Hidden != 0 || v.Current != 7 || len(v.Coverage) != 0 || strings.Contains(entryJSON(b), "private.example") {
		t.Fatal("covered member on board", v)
	}
	o, e := f.s.addressOverview(ctx)
	if e != nil || o.Users != 9 || strings.Contains(entryJSON(o), "private.example") {
		t.Fatal("rollup", e, o.Users)
	}
	found := false
	for _, h := range o.Hosts {
		for _, l := range h.Links {
			if l.Kind == "业务" && l.Group == g.ID {
				found = true
				if l.Members != 7 {
					t.Fatal("private roster", l)
				}
			}
		}
	}
	if !found {
		t.Fatal("missing current link")
	}
	f.exec("UPDATE v2_insider_rule SET enabled=0")
	f.assertUserHosts(11, g.Host)
}

func TestPostgresAddressRuleReferencesAreExact(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at)
 VALUES(1,'RANGE.EXAMPLE.','["11"]',1,1),(1,'range.example','["300"]',1,1)`)
	r, e := f.s.NodeAddressReport(ctx, 1, -1, false)
	if e != nil {
		t.Fatal(e)
	}
	var active, other int64
	if e = f.db.QueryRow(`SELECT max(id) FILTER(WHERE host='RANGE.EXAMPLE.'),max(id) FILTER(WHERE match_user_ids='["300"]') FROM v2_node_address_rule`).Scan(&active, &other); e != nil {
		t.Fatal(e)
	}
	if len(r.RuleRecovery[active]) != 1 || r.RuleRecovery[active][0] != g.ID || len(r.RuleRecovery[other]) != 0 {
		t.Fatal("cross-attributed origin", r.RuleRecovery)
	}
	p, e := f.s.ManageAddress(ctx, AddressCommand{Group: 1, Rule: other, Mode: "inspect", Operation: "delete"})
	if e != nil || len(p.Blocked) > 0 {
		t.Fatal(e, p.Blocked)
	}
}

func TestPostgresAddressReviewGroupAndMemberRevision(t *testing.T) {
	f, ctx, _, _ := entryFixture(t)
	report, e := f.s.NodeAddressReport(ctx, 1, -1, false)
	if e != nil {
		t.Fatal(e)
	}
	for _, op := range []string{"toggleGroup", "deleteGroup"} {
		p, e := f.s.ManageAddress(ctx, AddressCommand{Group: 1, Operation: op, Mode: "inspect", Revision: report.Revision})
		if e != nil || (op == "deleteGroup" && len(p.Blocked) == 0) || len(p.Changes) == 0 {
			t.Fatalf("review %s: %+v %v", op, p, e)
		}
		if _, err := f.s.ManageAddress(ctx, AddressCommand{Group: 1, Mode: "apply", Operation: op, Revision: report.Revision}); err == nil {
			t.Fatal("unexpected write through review", op)
		}
	}
	if _, e := f.s.AddressPage(ctx, 1, AddressQuery{Mode: "members", Revision: "changed"}); e == nil {
		t.Fatal("stale group revision")
	}
	m, e := f.s.AddressPage(ctx, 1, AddressQuery{Mode: "members", Revision: report.Revision, Page: 12})
	if e != nil || m.(map[string]any)["Page"] != 1 || m.(map[string]any)["Total"] != report.Total {
		t.Fatal("invalid page", e)
	}
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", fmt.Sprint(time.Now().Unix()))
	if _, err := f.s.ManageAddress(ctx, AddressCommand{Group: 1, Mode: "preview", Operation: "deleteGroup"}); err == nil {
		t.Fatal("review-only operation supported preview")
	}
}
