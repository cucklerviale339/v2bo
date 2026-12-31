package admin

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func registrationFixture(t *testing.T) *investigationIntegration {
	t.Helper()
	f, _, _, _ := entryFixture(t)
	f.enableLifecycle()
	f.exec(`DELETE FROM v2_node_address_rule;
 UPDATE v2_server_vmess SET host='bucket.example(1-11),range.example(D30),base.example' WHERE id=7;
 UPDATE v2_user SET group_id=2 WHERE id=16;
 UPDATE v2_user SET expired_at=1 WHERE id=17;`)
	f.exec(`UPDATE v2_user SET created_at=$1 WHERE id IN(11,12,13,14,16,17)`, time.Now().Unix()-30*86400)
	return f
}

func (f *investigationIntegration) syncRegistration() {
	f.t.Helper()
	if err := f.s.bootstrapInvestigation(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

func TestPostgresRegistrationDirectDayTransition(t *testing.T) {
	f := registrationFixture(t)
	f.save("bucket.example", f.pid)
	releasePathFixture(t, f.ctx, f)
	f.syncRegistration()
	g := f.group("range.example")
	if !reflect.DeepEqual(investigationGroupIDs(g), []int64{11, 12, 13, 14}) ||
		!reflect.DeepEqual(investigationGroupIDs(f.group("base.example")), []int64{15, 42, 150}) ||
		!reflect.DeepEqual(investigationGroupIDs(f.group("bucket.example")), []int64{5}) {
		t.Fatal("incorrect branch rosters", f.groups())
	}
	f.assertUserHosts(11, "range.example")
	f.assertUserHosts(15, "base.example")
	f.assertUserHosts(5, "bucket.example")
	g = f.readyToPromote(g, []int64{11, 12, 13, 14})
	f.execProcess(g.ID)
	if err := f.s.TriggerInvestigation(f.ctx, InvestigationAction{ID: g.ID, Revision: g.Revision}); err == nil {
		t.Fatal("healthy direct route accepted manual split")
	}
	f.exec(`UPDATE v2_user SET created_at=1 WHERE id IN(11,12)`)
	// A subscription changes at the boundary, before the next monitor tick.
	f.assertUserHosts(11, "bucket.example")
	f.assertUserHosts(12, "base.example")
	f.syncRegistration()
	current := f.group("range.example")
	if !reflect.DeepEqual(investigationGroupIDs(current), []int64{13, 14}) || current.Generation != g.Generation || current.ReadyAt != g.ReadyAt || current.EpochAt != g.EpochAt {
		t.Fatal("changed probe round", current)
	}
	if !reflect.DeepEqual(investigationGroupIDs(f.group("base.example")), []int64{12, 15, 42, 150}) || len(f.groups()) != 3 {
		t.Fatal("duplicate/default assignments", f.groups())
	}
	before := f.snapshot("v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_investigation_event", "v2_dispatch_monitor")
	f.syncRegistration()
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_investigation_event", "v2_dispatch_monitor")) {
		t.Fatal("unchanged registration sync wrote a new round")
	}
}

func TestPostgresRegistrationOldObservations(t *testing.T) {
	f := registrationFixture(t)
	g := f.group("range.example")
	base := f.group("base.example")
	f.exec(`UPDATE v2_dispatch_investigation_group SET active=false WHERE id=$1`, g.ID)
	f.exec(`INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,group_id,user_id) SELECT $1,'base.example',$1,id FROM v2_user WHERE id IN(11,12,13,14)`, base.ID)
	f.exec(`DELETE FROM v2_dispatch_investigation_member WHERE group_id=$1 AND user_id NOT IN(11,12,13,14)`, g.ID)
	for _, child := range []struct {
		id     int64
		host   string
		frozen bool
		users  []int64
	}{
		{301, "192.0.2.231", false, []int64{11, 12}},
		{302, "192.0.2.232", true, []int64{13}},
		{303, "192.0.2.233", false, []int64{14}},
	} {
		f.exec(`INSERT INTO v2_dispatch_investigation_group(id,root_id,parent_id,name,kind,host,monitor_id,epoch_at,created_at,roster_frozen)
 VALUES($1,$2,$2,'观察','observation',$3,$1,100,100,$4)`, child.id, g.ID, child.host, child.frozen)
		f.exec(`UPDATE v2_dispatch_investigation_member SET group_id=$1 WHERE group_id=$2 AND user_id=ANY($3::bigint[])`, child.id, g.ID, child.users)
		f.exec(`INSERT INTO v2_dispatch_investigation_event(root_id,group_id,kind,created_at,payload)
 VALUES($1,$2,'members_admitted',101,jsonb_build_object('host',$3::text,'user_ids',to_jsonb($4::bigint[])))`, g.ID, child.id, child.host, child.users)
	}
	f.exec(`INSERT INTO v2_dispatch_investigation_event(root_id,group_id,kind,first_failure_at,created_at,payload)
 VALUES($1,$1,'filtered',90,100,'{"partitions":[{"group_id":303}]}')`, g.ID)
	f.assertUserHosts(11, "192.0.2.231")
	f.exec(`ALTER TABLE v2_dispatch_investigation_event ADD CONSTRAINT reject_direct_sync CHECK (kind<>'registration_sync')`)
	if err := f.s.syncRegistrationMonitors(f.ctx); err == nil {
		t.Fatal("expected late audit failure")
	}
	f.assertUserHosts(11, "192.0.2.231")
	f.exec(`ALTER TABLE v2_dispatch_investigation_event DROP CONSTRAINT reject_direct_sync`)
	f.syncRegistration()
	f.syncRegistration()
	f.assertUserHosts(11, "range.example")
	f.assertUserHosts(12, "range.example")
	f.assertUserHosts(13, "192.0.2.232")
	f.assertUserHosts(14, "192.0.2.233")
	next := f.group("range.example")
	if next.ID == g.ID || !reflect.DeepEqual(investigationGroupIDs(next), []int64{11, 12}) || !reflect.DeepEqual(investigationGroupIDs(f.group("base.example")), []int64{15, 42, 150}) {
		t.Fatal("misattributed history or overlap", f.groups())
	}
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_investigation_event WHERE kind='registration_restored' AND group_id=301`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestPostgresRegistrationShortOutageAndNewSubscriber(t *testing.T) {
	f := registrationFixture(t)
	releasePathFixture(t, f.ctx, f)
	f.syncRegistration()
	g := f.group("range.example")
	f.outage(g, []int64{11, 12})
	// A later success cuts the continuous failure window below ten minutes.
	f.exec(`UPDATE v2_dispatch_history SET success=true,payload=jsonb_set(payload,'{success}','true'::jsonb)
 WHERE target_id=$1 AND source='entry' AND sequence=5`, g.MonitorID)
	f.execProcess(g.ID)
	short := f.group(g.Host)
	if !strings.Contains(short.Reason, "10 分钟") {
		t.Fatal(short.Reason)
	}
	if err := f.s.TriggerInvestigation(f.ctx, InvestigationAction{ID: g.ID, Revision: short.Revision}); err == nil || !strings.Contains(err.Error(), "10 分钟") {
		t.Fatal("short failure bypassed", err)
	}
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 VALUES(180,'new@example.test','hash',lpad('180',36,'0'),lpad('180',32,'0'),1,1,1000000,$1,$1)`, time.Now().Unix())
	f.assertUserHosts(180, g.Host)
	f.syncRegistration()
	current := f.group(g.Host)
	if !reflect.DeepEqual(investigationGroupIDs(current), []int64{11, 12, 13, 14, 180}) || current.Generation != short.Generation || current.ReadyAt != short.ReadyAt || len(f.groups()) != 2 || f.successfulEvents() != 0 {
		t.Fatal("membership changed monitoring round or used a spare", current)
	}
}

func TestPostgresRegistrationNodeDefaultsAndExplicitOverrides(t *testing.T) {
	f := registrationFixture(t)
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 VALUES(8,'[1]','other node','bucket.example(1-11),young.example(D30),second.example','443',443,'1','tcp',1,1,1);
 INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('inside.example','["14"]',1,1);`)
	f.save("young.example", f.pid)
	f.save("second.example", f.pid)
	releasePathFixture(t, f.ctx, f)
	feedback := makeManualRoster(t, f)
	if err := f.s.EditInvestigation(WithAddressActor(f.ctx, 7), lifecycleEditRequest(feedback, "13")); err != nil {
		t.Fatal(err)
	}
	f.syncRegistration()
	f.assertUserHosts(12, "range.example", "young.example")
	f.assertUserHosts(13, feedback.Host)
	f.assertUserHosts(14, "inside.example")
	f.assertUserHosts(15, "base.example", "second.example")
	f.assertUserHosts(5, "bucket.example")
	for _, host := range []string{"range.example", "young.example"} {
		if ids := investigationGroupIDs(f.group(host)); !reflect.DeepEqual(ids, []int64{11, 12}) {
			t.Fatal("overridden user entered direct monitor", host, ids)
		}
	}
	f.exec(`UPDATE v2_user SET created_at=1 WHERE id=12`)
	f.assertUserHosts(12, "base.example", "second.example")
}

func TestPostgresRegistrationEarlyReceiptRequiresFailover(t *testing.T) {
	f := registrationFixture(t)
	f.syncRegistration()
	g := f.group("range.example")
	f.outage(g, []int64{11, 12})
	f.exec(`INSERT INTO v2_dispatch_host_exposure(host,user_id,first_at,last_at) VALUES($1,13,$2,$2)`, g.Host, time.Now().Unix()-850)
	f.execProcess(g.ID)
	var incomplete bool
	if err := f.db.QueryRow(`SELECT payload->'evidence'->>'receipts_incomplete'='true' FROM v2_dispatch_investigation_event WHERE group_id=$1 AND kind='recovered'`, g.ID).Scan(&incomplete); err != nil || !incomplete || f.successfulEvents() != 0 {
		t.Fatal("unattributed receipt was used to partition a roster", err, incomplete, f.groups())
	}
}

func TestPostgresRegistrationFailureOnly(t *testing.T) {
	for _, host := range []string{"range.example", "base.example"} {
		t.Run(host, func(t *testing.T) {
			f := registrationFixture(t)
			releasePathFixture(t, f.ctx, f)
			f.syncRegistration()
			g := f.group(host)
			ids := investigationGroupIDs(g)
			if err := f.s.TriggerInvestigation(f.ctx, InvestigationAction{ID: g.ID, Revision: g.Revision}); err == nil {
				t.Fatal("no outage but accepted a trigger")
			}
			// The common fixture has one pre-existing success on base.example.
			// Start both synthetic timelines with the success in f.outage.
			f.exec(`DELETE FROM v2_dispatch_history WHERE target_id=$1 AND source='entry'`, g.MonitorID)
			f.exec(`DELETE FROM v2_dispatch_monitor_state WHERE monitor_id=$1`, g.MonitorID)
			f.outage(g, ids[:2])
			f.execProcess(g.ID)
			if f.successfulEvents() != 1 {
				t.Fatal("confirmed outage did not split", f.groups())
			}
			f.syncRegistration()
			var received, remaining []int64
			for _, child := range f.groups() {
				if child.ParentID == g.ID {
					if child.Kind == "recent" {
						received = investigationGroupIDs(child)
					}
					if child.Kind == "observation" {
						remaining = investigationGroupIDs(child)
					}
					for _, id := range investigationGroupIDs(child) {
						f.assertUserHosts(id, child.Host)
					}
				}
			}
			if !reflect.DeepEqual(received, ids[:2]) || !reflect.DeepEqual(remaining, ids[2:]) {
				t.Fatal("incorrect fault partitions", received, remaining, f.groups())
			}
		})
	}
}
