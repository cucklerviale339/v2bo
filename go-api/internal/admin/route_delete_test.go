package admin

import (
	"reflect"
	"testing"
	"time"

	"forest/go-api/internal/platform/postgres"
)

func TestPostgresRouteAdminDeleteEmptyHistoricalSources(t *testing.T) {
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	base := newSplitIntegration(t)
	if err := base.s.ensureInvestigation(base.ctx); err != nil {
		t.Fatal(err)
	}
	f := &managementFixture{splitIntegration: base, ctx: WithAddressActor(base.ctx, 888)}
	// Historical rosters and links stay in place. The current assignment
	// belongs to a child whose parent and root numbers must remain unchanged.
	f.exec(`INSERT INTO v2_dispatch_investigation_group(id,root_id,parent_id,name,kind,host,monitor_id,epoch_at,created_at,address_id)
 VALUES(14,14,0,'old A','observation','base.example',(SELECT id FROM v2_dispatch_monitor WHERE host='base.example'),1,1,1),
 (27,27,0,'old B','observation','range.example',(SELECT id FROM v2_dispatch_monitor WHERE host='range.example'),1,1,1),
 (275,14,14,'live','observation','child.example',0,1,1,1);
 INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) VALUES(14,'base.example',5,14);
 INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(15,27,1);
 INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at) VALUES(1,1,'[]',1);
 INSERT INTO v2_entry_scope_member(address_id,user_id,link_id,old_rule_id)
 SELECT 1,user_id,link_id,1 FROM v2_dispatch_investigation_member WHERE group_id=14;
 INSERT INTO v2_dispatch_investigation_confirmation(group_id,generation,confirmed_at) VALUES(14,1,1);
 INSERT INTO v2_dispatch_investigation_incident(group_id,generation,probe_id,version,first_failure_at,last_success_at,baseline,uncertain,sequence,reported_at)
 VALUES(27,1,1,1,2,1,true,false,1,2);
 INSERT INTO v2_dispatch_investigation_event(root_id,group_id,kind,created_at,payload) VALUES(14,14,'filtered',1,'{}');
 INSERT INTO v2_entry_incident(event_id,group_id,host,monitor_id,created_at,snapshot,closed_at) VALUES(1,14,'base.example',0,1,'{}',2);
 INSERT INTO v2_entry_origin_map(address_id,user_id,original_group,original_root,origin_host,group_id,reason) VALUES(1,5,14,14,'base.example',14,'explicit');
 INSERT INTO v2_entry_restriction(user_id,source_group,confirmed_at) VALUES(42,27,1);
 INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source) VALUES(1,5,275,1,'manual')`)
	if _, err := f.db.ExecContext(f.ctx, `DELETE FROM v2_dispatch_investigation_group WHERE id=14`); err == nil {
		t.Fatal("legacy foreign-key protection was lost before cutover")
	}
	f.exec(`UPDATE v2_entry_routing SET enabled=true,switched_at=1 WHERE id=1;
 INSERT INTO v2_entry_auto_checkpoint(group_id,address_id,generation,scope_key,checked_at) VALUES(14,1,1,'test',1)`)
	f.exec(`INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,epoch,source,host,port,delivered_at,precise)
 VALUES(5,'vmess-7',1,14,1,'group','base.example',443,$1,true)`, time.Now().Unix()-10)
	f.s.invalidateDispatchCatalog()
	f.check(5, "vmess-7", "group", "child.example")
	facts := []string{"v2_dispatch_investigation_member", "v2_dispatch_global_member", "v2_entry_scope_member",
		"v2_dispatch_investigation_confirmation", "v2_dispatch_investigation_incident", "v2_dispatch_investigation_event",
		"v2_entry_incident", "v2_entry_origin_map", "v2_entry_restriction", "v2_entry_assignment", "v2_entry_receipt",
		"v2_dispatch_monitor", "v2_dispatch_monitor_state", "v2_entry_timeline"}
	before := f.snapshot(facts...)
	state := []string{"v2_entry_group_identity", "v2_entry_auto_checkpoint", "v2_entry_cooldown", "v2_dispatch_investigation_group", "v2_entry_change"}
	uncommitted := f.snapshot(state...)
	c := RouteCommand{Action: "deleteEmpty", Address: 1, Groups: []int64{27, 14, 14}}
	p := f.preview(c)
	if len(p.Warnings) != 0 || len(p.DeletedGroups) != 2 || p.DeletedGroups[0].ID != 14 || p.DeletedGroups[1].Name != "old B" || p.DeletedGroups[1].Address != 1 ||
		p.Changed != 0 || p.Total != 0 || !reflect.DeepEqual(uncommitted, f.snapshot(state...)) {
		t.Fatal("incorrect or persistent delete preview", p)
	}
	v := f.apply(c)
	if v.Group != 0 || !reflect.DeepEqual(v.DeletedGroups, p.DeletedGroups) || !reflect.DeepEqual(before, f.snapshot(facts...)) {
		t.Fatal("deletion changed unrelated history or resources", v)
	}
	if err := postgres.EnsureNodeAddressSchema(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := f.db.QueryRow(`SELECT NOT EXISTS(SELECT FROM v2_dispatch_investigation_group WHERE id IN(14,27))
 AND (SELECT count(*) FROM v2_entry_group_identity WHERE id IN(14,27) AND deleted_at>0 AND address_id=1 AND epoch=1)=2
 AND NOT EXISTS(SELECT FROM v2_entry_auto_checkpoint WHERE group_id IN(14,27))
 AND NOT EXISTS(SELECT FROM v2_entry_cooldown WHERE host='base.example')
 AND EXISTS(SELECT FROM v2_entry_cooldown WHERE host='range.example' AND until_at>released_at)`).Scan(&ok); err != nil || !ok {
		t.Fatal("groups not deleted or incorrect cooldown/checkpoint", err)
	}
	history, err := f.s.RoutePlanRead(f.ctx, "board", RouteQuery{Address: 1, History: true})
	if err != nil {
		t.Fatal(err)
	}
	g := history.(RouteBoard).Groups
	if len(g) != 1 || g[0].ID != 275 || g[0].Root != 14 || g[0].Parent != 14 || g[0].Total != 1 {
		t.Fatal("unexpected group history or ancestry", g)
	}
	d, err := f.s.RoutePlanRead(f.ctx, "change", RouteQuery{Change: v.ID})
	if err != nil {
		t.Fatal(err)
	}
	audit := d.(routeDetail)
	if audit.Change.Recoverable || !reflect.DeepEqual(audit.Change.Sources, []int64{14, 27}) || !reflect.DeepEqual(audit.DeletedGroups, v.DeletedGroups) {
		t.Fatal("incorrect deletion record", audit)
	}
	if got := f.members(RouteQuery{Group: 14, Filter: "actual", All: true}); !reflect.DeepEqual(got.IDs, []int64{5}) {
		t.Fatal("old receipt no longer attributable", got)
	}
	for _, q := range []RouteQuery{{Group: 14}, {Group: 14, Filter: "actual", Address: 2}, {Group: 9999, Filter: "actual"}} {
		if _, err = f.s.RoutePlanRead(f.ctx, "members", q); err == nil {
			t.Fatal("accepted deleted roster or mismatched history", q)
		}
	}
	f.check(5, "vmess-7", "group", "child.example")
	f.deny(c)
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(f.ctx, "SET LOCAL forest.route_command='on'"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(f.ctx, `INSERT INTO v2_dispatch_investigation_group(id,name,kind,host,monitor_id,epoch_at,created_at,address_id)
 VALUES(14,'reuse','observation','again.example',0,1,1,1)`); err == nil {
		t.Fatal("historical group number reused")
	}
}

func TestPostgresRouteAdminDeleteEmptyGuards(t *testing.T) {
	f := startRouteAdmin(t)
	scopedFixtureEdit(t, f.splitIntegration, `INSERT INTO v2_node_address_group(id,name,created_at,updated_at) VALUES(2,'other',1,1);
 INSERT INTO v2_dispatch_investigation_group(id,name,kind,host,monitor_id,epoch_at,created_at,address_id,active)
 SELECT n,'g'||n,'observation','g'||n||'.example',0,1,1,CASE WHEN n=22 THEN 2 ELSE 1 END,n<>23 FROM generate_series(20,31) n;
 UPDATE v2_dispatch_investigation_group SET route_scope='global' WHERE id=24;
 UPDATE v2_entry_scope_policy SET receive_group=25,enabled=false WHERE address_id=1;
 INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,note) VALUES(26,1,'g26.example',0,'{}',1,2,'test');
 INSERT INTO v2_entry_change(id,actor,request_id,request_hash,command,group_id,created_at,summary,detail,address_id,routing_epoch,marked_at)
 VALUES(900,1,'test-900','test','split',27,1,'{}','{}',1,1,0),(901,1,'test-901','test','move',28,1,'{}','{}',1,1,2),
 (902,0,'test-902','test','temporary',31,1,'{}','{}',1,1,0),
 (903,0,'test-903','test','temporary',20,1,'{}','{}',1,1,0),
 (904,1,'test-904','test','keep',20,2,'{}','{}',1,1,0);
 INSERT INTO v2_entry_change_member(change_id,address_id,user_id,previous_group,following_group,previous_version,following_version)
 VALUES(900,1,5,29,27,1,2);
 UPDATE v2_user SET expired_at=1 WHERE id=15;
 UPDATE v2_entry_assignment SET group_id=30 WHERE user_id=15 AND address_id=1`)
	tables := []string{"v2_dispatch_investigation_group", "v2_entry_group_identity", "v2_entry_assignment", "v2_entry_maintenance", "v2_entry_cooldown", "v2_entry_change"}
	before := f.snapshot(tables...)
	for _, bad := range []int64{-1, 0, 22, 24, 25, 26, 27, 28, 29, 30, 31, 405, 9999} {
		f.deny(RouteCommand{Action: "deleteEmpty", Address: 1, Groups: []int64{20, bad}})
	}
	for _, invalid := range []RouteCommand{
		{Groups: []int64{20}}, {Address: 1}, {Address: 1, Group: 20},
		{Address: 1, Groups: []int64{20}, Target: 405}, {Address: 1, Groups: []int64{20}, Users: []int64{5}},
		{Address: 1, Groups: []int64{20}, Nodes: []string{"vmess-7"}}, {Address: 1, Groups: []int64{20}, Event: 900},
	} {
		invalid.Action = "deleteEmpty"
		f.deny(invalid)
	}
	c := RouteCommand{Action: "deleteEmpty", Address: 1, Groups: []int64{20, 21}}
	if _, err := f.s.previewAutomaticRoute(f.ctx, c); err == nil {
		t.Fatal("automatic deletion accepted")
	}
	if !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("invalid batch changed state")
	}
	c.Revision = f.preview(c).Revision
	c.Request = "stale-empty-deletion"
	c.Mode = "apply"
	f.apply(RouteCommand{Action: "move", Address: 1, Target: 21, Users: []int64{5}})
	changed := f.snapshot(tables...)
	if _, err := f.s.ManageRoutes(f.ctx, c); err == nil || !reflect.DeepEqual(changed, f.snapshot(tables...)) {
		t.Fatal("stale batch deleted a group after a member joined")
	}
	v := f.apply(RouteCommand{Action: "deleteEmpty", Address: 1, Groups: []int64{20}})
	if v.Group != 20 || len(v.DeletedGroups) != 1 || v.Total != 0 {
		t.Fatal("incorrect single deletion result", v)
	}
	f.check(5, "vmess-7", "group", "g21.example")
	beforeArchived := f.snapshot("v2_entry_cooldown", "v2_entry_assignment")
	archived := f.apply(RouteCommand{Action: "deleteEmpty", Address: 1, Groups: []int64{23}})
	if archived.Group != 23 || len(archived.DeletedGroups) != 1 || archived.DeletedGroups[0].Active ||
		!reflect.DeepEqual(beforeArchived, f.snapshot("v2_entry_cooldown", "v2_entry_assignment")) {
		t.Fatal("removing historical empty group reserved a host or changed routing")
	}
	f.deny(RouteCommand{Action: "deleteEmpty", Address: 1, Groups: []int64{23}})
}
