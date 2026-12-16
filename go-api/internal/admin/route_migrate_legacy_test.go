package admin

import (
	u "forest/go-api/internal/user"
	"strings"
	"testing"
)

func TestRouteCompareChangedDestinationsAndUnknownAreSeparate(t *testing.T) {
	prev := []u.RouteDecision{{User: 2, Node: "vmess-1", Source: "rule", Host: "a.example"}, {User: 2, Node: "vmess-2", Source: "rule", Host: "a.example"}, {User: 3, Node: "vmess-1", Unknown: true}, {User: 3, Node: "vmess-2", Unknown: true}}
	next := append([]u.RouteDecision(nil), prev...)
	next[0].Host = "b.example"
	next[1].Host = "c.example"
	v, err := compareRouteMigration(prev, next, map[int64]bool{2: true, 3: true})
	if err != nil || v.Changed != 1 || v.ChangedNodes != 2 || len(v.Differences) != 2 || v.Differences[0].OldHost != "a.example" || v.Differences[1].NewHost != "c.example" || len(v.UnknownIDs) != 1 || v.UnknownIDs[0] != 3 {
		t.Fatal(v, err)
	}
	for _, d := range []comparedRoute{{Host: "invalid://not-a-host"}, {Host: "opaque.example", Source: "extra"}, {Host: "guess.example", Unknown: true}} {
		if migrationHost(d) != "" {
			t.Fatal("unverified or private host", d.Source)
		}
	}
}

func TestRouteCompareSourceOnlyIncludesEachUserOnceAcrossBatches(t *testing.T) {
	prev := []u.RouteDecision{
		{User: 5, Node: "vmess-1", Source: "rule", Rule: 8, Unknown: true},
		{User: 2, Node: "vmess-2", Source: "rule", Rule: 8, Host: "a.example"},
		{User: 2, Node: "vmess-1", Source: "rule", Rule: 8, Host: "a.example"},
		{User: 3, Node: "vmess-2", Source: "rule", Rule: 8, Host: "a.example"},
		{User: 3, Node: "vmess-1", Source: "rule", Rule: 8, Host: "a.example"},
		{User: 12, Node: "vmess-1", Source: "rule", Rule: 8, Host: "a.example"},
	}
	next := append([]u.RouteDecision(nil), prev...)
	for i := range next {
		next[i].Source, next[i].Rule = "default", 0
	}
	next[4].Host = "b.example"
	total := RouteComparison{Sources: map[string]int{}}
	for _, batch := range []map[int64]bool{{2: true, 3: true, 5: true}, {12: true}} {
		part, err := compareRouteMigration(prev, next, batch)
		if err != nil {
			t.Fatal(err)
		}
		total.merge(part)
	}
	if total.Changed != 1 || total.ChangedNodes != 1 || total.SameHost != 3 || len(total.SameHostIDs) != 3 ||
		total.SameHostIDs[0] != 2 || total.SameHostIDs[1] != 5 || total.SameHostIDs[2] != 12 ||
		total.Unknown != 1 || len(total.UnknownIDs) != 1 || total.UnknownIDs[0] != 5 {
		t.Fatalf("inconsistent source-only and unknown lists: %+v", total)
	}
}

func TestPostgresRouteLegacyTransferRequiresWinnerAndRoster(t *testing.T) {
	f := newSplitIntegration(t)
	if err := f.s.ensureInvestigation(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,route_scope)
 VALUES(401,401,'roster','observation','moved.example',0,1,1,'business');
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES
 (401,'range.example',5,401),(401,'range.example',15,401),(401,'range.example',42,401);
 INSERT INTO v2_node_address_rule(group_id,host,match_user_ids,created_at,updated_at) VALUES(1,'direct.example','["42"]',1,1);
 INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'second',1,1)`)
	run := func(c RouteMigration) RouteMigrationReport {
		res, err := MigrateRoutes(f.ctx, f.db, c)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 2}); err == nil || !strings.Contains(err.Error(), "范围 #1") {
		t.Fatal("wrong destination", err)
	}
	p := run(RouteMigration{Scope: 1})
	if p.LegacyLinks != 1 || p.Assignments != 1 || p.Origins != 3 || p.Applied || p.Effective.Changed != 1 {
		t.Fatal("only #15 has both pieces of evidence, #42 direct retires", p)
	}
	run(RouteMigration{Scope: 1, Confirm: p.Revision})
	a := &managementFixture{splitIntegration: f, ctx: WithAddressActor(f.ctx, 789)}
	a.check(5, "vmess-7", "default", "base.example")
	a.check(15, "vmess-7", "group", "moved.example")
	a.check(42, "vmess-7", "default", "base.example")
	back := run(RouteMigration{Rollback: true})
	run(RouteMigration{Rollback: true, Confirm: back.Revision})
	// A V7 scope is authoritative even when old, deliberately retained rules
	// would still match a user whose explicit link is no longer present.
	f.exec(`INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at) VALUES(1,1,'[]',1)`)
	if next := run(RouteMigration{Scope: 1}); next.Assignments != 0 || next.LegacyLinks != 0 {
		t.Fatal(next)
	}
}

func TestPostgresRouteMigrationDetectsLegacyGlobalConflicts(t *testing.T) {
	f := newSplitIntegration(t)
	if err := f.s.ensureInvestigation(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,match_user_id_ranges,created_at,updated_at) VALUES
 ('a.example','[5,15]','["311-451"]',1,1),('b.example','0042,+005','[]',1,1)`)
	conflict := func(why string) {
		if _, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1}); err == nil || !strings.Contains(err.Error(), why) {
			t.Fatal(why, err)
		}
	}
	conflict("同级重叠 5")
	f.exec(`UPDATE v2_insider_rule SET match_user_ids='["311"]',match_user_id_ranges='451-567' WHERE host='b.example'`)
	conflict("同级重叠 451")
	f.exec(`UPDATE v2_insider_rule SET match_user_id_ranges='[]' WHERE host='b.example'`)
	if r, err := MigrateRoutes(f.ctx, f.db, RouteMigration{Scope: 1}); err != nil || r.Applied {
		t.Fatal("exact overriding a range must be supported", err)
	}
}
