package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"
)

func cloneProbeDeliveryDetails(details map[string]any) map[string]any {
	out := make(map[string]any, len(details)+1)
	for k, v := range details {
		out[k] = v
	}
	out["telegram_delivery"] = "grouped_probe"
	return out
}

func dnsProbeQuietNotificationsEnabled() bool {
	return os.Getenv("FOREST_TG_MONITOR_QUIET") == "1"
}

const dnsProbeNotificationGrace = 5 * time.Minute

func finishGroupedDNSProbeIncident(ctx context.Context, tx *sql.Tx, snapshot dnsFailoverWorkerSnapshot, now int64) (bool, error) {
	if snapshot.ActiveIncidentType != dnsFailoverReasonAllProbesOffline || !snapshot.ActiveIncidentSince.Valid {
		return false, nil
	}
	r, err := tx.ExecContext(ctx, `UPDATE v2_dns_failover_event SET
details=(details::jsonb || jsonb_build_object('episode_ended_at',$3::bigint))::text
WHERE group_id=$1 AND event_type='all_probes_offline' AND created_at=$2
AND details::jsonb->>'telegram_delivery'='grouped_probe'`, snapshot.Rule.ID, snapshot.ActiveIncidentSince.Int64, now)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// A probe outage lasts as long as any rule in the same probe set reports it.
// Merge overlapping intervals so an incident can span staggered rule transitions
// or worker restarts. Only current episodes need historical interval lookups.
const dnsProbeNotificationSnapshot = `
WITH active AS MATERIALIZED (
	SELECT g.id,g.name,g.active_incident_since,e.details::jsonb->>'probe_key' AS probe_key,
		COALESCE((SELECT string_agg(p.name,'、' ORDER BY p.id) FROM v2_dns_failover_group_probe gp
			JOIN v2_dns_probe p ON p.id=gp.probe_id WHERE gp.group_id=g.id AND p.enabled=1),'未绑定探针') AS probe_names
	FROM v2_dns_failover_group g JOIN v2_dns_failover_event e ON e.group_id=g.id AND e.created_at=g.active_incident_since
		AND e.event_type='all_probes_offline' AND e.details::jsonb->>'telegram_delivery'='grouped_probe'
	WHERE g.enabled=1 AND g.active_incident_type='all_probes_offline'
), spans AS (
	SELECT e.id,e.details::jsonb->>'probe_key' AS probe_key,e.created_at AS started,
		CASE WHEN a.id IS NOT NULL THEN $1::bigint ELSE (e.details::jsonb->>'episode_ended_at')::bigint END AS ended,
		a.id AS active_group,a.name AS rule_name,a.probe_names
	FROM v2_dns_failover_event e LEFT JOIN active a ON a.id=e.group_id AND a.active_incident_since=e.created_at
	WHERE e.event_type='all_probes_offline' AND e.details::jsonb->>'telegram_delivery'='grouped_probe'
	AND e.details::jsonb->>'probe_key' IN (SELECT probe_key FROM active)
	AND (a.id IS NOT NULL OR e.details::jsonb ? 'episode_ended_at')
), coverage AS (
	SELECT *,max(ended) OVER (PARTITION BY probe_key ORDER BY started,id ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS covered_until FROM spans
), islands AS (
	SELECT *,sum(CASE WHEN covered_until IS NULL OR started>covered_until THEN 1 ELSE 0 END)
		OVER(PARTITION BY probe_key ORDER BY started,id) AS island FROM coverage
), current_sets AS (
	SELECT probe_key,min(active_group) AS representative,min(probe_names) AS probe_names,
		string_agg('#'||active_group::text||' '||rule_name,'、' ORDER BY active_group) AS rules,min(started) AS since
	FROM islands GROUP BY probe_key,island HAVING count(active_group)>0
), open_summaries AS (
	SELECT id,group_id,notified_at,created_at,details::jsonb->>'probe_key' AS probe_key,
		details::jsonb->>'probe_names' AS probe_names,details::jsonb->>'rules' AS rules
	FROM v2_dns_failover_event WHERE event_type='all_probes_offline' AND dedupe_key LIKE 'tg-probe:%'
	AND NOT (details::jsonb ? 'closed_at')
)
SELECT COALESCE(c.probe_key,o.probe_key),COALESCE(c.representative,0),COALESCE(c.probe_names,''),COALESCE(c.rules,''),
	COALESCE(c.since,0),COALESCE(o.id,0),COALESCE(o.group_id,0),COALESCE(o.created_at,0),
	COALESCE(o.notified_at,0),COALESCE(o.probe_names,''),COALESCE(o.rules,'')
FROM current_sets c FULL JOIN open_summaries o ON c.probe_key=o.probe_key
ORDER BY 1`

type dnsProbeNotificationSet struct {
	key                                                string
	groupID                                            int64
	probeNames, rules                                  string
	since                                              int64
	openID, openGroupID, openCreatedAt, openNotifiedAt int64
	openProbeNames, openRules                          string
}

func (s dnsProbeNotificationSet) transitions(now int64) (closeOpen, start bool) {
	// If the process was stopped across a recovery and a new outage, a later
	// continuous interval starts its own grace period.
	closeOpen = s.openID != 0 && (s.groupID == 0 || s.since > s.openCreatedAt)
	start = s.groupID != 0 && (s.openID == 0 || closeOpen) && now-s.since >= int64(dnsProbeNotificationGrace/time.Second)
	return closeOpen, start
}

// Called under the notification session lock. The summary, its close marker
// and any recovery enter the same durable queue as ordinary DNS messages.
// A queued opening that became obsolete is cancelled with notified_at still NULL.
func reconcileDNSProbeNotifications(ctx context.Context, conn *sql.Conn, now int64) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, dnsProbeNotificationSnapshot, now)
	if err != nil {
		return err
	}
	var changed []dnsProbeNotificationSet
	for rows.Next() {
		var s dnsProbeNotificationSet
		if err := rows.Scan(&s.key, &s.groupID, &s.probeNames, &s.rules, &s.since, &s.openID, &s.openGroupID,
			&s.openCreatedAt, &s.openNotifiedAt, &s.openProbeNames, &s.openRules); err != nil {
			rows.Close()
			return err
		}
		closeOpen, start := s.transitions(now)
		if closeOpen || start {
			changed = append(changed, s)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range changed {
		closeOpen, start := s.transitions(now)
		if closeOpen {
			if _, err := tx.ExecContext(ctx, `UPDATE v2_dns_failover_event SET
details=(details::jsonb || jsonb_build_object('closed_at',$2::bigint))::text,
notify_next_attempt_at=CASE WHEN notified_at IS NULL THEN 9223372036854775807 ELSE notify_next_attempt_at END
WHERE id=$1`, s.openID, now); err != nil {
				return err
			}
			if s.openNotifiedAt > 0 {
				message := fmt.Sprintf("【DNS 探针离线告警已解除】%s\n关联规则：%s\n北京时间：%s", s.openProbeNames, s.openRules, formatDNSFailoverNotificationTime(time.Unix(now, 0)))
				if err := insertDNSProbeSummary(ctx, tx, s.openGroupID, "recovered", "tg-probe:close:"+strconv.FormatInt(s.openID, 10), message, s.key, s.openProbeNames, s.openRules, now); err != nil {
					return err
				}
			}
		}
		if start {
			message := fmt.Sprintf("【DNS 探针持续离线】%s\n已离线至少 5 分钟，保持当前解析。\n受影响规则：%s\n北京时间：%s", s.probeNames, s.rules, formatDNSFailoverNotificationTime(time.Unix(now, 0)))
			dedupe := fmt.Sprintf("tg-probe:open:%d:%d", s.groupID, s.since)
			if err := insertDNSProbeSummary(ctx, tx, s.groupID, "all_probes_offline", dedupe, message, s.key, s.probeNames, s.rules, now); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func insertDNSProbeSummary(ctx context.Context, tx *sql.Tx, groupID int64, eventType, dedupe, message, key, names, rules string, now int64) error {
	details, err := json.Marshal(map[string]string{"telegram_delivery": "probe_summary", "probe_key": key, "probe_names": names, "rules": rules})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO v2_dns_failover_event
(group_id,event_type,message,details,dedupe_key,created_at) VALUES ($1,$2,$3,$4,$5,$6)`, groupID, eventType, message, string(details), dedupe, now)
	return err
}

// Sites without enabled DNS rules do not have a group for an incident.
// Keep one durable receipt per site, under the same session advisory lock as
// the DNS notifications. Never invent a DNS group or alter a routing rule.
func (s *DBService) notifyProbeFleet(ctx context.Context, conn *sql.Conn, now int64) error {
	var count, latest, retry int64
	var attempts int
	var hasRules, live, announced, exists bool
	err := conn.QueryRowContext(ctx, `WITH fleet AS (
 SELECT count(*) AS n,COALESCE(MAX(CASE WHEN last_heartbeat_at BETWEEN 1 AND $1::bigint THEN last_heartbeat_at ELSE LEAST(created_at,$1) END),0) AS latest,
 COALESCE(bool_or(last_heartbeat_at BETWEEN $2 AND $1),false) AS live FROM v2_dns_probe WHERE enabled=1
 )
 SELECT n,latest,live,EXISTS(SELECT 1 FROM v2_dns_failover_group WHERE enabled=1),
 s.id IS NOT NULL,COALESCE(s.announced,false),COALESCE(s.attempts,0),COALESCE(s.retry_at,0)
 FROM fleet LEFT JOIN v2_dns_probe_fleet_state s ON s.id=1`, now, now-defaultProbeOfflineSec).Scan(&count, &latest, &live, &hasRules, &exists, &announced, &attempts, &retry)
	if err != nil {
		return err
	}
	// Newly created probes never count as a recovery heartbeat. A disabled
	// fleet or a handover to rule-based notifications closes the receipt silently.
	clear := func() error {
		if !exists {
			return nil
		}
		_, err := conn.ExecContext(ctx, `DELETE FROM v2_dns_probe_fleet_state WHERE id=1`)
		return err
	}
	// After opt-out, finish previously delivered incidents but cancel unsent openings.
	if hasRules || count == 0 || !announced && (live || !dnsProbeQuietNotificationsEnabled()) {
		return clear()
	}
	if !live && (announced || latest <= 0 || now-latest < defaultProbeOfflineSec+int64(dnsProbeNotificationGrace/time.Second)) {
		if !announced || attempts > 0 {
			return clearRetryProbeFleet(ctx, conn, announced, exists, now)
		}
		return nil
	}
	if now < retry {
		return nil
	}
	msg := fmt.Sprintf("【全站探针持续停报】%d 台启用探针均无有效心跳，已持续至少 5 分钟。请先核对探针服务与上报链路，不据此判定入口故障。\n北京时间：%s", count, formatDNSFailoverNotificationTime(time.Unix(now, 0)))
	if live {
		msg = fmt.Sprintf("【全站探针恢复上报】已有探针恢复有效心跳，入口可用性请查看最新检测结果。\n北京时间：%s", formatDNSFailoverNotificationTime(time.Unix(now, 0)))
	}
	attempts = min(attempts+1, 64)
	_, err = conn.ExecContext(ctx, `INSERT INTO v2_dns_probe_fleet_state(id,announced,attempts,retry_at,updated_at) VALUES(1,$1,$2,$3,$4)
 ON CONFLICT(id) DO UPDATE SET attempts=EXCLUDED.attempts,retry_at=EXCLUDED.retry_at,updated_at=EXCLUDED.updated_at`, announced, attempts, saturatingUnixAdd(now, dnsFailoverNotificationLease), now)
	if err != nil {
		return err
	}
	exists = true
	err = ErrDNSFailoverNotifierUnavailable
	if s.dnsFailoverNotifier != nil {
		err = s.dnsFailoverNotifier.NotifyAdmins(ctx, msg, true)
	}
	if err != nil {
		_, writeErr := conn.ExecContext(ctx, `UPDATE v2_dns_probe_fleet_state SET retry_at=$1 WHERE id=1`, saturatingUnixAdd(now, dnsFailoverRetryDelay(attempts)))
		if writeErr != nil {
			return writeErr
		}
		return ErrDNSFailoverNotifierUnavailable
	}
	if live {
		return clear()
	}
	return clearRetryProbeFleet(ctx, conn, true, true, now)
}

func clearRetryProbeFleet(ctx context.Context, conn *sql.Conn, announced, exists bool, now int64) error {
	if !exists {
		return nil
	}
	if !announced {
		_, err := conn.ExecContext(ctx, `DELETE FROM v2_dns_probe_fleet_state WHERE id=1`)
		return err
	}
	_, err := conn.ExecContext(ctx, `UPDATE v2_dns_probe_fleet_state SET announced=true,attempts=0,retry_at=0,updated_at=$1 WHERE id=1`, now)
	return err
}
