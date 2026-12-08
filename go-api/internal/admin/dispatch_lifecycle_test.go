package admin

import (
	"encoding/json"
	"fmt"
	usersvc "forest/go-api/internal/user"
	"reflect"
	"testing"
	"time"
)

func TestLifecycleProgressPausesWithoutErasingObservation(t *testing.T) {
	p := investigationProbe{dispatchSplitCandidate: dispatchSplitCandidate{Version: 1, RunID: 2, Sequence: 30, Reported: 1900, Interval: 30, Timeout: 500, Success: true}}
	old := normalCheckpoint{1, 1, 10, 1000}
	samples := []DispatchHistorySample{{Version: 1, RunID: 2, Sequence: 30, ReportedAt: 1900, Success: true}, {Version: 1, RunID: 2, Sequence: 29, ReportedAt: 1870, Success: false}, {Version: 1, RunID: 2, Sequence: 28, ReportedAt: 1840, Success: true, RecordedRestartBefore: true}}
	pauses, reset := stabilityProgress(samples, p, old)
	if reset != 0 || !reflect.DeepEqual(pauses, []observationPause{{1000, 1840}}) {
		t.Fatal(pauses, reset)
	}
	// A sustained failure remains disqualifying even after it has recovered.
	samples = nil
	for at := int64(1840); at >= 1180; at -= 30 {
		samples = append(samples, DispatchHistorySample{Version: 1, RunID: 2, Sequence: (at-1180)/30 + 11, ReportedAt: at, Success: at == 1840})
	}
	_, reset = stabilityProgress(samples, p, old)
	if reset == 0 {
		t.Fatal("confirmed recovered incident ignored")
	}
	merged := mergeObservationPauses([]observationPause{{100, 200}, {150, 250}, {300, 400}})
	if !reflect.DeepEqual(merged, []observationPause{{100, 250}, {300, 400}}) {
		t.Fatal(merged)
	}
	if stableObserveSeconds != 259200 || whitelistObserveSeconds != 604800 {
		t.Fatal("requires 3 + 7 days")
	}
}

func (f *investigationIntegration) enableLifecycle() {
	f.exec(`UPDATE v2_dispatch_investigation_settings SET lifecycle_enabled=TRUE,lifecycle_started_at=$1`, time.Now().Unix()-11*86400)
}

func (f *investigationIntegration) readyToPromote(g InvestigationGroup, pulled []int64) InvestigationGroup {
	f.execProcess(g.ID)
	task := f.tasks(f.pid)[g.Host]
	yes, latency := true, int64(5)
	var seq int64
	if err := f.db.QueryRow(`SELECT COALESCE(max(sequence),0) FROM v2_dispatch_monitor_state WHERE monitor_id=$1 AND probe_id=$2`, g.MonitorID, f.pid).Scan(&seq); err != nil {
		f.t.Fatal(err)
	}
	for i := int64(1); i <= 2; i++ {
		if _, err := f.s.ReportDispatchProbeResults(f.ctx, f.pid, DNSProbeResultsRequest{Results: []DNSProbeResult{{ResultID: fmt.Sprintf("stable-%d", seq+i), TargetID: task.TargetID, TargetVersion: task.TargetVersion, RunID: task.RunID, Success: &yes, LatencyMS: &latency, ResolvedIP: "203.0.113.222"}}}); err != nil {
			f.t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	required := stableObserveSeconds
	if g.LifecycleRole == "stable" {
		required = whitelistObserveSeconds
	}
	epoch := now - required - 100
	f.exec(`UPDATE v2_dispatch_investigation_settings SET armed_at=$1`, epoch)
	f.exec(`UPDATE v2_dispatch_history SET created_at=$1,payload=jsonb_set(payload,'{reported_at}',to_jsonb($1::bigint)) WHERE source='entry' AND target_id=$2 AND probe_id=$3 AND sequence=$4 AND version=$5 AND run_id=$6`, now-30, g.MonitorID, f.pid, seq+1, task.TargetVersion, task.RunID)
	cp, _ := json.Marshal(map[int64]normalCheckpoint{f.pid: {task.TargetVersion, task.RunID, seq + 1, now - 30}})
	f.exec(`UPDATE v2_dispatch_investigation_group SET epoch_at=$2,ready_at=$2,normal_since=$2,normal_checkpoints=$3 WHERE id=$1`, g.ID, epoch, string(cp))
	g = f.group(g.Host)
	u := usersvc.NewDBService(f.s.cfg, f.db)
	for _, id := range pulled {
		// The fixture advances stages with synthetic dates, not the server
		// clock. Move the preceding host's last receipt before synthetic A.
		f.exec(`UPDATE v2_dispatch_stability_receipt SET last_at=$1 WHERE user_id=$2 AND host<>$3`, epoch, id, g.Host)
		if err := u.RecordInvestigationDelivery(f.ctx, id, []usersvc.InvestigationDelivery{{GroupID: g.ID, Generation: g.Generation, Host: g.Host}}, epoch+1); err != nil {
			f.t.Fatal(err)
		}
	}
	return g
}

func (f *investigationIntegration) stageGroup(role string) InvestigationGroup {
	for _, g := range f.groups() {
		if g.LifecycleRole == role {
			return g
		}
	}
	f.t.Fatal("missing stage", role, f.groups())
	return InvestigationGroup{}
}

func TestPostgresLifecycleTwoStagesPreserveNodeScopeAndReceipts(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211", "192.0.2.212")
	f.exec(`INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at) VALUES(8,'[1]','other scope','other.example','8443',8443,'1','tcp',1,1,1)`)
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12, 13, 14})
	f.execProcess(g.ID)
	stable := f.stageGroup("stable")
	if stable.RouteScope != "business" || stable.Host == g.Host || stable.Name != "稳定组" || !reflect.DeepEqual(stable.UserIDs, []string{"11", "12", "13", "14"}) {
		t.Fatal(stable)
	}
	// Moving a user is not proof they fetched A. No one can skip stage two.
	f.execProcess(stable.ID)
	for _, x := range f.groups() {
		if x.LifecycleRole == "whitelist" {
			t.Fatal("promoted without fetching A", x)
		}
	}
	stable = f.readyToPromote(stable, []int64{11, 12})
	f.execProcess(stable.ID)
	white := f.stageGroup("whitelist")
	if white.Host == stable.Host || white.Host == g.Host || !reflect.DeepEqual(white.UserIDs, []string{"11", "12"}) {
		t.Fatal(white)
	}
	if !reflect.DeepEqual(f.group(stable.Host).UserIDs, []string{"13", "14"}) {
		t.Fatal("A nonrecipients moved")
	}
	u := usersvc.NewDBService(f.s.cfg, f.db)
	nodes, err := u.Servers(f.ctx, 11, "")
	if err != nil || len(nodes) != 2 {
		t.Fatal(nodes, err)
	}
	if fmt.Sprint(nodes[0]["host"]) != white.Host || fmt.Sprint(nodes[1]["host"]) != "other.example" || fmt.Sprint(nodes[1]["port"]) != "8443" {
		t.Fatal("scope expanded", nodes)
	}
	var globals int
	f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_global_member`).Scan(&globals)
	if globals != 0 {
		t.Fatal("unexpected global override", globals)
	}
	var port int64
	f.db.QueryRow(`SELECT check_port FROM v2_dispatch_monitor WHERE id=$1`, white.MonitorID).Scan(&port)
	if port != 18443 {
		t.Fatal("detection port changed", port)
	}
}

func TestPostgresLifecyclePromotionPauseKeepsObservation(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211", "192.0.2.212")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	settings, err := readInvestigationSettings(f.ctx, f.db, false)
	if err != nil {
		t.Fatal(err)
	}
	paused := true
	settings.PromotionPaused = &paused
	if err := f.s.SaveInvestigation(f.ctx, settings); err != nil {
		t.Fatal(err)
	}
	f.execProcess(g.ID)
	if g = f.group(g.Host); g.Reason != "正常观察中，自动晋级已暂停" || g.NormalSince == 0 {
		t.Fatal("pause must retain observation and prevent promotion", g)
	}
	for _, group := range f.groups() {
		if group.LifecycleRole != "ordinary" {
			t.Fatal("automatic promotion ran while paused", group)
		}
	}
}

func TestPostgresLifecyclePromotionObservationOnly(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211", "192.0.2.212")
	f.exec(`UPDATE v2_dispatch_investigation_settings SET promotion_observation_only=TRUE`)
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	assertPaused := func(host string) {
		t.Helper()
		group := f.group(host)
		f.execProcess(group.ID)
		if group = f.group(host); group.Reason != "正常观察中，自动晋级已暂停" {
			t.Fatal("unexpected promotion status", group)
		}
	}
	assertPaused(g.Host)
	f.exec(`UPDATE v2_dispatch_investigation_group SET kind='recent' WHERE id=$1`, g.ID)
	assertPaused(g.Host)
	f.exec(`UPDATE v2_dispatch_investigation_group SET kind='observation',roster_frozen=TRUE WHERE id=$1`, g.ID)
	assertPaused(g.Host)
	f.exec(`UPDATE v2_dispatch_investigation_group SET roster_frozen=FALSE WHERE id=$1`, g.ID)
	f.execProcess(g.ID)
	stable := f.stageGroup("stable")
	if !reflect.DeepEqual(stable.UserIDs, []string{"11", "12"}) {
		t.Fatal("the observation group did not promote after satisfying eligibility", stable)
	}
	stable = f.readyToPromote(stable, []int64{11, 12})
	assertPaused(stable.Host)
}

func TestPostgresLifecycleIndividualBoundariesAndSharedEntrance(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211", "192.0.2.212")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12, 13, 14})
	now := time.Now().Unix()
	f.exec(`UPDATE v2_dispatch_stability_receipt SET first_at=$1 WHERE user_id IN(13,14)`, now-stableObserveSeconds+100)
	f.execProcess(g.ID)
	stable := f.stageGroup("stable")
	if !reflect.DeepEqual(stable.UserIDs, []string{"11", "12"}) {
		t.Fatal("new users borrowed old time", stable)
	}
	stable = f.readyToPromote(stable, []int64{11, 12})
	// Existing A users' timer survives admitting another eligible batch.
	f.exec(`UPDATE v2_dispatch_stability_receipt SET first_at=$1 WHERE user_id IN(13,14)`, now-stableObserveSeconds-100)
	f.execProcess(g.ID)
	joined := f.group(stable.Host)
	if joined.ID != stable.ID || joined.NormalSince != stable.NormalSince || joined.Generation != stable.Generation || len(joined.UserIDs) != 4 {
		t.Fatal("admission reset established cohort", stable, joined)
	}
	f.execProcess(joined.ID)
	white := f.stageGroup("whitelist")
	if !reflect.DeepEqual(white.UserIDs, []string{"11", "12"}) {
		t.Fatal("new A recipients promoted early", white)
	}
	// Repeated worker execution is idempotent and consumes no third entrance.
	f.execProcess(g.ID)
	var count int
	f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_investigation_event WHERE kind='stable_promoted'`).Scan(&count)
	if count != 2 {
		t.Fatal(count)
	}
}

func TestPostgresLifecyclePoolWaitRenameAndSettingsKeepEvidence(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	f.execProcess(g.ID)
	for _, x := range f.groups() {
		if x.LifecycleRole == "stable" {
			t.Fatal("allocated without healthy pool")
		}
	}
	before := f.group(g.Host)
	settings, err := readInvestigationSettings(f.ctx, f.db, false)
	if err != nil {
		t.Fatal(err)
	}
	settings.GlobalMax++
	if err = f.s.SaveInvestigation(f.ctx, settings); err != nil {
		t.Fatal(err)
	}
	after := f.group(g.Host)
	if before.Generation != after.Generation || before.NormalSince != after.NormalSince {
		t.Fatal("limits reset evidence")
	}
	if err = f.s.EditInvestigation(f.ctx, InvestigationEdit{ID: after.ID, Revision: after.Revision, Name: "renamed", Host: after.Host, Policy: "smart"}); err != nil {
		t.Fatal(err)
	}
	renamed := f.group(g.Host)
	if renamed.Generation != after.Generation || renamed.NormalSince != after.NormalSince {
		t.Fatal("rename reset evidence")
	}
	f.pool("192.0.2.211")
	f.execProcess(g.ID)
	if !reflect.DeepEqual(f.stageGroup("stable").UserIDs, []string{"11", "12"}) {
		t.Fatal("deferred promotion lost members")
	}
}

func TestPostgresLifecycleSharedStageAcrossBusinessOrigins(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211", "192.0.2.212")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	f.execProcess(g.ID)
	stable := f.stageGroup("stable")
	f.readyToPromote(stable, []int64{11, 12})
	before := f.group(stable.Host)
	other := f.readyToPromote(f.group("base.example"), []int64{5, 150})
	f.execProcess(other.ID)
	after := f.stageGroup("stable")
	if after.ID != before.ID || after.Host != before.Host || after.Generation != before.Generation || after.NormalSince != before.NormalSince || !reflect.DeepEqual(after.UserIDs, []string{"5", "11", "12", "150"}) {
		t.Fatal("cross-origin admission changed established evidence", before, after)
	}
	u := usersvc.NewDBService(f.s.cfg, f.db)
	for _, id := range []int64{5, 11, 150} {
		nodes, err := u.Servers(f.ctx, id, "")
		if err != nil || len(nodes) != 1 || fmt.Sprint(nodes[0]["host"]) != after.Host {
			t.Fatal(id, nodes, err)
		}
	}
}

func TestPostgresLifecycleAdmissionAcrossDetectionPorts(t *testing.T) {
	for _, role := range []string{"stable", "whitelist"} {
		t.Run(role, func(t *testing.T) {
			f := newInvestigationIntegration(t)
			f.enableLifecycle()
			f.pool("192.0.2.211", "192.0.2.212")
			root := f.readyToPromote(f.group("range.example"), []int64{11, 12, 13, 14})
			f.execProcess(root.ID)
			target := f.stageGroup("stable")
			if role == "whitelist" {
				target = f.readyToPromote(target, []int64{11, 12, 13, 14})
				f.execProcess(target.ID)
				target = f.stageGroup("whitelist")
			}
			f.exec(`UPDATE v2_dispatch_monitor SET check_port=23135,version=version+1 WHERE id=$1`, target.MonitorID)
			target = f.readyToPromote(f.group(target.Host), []int64{11, 12})
			before := f.group(target.Host)
			source := f.group("base.example")
			if role == "whitelist" {
				f.exec(`UPDATE v2_dispatch_investigation_group SET lifecycle_role='stable' WHERE id=$1`, source.ID)
			}
			f.exec(`UPDATE v2_dispatch_monitor SET check_port=23130,version=version+1 WHERE id=$1`, source.MonitorID)
			source = f.readyToPromote(f.group(source.Host), []int64{5, 150})
			f.execProcess(source.ID)
			after := f.group(target.Host)
			if after.ID != before.ID || after.Generation != before.Generation || after.NormalSince != before.NormalSince || !reflect.DeepEqual(after.NormalCheckpoints, before.NormalCheckpoints) || !reflect.DeepEqual(after.UserIDs, []string{"5", "11", "12", "13", "14", "150"}) {
				t.Fatal("cross-port admission changed target evidence or failed to move members", before, after, f.group(source.Host))
			}
			// All source recipients moved. Keep its saved port, but stop polling
			// the unoccupied source while continuing to monitor the stage entry.
			var sourcePort int64
			if err := f.db.QueryRow(`SELECT check_port FROM v2_dispatch_monitor WHERE id=$1`, source.MonitorID).Scan(&sourcePort); err != nil || sourcePort != 23130 {
				t.Fatal("admission changed saved source port", sourcePort, err)
			}
			if _, ok := f.tasks(f.pid)[source.Host]; ok {
				t.Fatal("source without recipients still monitored", source.Host)
			}
			f.assertCheckPort(target.Host, 23135)
			f.assertUserHosts(5, target.Host)
			f.assertUserHosts(150, target.Host)
			var receipts int
			if err := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_stability_receipt WHERE user_id IN(5,150) AND host=$1`, target.Host).Scan(&receipts); err != nil || receipts != 0 {
				t.Fatal("admission manufactured destination receipts", receipts, err)
			}
			nodes, err := usersvc.NewDBService(f.s.cfg, f.db).Servers(f.ctx, 5, "")
			if err != nil || len(nodes) != 1 || fmt.Sprint(nodes[0]["port"]) != "443" {
				t.Fatal("detection port overwrote business port", nodes, err)
			}
			f.execProcess(source.ID)
			if !reflect.DeepEqual(f.group(target.Host).UserIDs, after.UserIDs) {
				t.Fatal("repeated admission changed roster")
			}
		})
	}
}

func TestPostgresLifecycleCrossPortUnhealthyStageStillBlocksAdmission(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211")
	root := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	f.execProcess(root.ID)
	target := f.stageGroup("stable")
	f.exec(`UPDATE v2_dispatch_monitor SET check_port=23135,version=version+1 WHERE id=$1`, target.MonitorID)
	f.readyToPromote(f.group(target.Host), []int64{11, 12})
	source := f.readyToPromote(f.group("base.example"), []int64{5, 150})
	f.timeout(target.Host)
	before := f.snapshot("v2_dispatch_investigation_member")
	f.execProcess(source.ID)
	if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_member")) || f.group(source.Host).Reason != "阶段入口异常，暂停接收新成员" {
		t.Fatal("unhealthy cross-port stage accepted recipients", f.groups())
	}
}

func TestPostgresLifecycleNewStagesAdoptPoolDetectionPort(t *testing.T) {
	for _, role := range []string{"stable", "whitelist"} {
		t.Run(role, func(t *testing.T) {
			f := newInvestigationIntegration(t)
			f.enableLifecycle()
			f.pool("192.0.2.211")
			source := f.readyToPromote(f.group("range.example"), []int64{11, 12})
			if role == "whitelist" {
				f.execProcess(source.ID)
				source = f.readyToPromote(f.stageGroup("stable"), []int64{11, 12})
			}
			f.exec(`UPDATE v2_dispatch_check_target SET enabled=FALSE WHERE kind='pool'`)
			f.poolAtPort(23135, "192.0.2.212")
			f.execProcess(source.ID)
			target := f.stageGroup(role)
			if target.Host != "192.0.2.212" || !reflect.DeepEqual(target.UserIDs, []string{"11", "12"}) {
				t.Fatal("cross-port stage allocation failed", f.groups())
			}
			var sourcePort int64
			if err := f.db.QueryRow(`SELECT check_port FROM v2_dispatch_monitor WHERE id=$1`, source.MonitorID).Scan(&sourcePort); err != nil || sourcePort != 18443 {
				t.Fatal("source detection port changed", sourcePort, err)
			}
			f.assertCheckPort(target.Host, 23135)
			f.assertUserHosts(11, target.Host)
			servers, err := usersvc.NewDBService(f.s.cfg, f.db).Servers(f.ctx, 11, "")
			if err != nil || len(servers) != 1 || fmt.Sprint(servers[0]["port"]) != "443" {
				t.Fatal("stage allocation changed business port", servers, err)
			}
		})
	}
}

func TestPostgresLifecycleFaultSplittingStillRequiresSamePort(t *testing.T) {
	for _, tc := range []struct {
		policy string
		paused bool
	}{{"smart", false}, {"failover", false}, {"smart", true}} {
		t.Run(fmt.Sprintf("%s/paused=%t", tc.policy, tc.paused), func(t *testing.T) {
			f := newInvestigationIntegration(t)
			f.enableLifecycle()
			f.exec(`UPDATE v2_dispatch_investigation_settings SET promotion_paused=$1`, tc.paused)
			g := f.group("range.example")
			f.exec(`UPDATE v2_dispatch_investigation_group SET policy=$2 WHERE id=$1`, g.ID, tc.policy)
			f.poolAtPort(23135, "192.0.2.211", "192.0.2.212")
			f.outage(g, []int64{11, 12})
			before := f.snapshot("v2_dispatch_investigation_member")
			f.execProcess(g.ID)
			if !reflect.DeepEqual(before, f.snapshot("v2_dispatch_investigation_member")) || f.successfulEvents() != 0 {
				t.Fatal("fault handling used another port", f.groups())
			}
			f.poolAtPort(18443, "192.0.2.213", "192.0.2.214")
			f.execProcess(g.ID)
			var completed int
			if err := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_investigation_event WHERE kind IN('filtered','bisected','no_pulls','recovered')`).Scan(&completed); err != nil || completed != 1 {
				t.Fatal("same-port refill did not complete fault handling", f.groups())
			}
			for _, child := range f.groups() {
				if child.Host == "192.0.2.211" || child.Host == "192.0.2.212" {
					t.Fatal("wrong-port IP was allocated", child)
				}
				if child.ParentID == g.ID || child.ID == g.ID {
					f.assertCheckPort(child.Host, 18443)
				}
			}
		})
	}
}

func TestPostgresLifecycleGlobalSplitUsesSourcePort(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	g := f.group("range.example")
	f.exec(`UPDATE v2_dispatch_investigation_group SET route_scope='global' WHERE id=$1`, g.ID)
	f.exec(`INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at)
SELECT user_id,group_id,1 FROM v2_dispatch_investigation_member WHERE group_id=$1`, g.ID)
	f.exec(`DELETE FROM v2_dispatch_investigation_member WHERE group_id=$1`, g.ID)
	f.poolAtPort(23135, "192.0.2.210")
	f.pool("192.0.2.211", "192.0.2.212")
	f.outage(f.group(g.Host), []int64{11, 12})
	f.execProcess(g.ID)
	if f.successfulEvents() != 1 {
		t.Fatal("global group did not split with the ordinary same-port pool", f.groups())
	}
	var recipients int
	if err := f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_global_member w
JOIN v2_dispatch_investigation_group g ON g.id=w.group_id AND g.active
WHERE g.parent_id=$1 AND g.route_scope='global' AND g.host IN('192.0.2.211','192.0.2.212')`, g.ID).Scan(&recipients); err != nil {
		t.Fatal(err)
	}
	if recipients != len(g.UserIDs) {
		t.Fatal("the split must retain all global assignments", recipients)
	}
	f.assertUserHosts(5, "base.example")
}

func TestPostgresLifecycleStagePoolRechecksSelectedPortAndHealth(t *testing.T) {
	for _, change := range []string{"port", "health", "disabled", "referenced"} {
		t.Run(change, func(t *testing.T) {
			f := newInvestigationIntegration(t)
			f.poolAtPort(23135, "192.0.2.211")
			tx, err := f.db.BeginTx(f.ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			refs := map[string][]string{}
			selected, err := f.s.lifecycleStagePool(f.ctx, tx, refs, false, nil)
			if err != nil || len(selected) != 1 {
				t.Fatal(selected, err)
			}
			switch change {
			case "port":
				_, err = tx.Exec(`UPDATE v2_dispatch_check_target SET port=23130 WHERE id=$1`, selected[0].ID)
			case "health":
				_, err = tx.Exec(`UPDATE v2_dispatch_check_binding SET success=FALSE,streak=0 WHERE target_id=$1`, selected[0].ID)
			case "disabled":
				_, err = tx.Exec(`UPDATE v2_dispatch_check_target SET enabled=FALSE WHERE id=$1`, selected[0].ID)
			case "referenced":
				refs[selected[0].IP] = []string{"new owner"}
			}
			if err != nil {
				t.Fatal(err)
			}
			locked, err := f.s.lifecycleStagePool(f.ctx, tx, refs, true, selected)
			if err != nil || len(locked) != 0 {
				t.Fatal("changed allocation was not rejected", locked, err)
			}
		})
	}
}

func TestPostgresLifecycleSingleFixedAndDisabledNeverPromote(t *testing.T) {
	for _, mode := range []string{"fixed", "single", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			f := newInvestigationIntegration(t)
			f.enableLifecycle()
			f.pool("192.0.2.211")
			g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
			switch mode {
			case "fixed":
				f.exec(`UPDATE v2_dispatch_investigation_group SET policy='fixed' WHERE id=$1`, g.ID)
			case "single":
				f.exec(`DELETE FROM v2_user WHERE id IN(12,13,14,15,16,17,42)`)
			case "disabled":
				f.exec(`UPDATE v2_dispatch_investigation_settings SET lifecycle_enabled=FALSE`)
			}
			f.execProcess(g.ID)
			for _, x := range f.groups() {
				if x.LifecycleRole == "stable" {
					t.Fatal("protected source promoted", x)
				}
			}
		})
	}
}

func TestPostgresLifecyclePromotionRejectsNewFailure(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.verifyPromotionObservation(f.ctx, tx, g); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	tx.Rollback()
	f.timeout(g.Host)
	tx, err = f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = f.s.verifyPromotionObservation(f.ctx, tx, g); err == nil {
		t.Fatal("late failure accepted")
	}
}

func TestPostgresLifecycleSevenDaysStartsAtActualAReceipt(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211", "192.0.2.212")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	f.execProcess(g.ID)
	stable := f.readyToPromote(f.stageGroup("stable"), []int64{11, 12})
	var end int64
	f.db.QueryRow(`SELECT reported_at FROM v2_dispatch_monitor_state WHERE monitor_id=$1 AND probe_id=$2`, stable.MonitorID, f.pid).Scan(&end)
	f.exec(`UPDATE v2_dispatch_stability_receipt SET first_at=$1 WHERE host=$2`, end-whitelistObserveSeconds+1, stable.Host)
	f.execProcess(stable.ID)
	for _, x := range f.groups() {
		if x.LifecycleRole == "whitelist" {
			t.Fatal("promoted before full seven days", x)
		}
	}
	f.exec(`UPDATE v2_dispatch_stability_receipt SET first_at=$1 WHERE host=$2`, end-whitelistObserveSeconds, stable.Host)
	f.execProcess(stable.ID)
	if !reflect.DeepEqual(f.stageGroup("whitelist").UserIDs, []string{"11", "12"}) {
		t.Fatal("seven-day boundary did not promote")
	}
}

func TestPostgresLifecycleAllocationRollbackIsAtomic(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	f.exec(`ALTER TABLE v2_dispatch_investigation_member ADD CONSTRAINT lifecycle_test_reject_move CHECK(group_id<>3)`)
	f.execProcess(g.ID)
	if !reflect.DeepEqual(f.group(g.Host).UserIDs, g.UserIDs) {
		t.Fatal("partial membership migration")
	}
	var stages, monitors, audits int
	f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_investigation_group WHERE lifecycle_role='stable'`).Scan(&stages)
	f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_monitor WHERE host='192.0.2.211'`).Scan(&monitors)
	f.db.QueryRow(`SELECT count(*) FROM v2_dispatch_investigation_event WHERE kind='stable_promoted'`).Scan(&audits)
	if stages != 0 || monitors != 0 || audits != 0 {
		t.Fatal("allocation leaked after failed member write", stages, monitors, audits)
	}
	f.exec(`ALTER TABLE v2_dispatch_investigation_member DROP CONSTRAINT lifecycle_test_reject_move`)
	f.execProcess(g.ID)
	if len(f.stageGroup("stable").UserIDs) != 2 {
		t.Fatal("rolled back IP could not be reused")
	}
}

func TestPostgresLifecycleSameHostRoundPreservesIndividualEvidence(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	// A same-host merge changes receipt round but not endpoint ownership.
	f.exec(`UPDATE v2_dispatch_investigation_group SET generation=generation+1,epoch_at=$2 WHERE id=$1`, g.ID, time.Now().Unix()-1)
	f.execProcess(g.ID)
	if !reflect.DeepEqual(f.stageGroup("stable").UserIDs, []string{"11", "12"}) {
		t.Fatal("same-host round lost valid individual evidence")
	}
}

func TestPostgresLifecycleRestartKeepsEarnedObservation(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12})
	// A healthy but not-yet-mature source survives the actual startup reset.
	start := time.Now().Unix() - 2*86400
	f.exec(`UPDATE v2_dispatch_investigation_group SET normal_since=$2 WHERE id=$1`, g.ID, start)
	f.restartWithEvidence()
	task := f.tasks(f.pid)[g.Host]
	yes, latency := true, int64(5)
	if _, err := f.s.ReportDispatchProbeResults(f.ctx, f.pid, DNSProbeResultsRequest{Results: []DNSProbeResult{{ResultID: "restart-stability-1", TargetID: task.TargetID, TargetVersion: task.TargetVersion, RunID: task.RunID, Success: &yes, LatencyMS: &latency}}}); err != nil {
		t.Fatal(err)
	}
	f.execProcess(g.ID)
	after := f.group(g.Host)
	if after.Generation != g.Generation || after.NormalSince < start || after.NormalSince > start+60 {
		t.Fatal("restart erased earned time", g, after)
	}
}

func TestPostgresLifecycleWhitelistTwoFaultsAndSideInvestigation(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211", "192.0.2.212", "192.0.2.213", "192.0.2.214", "192.0.2.215")
	g := f.readyToPromote(f.group("range.example"), []int64{11, 12, 13, 14})
	f.execProcess(g.ID)
	stable := f.readyToPromote(f.stageGroup("stable"), []int64{11, 12, 13, 14})
	f.execProcess(stable.ID)
	white := f.stageGroup("whitelist")
	oldHost := white.Host
	f.outage(white, []int64{11, 12, 13, 14})
	f.execProcess(white.ID)
	white = f.stageGroup("whitelist")
	if white.Host == oldHost || len(white.UserIDs) != 4 {
		t.Fatal("first fault did not fail over", white)
	}
	f.exec(`UPDATE v2_dispatch_investigation_event SET created_at=created_at-1300 WHERE kind='whitelist_failed_over'`)
	f.outage(white, []int64{11, 12, 13, 14})
	f.execProcess(white.ID)
	children := []InvestigationGroup{}
	for _, x := range f.groups() {
		if x.ParentID == white.ID {
			children = append(children, x)
		}
	}
	if len(children) != 2 || children[0].Host == children[1].Host {
		t.Fatal("second fault did not bisect", f.groups())
	}
	for _, x := range children {
		if x.LifecycleRole != "review" || x.RouteScope != "business" || len(x.UserIDs) != 2 {
			t.Fatal(x)
		}
	}
}

func TestPostgresLifecycleReceiptFailureOnlyRecovers(t *testing.T) {
	f := newInvestigationIntegration(t)
	f.enableLifecycle()
	f.pool("192.0.2.211")
	g := f.group("range.example")
	f.outage(g, []int64{11, 12})
	f.exec(`UPDATE v2_dispatch_investigation_health SET delivery_failure_at=$1 WHERE id=1`, time.Now().Unix())
	f.execProcess(g.ID)
	after := f.group("192.0.2.211")
	if after.ID != g.ID || !reflect.DeepEqual(after.UserIDs, g.UserIDs) {
		t.Fatal("missing evidence used to screen", after)
	}
}
