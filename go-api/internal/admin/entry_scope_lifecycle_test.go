package admin

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	u "forest/go-api/internal/user"
)

func TestPostgresEntryScopeReleasePromotionAndExit(t *testing.T) {
	for _, mode := range []string{"range", "fully removed rule"} {
		t.Run(mode, func(t *testing.T) {
			f, ctx, g, _ := entryFixture(t)
			f.enableLifecycle()
			if mode != "range" {
				f.exec(`UPDATE v2_node_address_rule SET match_user_id_ranges='[]',match_user_ids='["11","12","13","14","15","16","17","42"]' WHERE group_id=1`)
			}
			g = f.readyToPromote(g, []int64{11, 12, 13, 14})
			before := f.snapshot("v2_dispatch_stability_receipt", "v2_dispatch_investigation_group", "v2_dispatch_investigation_member")
			releaseEntryFixture(t, ctx, f)
			if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_stability_receipt", "v2_dispatch_investigation_group", "v2_dispatch_investigation_member")) {
				t.Fatal("conversion changed observation clocks")
			}
			releasePathFixture(t, ctx, f)
			f.execProcess(g.ID)
			stable := f.stageGroup("stable")
			f.assertUserHosts(11, stable.Host)
			stable = f.readyToPromote(stable, []int64{11, 12})
			f.execProcess(stable.ID)
			white := f.stageGroup("whitelist")
			f.assertUserHosts(11, white.Host)
			f.assertUserHosts(13, stable.Host)
			f.assertUserHosts(17, g.Host)
			bound, e := u.ScopeGroups(ctx, f.db, 1)
			if e != nil || bound[11] != white.ID || bound[13] != stable.ID || bound[17] != g.ID || len(bound) != 8 {
				t.Fatal("promotion", bound, e)
			}
			req := lifecycleEditRequest(white, "11")
			req.StopAdmission = true
			if e = f.s.EditInvestigation(ctx, req); e != nil {
				t.Fatal(e)
			}
			f.assertUserHosts(11, white.Host)
			f.assertUserHosts(12, g.Host)
			bound, e = u.ScopeGroups(ctx, f.db, 1)
			if e != nil || bound[12] != 0 || bound[11] != white.ID || len(bound) != 7 {
				t.Fatal("release", bound, e)
			}
			if e = f.s.bootstrapInvestigation(ctx); e != nil {
				t.Fatal(e)
			}
			f.assertUserHosts(12, g.Host)
			if _, e = ReviewEntryMembers(ctx, f.db, EntryMemberOptions{Rollback: true, Address: 1}); e == nil {
				t.Fatal("undo after promotion")
			}
		})
	}
}

func TestPostgresEntryScopeReleaseSnapshotAndFeedback(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec("UPDATE v2_dispatch_investigation_group SET host='active.example' WHERE id=$1", g.ID)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,route_scope,epoch_at,created_at) VALUES(1001,'feedback','candidate','global.example',$1,'global',1,1)`, g.MonitorID)
	f.exec(`INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) SELECT 12,id,1 FROM v2_dispatch_investigation_group WHERE host='global.example'`)
	service := u.NewDBService(f.s.cfg, f.db)
	get := func(ctx context.Context, id int64, want string) error {
		nodes, err := service.Servers(ctx, id, "Shadowrocket")
		if err != nil {
			return fmt.Errorf("subscription %w", err)
		}
		if len(nodes) != 1 || fmt.Sprint(nodes[0]["host"]) != want {
			return fmt.Errorf("user %d unexpected destination", id)
		}
		return nil
	}
	if e := get(ctx, 11, "active.example"); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 24; i++ {
			if e := get(ctx, 11, "active.example"); e != nil {
				done <- e
				return
			}
			if e := get(ctx, 12, "global.example"); e != nil {
				done <- e
				return
			}
		}
		done <- nil
	}()
	r, e := UpgradeEntryRouting(ctx, f.db)
	if e0 := <-done; e0 != nil {
		t.Fatal(e0)
	}
	if e != nil || !r.Committed {
		t.Fatal(r, e)
	}
	// A non-manual global candidate must keep the underlying link without taking
	// precedence over a global address. The same is true when the address
	// happens to equal the origin of a different business assignment.
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('range.example','["11","12"]',1,1)`)
	for _, uid := range []int64{11, 12} {
		if e = get(ctx, uid, "range.example"); e != nil {
			t.Fatal("global address was remapped", e)
		}
	}
	f.exec("DELETE FROM v2_insider_rule WHERE host='range.example'")
	if e = get(ctx, 12, "global.example"); e != nil {
		t.Fatal("feedback not restored", e)
	}
	f.exec("DELETE FROM v2_dispatch_global_member WHERE user_id=12")
	f.db.SetMaxOpenConns(1)
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if e = get(short, 12, "active.example"); e != nil {
		t.Fatal("single-connection reader or feedback exit", e)
	}
}
