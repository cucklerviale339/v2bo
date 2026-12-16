package admin

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	usersvc "forest/go-api/internal/user"
)

func TestPostgresInvestigationDeleteProtectsLiveAllocations(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprint("enabled=", enabled), func(t *testing.T) {
			f := newInvestigationIntegration(t)
			g := f.group("range.example")
			if err := f.s.EditInvestigation(f.ctx, InvestigationEdit{ID: g.ID, Revision: g.Revision, Name: "manual", Host: "192.0.2.250", ManualOnly: true}); err != nil {
				t.Fatal(err)
			}
			g = f.group("192.0.2.250")
			f.exec(`INSERT INTO v2_dispatch_investigation_delivery VALUES($1,$2,11,$3)`, g.ID, g.Generation, time.Now().Unix())
			f.exec(`INSERT INTO v2_dispatch_investigation_delivery_recent VALUES($1,$2,11,$3)`, g.ID, g.Generation, time.Now().Unix())
			f.exec(`UPDATE v2_dispatch_investigation_settings SET enabled=$1`, enabled)
			original := f.snapshot("v2_node_address_rule", "v2_node_address_group", "v2_node_address_binding", "v2_server_vmess", "v2_user")
			evidence := f.snapshot("v2_dispatch_investigation_member", "v2_dispatch_investigation_delivery", "v2_dispatch_investigation_delivery_recent", "v2_dispatch_investigation_event")
			other := f.group("base.example")
			if err := f.s.DeleteDispatchMonitors(f.ctx, []string{g.Host}); err == nil || !strings.Contains(err.Error(), "生效分配") {
				t.Fatal("expected a protected monitor", err)
			}
			if !reflect.DeepEqual(original, f.snapshot("v2_node_address_rule", "v2_node_address_group", "v2_node_address_binding", "v2_server_vmess", "v2_user")) {
				t.Fatal("original configuration changed")
			}
			if !reflect.DeepEqual(evidence, f.snapshot("v2_dispatch_investigation_member", "v2_dispatch_investigation_delivery", "v2_dispatch_investigation_delivery_recent", "v2_dispatch_investigation_event")) {
				t.Fatal("deletion erased membership or evidence")
			}
			var active bool
			if err := f.db.QueryRow(`SELECT active FROM v2_dispatch_investigation_group WHERE id=$1`, g.ID).Scan(&active); err != nil || !active {
				t.Fatal("active group was changed", active, err)
			}
			view, err := f.s.GetInvestigation(f.ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			found, history := false, false
			for _, shown := range view.Groups {
				found = found || shown.ID == g.ID
			}
			for _, event := range view.Events {
				history = history || event.GroupID == g.ID
			}
			if !found || !history {
				t.Fatal("missing protected allocation or history")
			}
			if got := f.group(other.Host); !reflect.DeepEqual(got, other) {
				t.Fatal("unrelated group changed", got)
			}
			u := usersvc.NewDBService(f.s.cfg, f.db)
			servers, err := u.Servers(f.ctx, 11, "")
			if err != nil || fmt.Sprint(servers[0]["host"]) != g.Host {
				t.Fatal("protected assignment was changed", servers, err)
			}
			if err = f.s.SaveDispatchMonitor(f.ctx, DispatchMonitorSaveRequest{Host: g.Host, CheckPort: 18443, Enabled: false, CheckIntervalSec: 30, TCPTimeoutMS: 500}); err != nil {
				t.Fatal(err)
			}
			if err = f.s.investigationCycle(f.ctx); err != nil {
				t.Fatal(err)
			}
			servers, err = u.Servers(f.ctx, 11, "")
			if err != nil || fmt.Sprint(servers[0]["host"]) != g.Host {
				t.Fatal("pausing probes changed delivery")
			}
		})
	}
}

func TestPostgresInvestigationDeleteExistingTombstoneWhileOff(t *testing.T) {
	f := newInvestigationIntegration(t)
	g := f.group("range.example")
	f.exec(`UPDATE v2_dispatch_investigation_settings SET enabled=FALSE`)
	f.exec(`UPDATE v2_dispatch_monitor SET deleted=TRUE,enabled=FALSE WHERE id=$1`, g.MonitorID)
	if err := f.s.InitializeDispatchMonitorSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	view, err := f.s.GetInvestigation(f.ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range view.Groups {
		if got.ID == g.ID {
			t.Fatal("old deleted group retained")
		}
	}
	if view.Settings.Enabled {
		t.Fatal("cleanup changed master switch")
	}
	found := false
	for _, e := range view.Events {
		if e.GroupID == g.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("history of retired monitor not discoverable")
	}
	before := f.snapshot("v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_investigation_event")
	if err = f.s.InitializeDispatchMonitorSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_investigation_event")) {
		t.Fatal("repeat cleanup not idempotent")
	}
}

func TestPostgresInvestigationDeleteRollbackIsAtomic(t *testing.T) {
	f := newInvestigationIntegration(t)
	g := f.group("range.example")
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at) VALUES(87,'[1]','free','aaa-available.example','443',443,'1','tcp',1,1,1)`)
	tables := []string{"v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_investigation_event"}
	before := f.snapshot(tables...)
	if err := f.s.DeleteDispatchMonitors(f.ctx, []string{"aaa-available.example", g.Host}); err == nil || !strings.Contains(err.Error(), "生效分配") {
		t.Fatal("expected atomic failure", err)
	}
	if !reflect.DeepEqual(before, f.snapshot(tables...)) {
		t.Fatal("failed deletion partially committed")
	}
}
