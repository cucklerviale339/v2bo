package admin

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

// This uses a disposable PostgreSQL schema and an in-memory notifier.
func TestPostgresGroupedDNSProbeIncidents(t *testing.T) {
	t.Setenv("FOREST_TG_MONITOR_QUIET", "1")
	f := newDispatchDeleteIntegration(t)
	ctx := f.ctx
	if err := f.s.ensureDNSFailoverSchema(ctx); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO v2_dns_probe(id,name,token_hash,enabled,created_at,updated_at)
 VALUES (1,'华东',repeat('a',64),1,1,1),(2,'华南',repeat('b',64),1,1,1);
 INSERT INTO v2_dns_failover_group(id,name,domain_id,domain,record_id,subdomain,created_at,updated_at)
 VALUES(1,'首页',1,'example.test',1,'a',1,1),(2,'订阅',1,'example.test',2,'b',1,1);
 INSERT INTO v2_dns_failover_group_probe(group_id,probe_id,created_at,updated_at)
 VALUES (1,1,1,1),(1,2,1,1),(2,2,1,1),(2,1,1,1)`)
	notifier := &dnsFailoverWorkerNotifier{}
	s := f.s
	s.dnsFailoverNotifier = notifier
	now := time.Now().Unix()
	change := func(group, since, at int64) {
		t.Helper()
		tx, e := f.db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		snapshot := dnsFailoverWorkerSnapshot{Rule: DNSFailoverRuleRecord{ID: group}, ProbeIDs: []int64{1, 2}}
		if group == 2 {
			snapshot.ProbeIDs = []int64{2, 1}
		}
		if since == 0 {
			e = recordDNSFailoverIncident(ctx, tx, snapshot, dnsFailoverReasonAllProbesOffline, nil, "per-rule down", nil, at)
		} else {
			snapshot.ActiveIncidentType = dnsFailoverReasonAllProbesOffline
			snapshot.ActiveIncidentSince = sql.NullInt64{Int64: since, Valid: true}
			e = clearDNSFailoverIncident(ctx, tx, snapshot, nil, "per-rule up", nil, at)
		}
		if e != nil {
			t.Fatal(e)
		}
		if e = tx.Commit(); e != nil {
			t.Fatal(e)
		}
	}
	drain := func(want int) {
		t.Helper()
		if err := s.drainPendingDNSFailoverNotifications(ctx, 8); err != nil {
			t.Fatal(err)
		}
		if len(notifier.messages) != want {
			t.Fatalf("got %v, want %d notifications", notifier.messages, want)
		}
	}
	reconcile := func(at int64) {
		t.Helper()
		c, e := f.db.Conn(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		if e = reconcileDNSProbeNotifications(ctx, c, at); e != nil {
			t.Fatal(e)
		}
	}
	count := func(query string, want int) {
		t.Helper()
		var n int
		if e := f.db.QueryRowContext(ctx, query).Scan(&n); e != nil || n != want {
			t.Fatal("count", n, want, e, query)
		}
	}
	// Rapid flaps produce neither an opening nor a recovery notice.
	change(1, 0, now-1100)
	reconcile(now - 850)
	change(1, now-1100, now-845)
	drain(0)
	// A pending opening is no longer useful after recovery.
	change(1, 0, now-800)
	reconcile(now - 500)
	count(`SELECT count(*) FROM v2_dns_failover_event WHERE dedupe_key LIKE 'tg-probe:open:%'`, 1)
	change(1, now-800, now-492)
	drain(0)
	// An unrelated notification must not wait for suppressed alerts.
	f.exec(`INSERT INTO v2_dns_failover_event(group_id,event_type,message,created_at) VALUES(1,'failover','normal switch',1)`)
	drain(1)
	if notifier.messages[0] != "normal switch" {
		t.Fatal(notifier.messages)
	}
	change(1, 0, now-400)
	change(2, 0, now-200)
	drain(2)
	if !strings.Contains(notifier.messages[1], "持续离线") || !strings.Contains(notifier.messages[1], "首页") || !strings.Contains(notifier.messages[1], "订阅") || !strings.Contains(notifier.messages[1], "北京时间") {
		t.Fatal(notifier.messages)
	}
	change(1, now-400, now-110)
	drain(2)
	// A restart and a change of notification preference cannot strand
	// a delivered opening. Existing episodes must still close exactly once.
	t.Setenv("FOREST_TG_MONITOR_QUIET", "0")
	s = f.newService()
	if e := s.ensureDNSFailoverSchema(ctx); e != nil {
		t.Fatal(e)
	}
	s.dnsFailoverNotifier = notifier
	drain(2)
	change(2, now-200, now-10)
	drain(3)
	drain(3)
	if !strings.Contains(notifier.messages[2], "已解除") {
		t.Fatal(notifier.messages)
	}
	// New incidents revert to the existing notification behaviour.
	change(1, 0, now)
	drain(4)
	if notifier.messages[3] != "per-rule down" {
		t.Fatal(notifier.messages)
	}
	f.exec(`UPDATE v2_dns_failover_event SET created_at=1 WHERE dedupe_key LIKE 'tg-probe:%'`)
	if e := s.cleanupDNSFailoverRetention(ctx); e != nil {
		t.Fatal(e)
	}
	count(`SELECT count(*) FROM v2_dns_failover_event WHERE dedupe_key LIKE 'tg-probe:%'`, 0)
}

func TestPostgresProbeFleetNoDNSRules(t *testing.T) {
	t.Setenv("FOREST_TG_MONITOR_QUIET", "1")
	f := newDispatchDeleteIntegration(t)
	s := f.s
	if err := s.ensureDNSFailoverSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	notifier := &dnsFailoverWorkerNotifier{}
	s.dnsFailoverNotifier = notifier
	drain := func(want int) {
		t.Helper()
		if err := s.drainPendingDNSFailoverNotifications(f.ctx, 5); err != nil {
			t.Fatal(err)
		}
		if len(notifier.messages) != want {
			t.Fatal(want, notifier.messages)
		}
	}
	drain(0)
	now := time.Now().Unix()
	f.exec(`INSERT INTO v2_dns_probe(id,name,token_hash,enabled,last_heartbeat_at,created_at,updated_at) VALUES
 (1,'A',repeat('a',64),1,$1,1,1),(2,'B',repeat('b',64),0,$2,1,1)`, now-150, now)
	drain(0)
	f.exec(`UPDATE v2_dns_probe SET last_heartbeat_at=$1 WHERE id=1`, now-400)
	drain(1)
	drain(1)
	if !strings.Contains(notifier.messages[0], "全站探针持续停报") {
		t.Fatal(notifier.messages)
	}
	f.exec(`UPDATE v2_dns_probe_fleet_state SET updated_at=1 WHERE id=1`)
	if err := s.cleanupDNSFailoverRetention(f.ctx); err != nil {
		t.Fatal(err)
	}
	drain(1)
	f.exec(`UPDATE v2_dns_probe SET last_heartbeat_at=$1 WHERE id=1`, now)
	drain(2)
	drain(2)
	if !strings.Contains(notifier.messages[1], "恢复上报") {
		t.Fatal(notifier.messages)
	}
	f.exec(`UPDATE v2_dns_probe SET last_heartbeat_at=1 WHERE id=1`)
	drain(3)
	f.exec(`UPDATE v2_dns_probe SET enabled=0 WHERE id=1`)
	drain(3)
}

func TestPostgresProbeFleetRetryRestartAndOptOut(t *testing.T) {
	t.Setenv("FOREST_TG_MONITOR_QUIET", "1")
	f := newDispatchDeleteIntegration(t)
	s := f.s
	if err := s.ensureDNSFailoverSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	f.exec(`INSERT INTO v2_dns_probe(id,name,token_hash,enabled,last_heartbeat_at,created_at,updated_at)
 VALUES(1,'A',repeat('c',64),1,$1,1,1)`, now-460)
	n := &dnsFailoverWorkerNotifier{errors: []error{ErrDNSFailoverNotifierUnavailable, nil, ErrDNSFailoverNotifierUnavailable}}
	s.dnsFailoverNotifier = n
	drain := func(attempts int, announced bool, retries int) {
		t.Helper()
		if err := s.drainPendingDNSFailoverNotifications(f.ctx, 5); err != nil {
			t.Fatal(err)
		}
		var seen bool
		var count int
		err := f.db.QueryRowContext(f.ctx, `SELECT announced,attempts FROM v2_dns_probe_fleet_state WHERE id=1`).Scan(&seen, &count)
		if retries < 0 {
			if err != sql.ErrNoRows {
				t.Fatal("obsolete fleet receipt", seen, count, err)
			}
		} else if err != nil || seen != announced || count != retries {
			t.Fatal("wrong receipt", seen, count, err)
		}
		if len(n.messages) != attempts {
			t.Fatal("unexpected delivery attempts", n.messages)
		}
	}
	restart := func() {
		t.Helper()
		s = f.newService()
		if err := s.ensureDNSFailoverSchema(f.ctx); err != nil {
			t.Fatal(err)
		}
		s.dnsFailoverNotifier = n
	}
	drain(1, false, 1)
	restart()
	drain(1, false, 1)
	f.exec(`UPDATE v2_dns_probe_fleet_state SET retry_at=1 WHERE id=1`)
	drain(2, true, 0)
	t.Setenv("FOREST_TG_MONITOR_QUIET", "0")
	restart()
	drain(2, true, 0)
	f.exec(`UPDATE v2_dns_probe SET last_heartbeat_at=$1 WHERE id=1`, now)
	drain(3, true, 1)
	restart()
	drain(3, true, 1)
	f.exec(`UPDATE v2_dns_probe_fleet_state SET retry_at=1 WHERE id=1`)
	drain(4, false, -1)
	if !strings.Contains(n.messages[1], "持续停报") || !strings.Contains(n.messages[3], "恢复上报") {
		t.Fatal(n.messages)
	}
	// Once disabled, the old service must never start another fleet alarm.
	f.exec(`UPDATE v2_dns_probe SET last_heartbeat_at=1 WHERE id=1`)
	drain(4, false, -1)
	f.exec(`INSERT INTO v2_dns_probe_fleet_state(id,announced,attempts,retry_at,updated_at) VALUES(1,false,1,1,1)`)
	restart()
	drain(4, false, -1)
}
