package admin

import (
	"maps"
	"strings"
	"testing"
)

func TestScopedResourceOwnershipAndAliases(t *testing.T) {
	refs := routeResources{}
	refs.add("Host.TEST.", routeResource{Owner: 1, Name: "A"})
	refs.add("host.test", routeResource{Owner: 1, Name: "A"})
	if shared, cooling := refs.occupied("host.test", 1); shared || cooling || len(refs["host.test"]) != 1 {
		t.Fatal(refs)
	}
	refs.add("host.test", routeResource{Owner: -1, Name: "global"})
	if shared, _ := refs.occupied("HOST.TEST.", 1); !shared {
		t.Fatal("rule identity confused with group ID")
	}
	refs.add("::ffff:192.0.2.1", routeResource{Cooling: true})
	if shared, cooling := refs.occupied("192.0.2.1", 0); shared || !cooling {
		t.Fatal("lost canonical cooldown")
	}
	refs.add("192.0.2.1", routeResource{Name: "default"})
	if shared, cooling := refs.occupied("192.0.2.1", 0); !shared || !cooling {
		t.Fatal("missing combined reservation")
	}
	refs.add("a.example", routeResource{Owner: 6, Name: "A"})
	refs.reserveAliases([]routeAlias{{"a.example", "192.0.2.2"}, {"b.example", "192.0.2.2"}})
	if shared, _ := refs.occupied("b.example", 0); !shared {
		t.Fatal("second name did not inherit backend reservation")
	}
	if shared, _ := refs.occupied("192.0.2.2", 6); shared {
		t.Fatal("own resolution counted as a separate owner")
	}
}

func TestPostgresScopedPoolExcludesRetiredAndOccupiedResources(t *testing.T) {
	f, _ := newScopedAutoFixture(t)
	f.report(f.pid, f.tasks(f.pid)["range.example"], 1, 1, 0)
	f.pool("192.0.2.42", "192.0.2.81", "192.0.2.82", "192.0.2.83", "192.0.2.84")
	at, _ := addressClock()
	f.exec(`INSERT INTO v2_entry_cooldown(host,released_at,until_at) VALUES('192.0.2.81',$1::bigint,$1::bigint+1000)`, at)
	f.exec(`INSERT INTO v2_entry_receipt(user_id,epoch,host,port,delivered_at)
     VALUES(15,1,'192.0.2.82',18443,$1)`, at-5)
	scopedFixtureEdit(t, f, `INSERT INTO v2_insider_rule(match_user_ids,extra_nodes,extra_nodes_position,enabled,created_at,updated_at)
   VALUES('["99991"]','["trojan://example@192.0.2.83:18443#test"]','before',1,1,1)`)
	// The retired table is deliberately unavailable here. The scoped resource
	// selector must use the new inventory even for delete and manual list actions.
	f.exec(`ALTER TABLE v2_node_address_rule RENAME TO archived_fixture_rules`)
	defer f.exec(`ALTER TABLE archived_fixture_rules RENAME TO v2_node_address_rule`)
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	refs, err := scopedRouteResources(f.ctx, tx, at)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		host            string
		owner           int64
		shared, cooling bool
	}{
		{"base.example", 0, true, false}, {"range.example", 405, true, false}, {"range.example", 0, true, false},
		{"192.0.2.42", 0, true, false}, {"192.0.2.81", 0, false, false}, {"192.0.2.82", 0, false, false}, {"192.0.2.83", 0, true, false},
	} {
		shared, cooling := refs.occupied(test.host, test.owner)
		if shared != test.shared || cooling != test.cooling {
			t.Fatal(test, shared, cooling)
		}
	}
	pool, err := f.s.autoAvailable(f.ctx, tx, 18443, at, 5)
	if err != nil || len(pool) != 3 || pool[0].Host != "192.0.2.81" || pool[1].Host != "192.0.2.82" || pool[2].Host != "192.0.2.84" {
		t.Fatal("unexpected automatic reserve", pool, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	entries, err := f.s.ListDispatchPool(f.ctx)
	if err != nil || len(entries) != 5 {
		t.Fatal(entries, err)
	}
	var occupied int64
	for _, item := range entries {
		if (item.IP != "192.0.2.42" && item.IP != "192.0.2.83") != item.Available {
			t.Fatal("automatic and manual inventory disagree", item)
		}
		if strings.Contains(strings.Join(item.References, ","), "trojan://") {
			t.Fatal("extra subscription content reached the inventory")
		}
		if item.IP == "192.0.2.83" {
			occupied = item.ID
		}
	}
	if _, e := f.s.DeleteDispatchPool(f.ctx, []int64{occupied}); e == nil {
		t.Fatal("deleted resource used by extra subscription")
	}
}

func TestPostgresScopedPoolRequiresAllProbesOnSelectedPort(t *testing.T) {
	f, _ := newScopedAutoFixture(t)
	f.pool("192.0.2.231")
	f.poolAtPort(443, "192.0.2.231")
	check := func(port int64, want int) {
		t.Helper()
		at, _ := addressClock()
		tx, e := f.db.BeginTx(f.ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		out, e := f.s.autoAvailable(f.ctx, tx, port, at, 2)
		if e != nil || len(out) != want {
			t.Fatal(out, want, e)
		}
	}
	check(0, 1) // two targets on one address cannot serve two groups
	check(443, 1)
	check(18443, 1)
	check(9443, 0)
	f.exec(`UPDATE v2_dispatch_check_binding b SET success=false FROM v2_dispatch_check_target t
   WHERE t.id=b.target_id AND t.port=443`)
	check(443, 0)
	check(18443, 1)
	check(0, 1)
	f.exec(`UPDATE v2_dispatch_check_binding SET success=true`)
	second := f.probe("offline peer")
	f.exec(`UPDATE v2_dns_probe SET last_heartbeat_at=1 WHERE id=$1`, second)
	check(443, 0)
	check(18443, 0)
	check(0, 0)
	pool, err := f.s.ListDispatchPool(f.ctx)
	if err != nil || len(pool) != 2 {
		t.Fatal(err, pool)
	}
	for _, p := range pool {
		if p.Available {
			t.Fatal("offline probe allowed recycling", p)
		}
	}
}

func TestPostgresScopedOutageCannotCrossScopeSharedControls(t *testing.T) {
	f, _ := multiProbeAutoFixture(t)
	scopedFixtureEdit(t, f, `INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'another',1,1)`)
	scopedFixtureEdit(t, f, `INSERT INTO v2_dispatch_investigation_group
   (id,root_id,name,kind,host,monitor_id,epoch_at,created_at,address_id,policy)
   VALUES(406,406,'other test','observation','range.example',0,1,1,2,'fixed')`)
	scopedFixtureEdit(t, f, `INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
   VALUES (2,15,406,1,'manual')`)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "temporary" || c.Address != 1 || c.Group != 405 || len(c.Users) != 0 {
		t.Fatal("shared failure triggered member action", c)
	}
	before := f.snapshot("v2_entry_assignment", "v2_dispatch_monitor", "v2_dispatch_monitor_probe")
	scopedAutoApply(t, f, c)
	if !maps.Equal(before, f.snapshot("v2_entry_assignment", "v2_dispatch_monitor", "v2_dispatch_monitor_probe")) {
		t.Fatal("shared monitoring or member state changed")
	}
	var untouched bool
	if err := f.db.QueryRow(`SELECT host='range.example' AND temporary_host='' AND revision=1 FROM v2_dispatch_investigation_group WHERE id=406`).Scan(&untouched); err != nil || !untouched {
		t.Fatal("other group was affected", err)
	}
}
