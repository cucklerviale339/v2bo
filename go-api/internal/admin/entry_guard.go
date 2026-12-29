package admin

import (
	"context"
	"database/sql"
	"net/netip"
	"time"
)

// Maintenance is a hold, not a timer that silently changes routing. It remains
// in force until a reviewed finish or an explicit decision to keep the target.
func entryHeld(ctx context.Context, tx *sql.Tx, group int64) (bool, error) {
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_entry_maintenance WHERE group_id=$1)`, group).Scan(&held)
	return held, err
}
func requireEntryEditable(ctx context.Context, tx *sql.Tx, group int64) error {
	held, err := entryHeld(ctx, tx, group)
	if err != nil {
		return err
	}
	if held {
		return splitEditInvalid("此分配正在维护或等待故障复核，请先在入口管理结束处理")
	}
	return nil
}

// Require concurrent, fresh failures from the same probe for distinct names
// resolving to the same IP. A coincidence is a reason to defer classification,
// never an attribution of fault or a reason to move users automatically.
func (s *DBService) relatedEntryFailure(ctx context.Context, tx *sql.Tx, monitor int64, probes []investigationProbe) (bool, error) {
	if len(probes) == 0 {
		return false, nil
	}
	for _, p := range probes {
		if p.Success || s.dispatchProbeResetBlocked(p.ProbeID) {
			return false, nil
		}
	}
	for _, p := range probes {
		ip, err := netip.ParseAddr(p.ResolvedIP)
		if err != nil || !ip.IsValid() || ip.IsUnspecified() {
			continue
		}
		rows, e := tx.QueryContext(ctx, `SELECT DISTINCT m.id FROM v2_dispatch_monitor_state st
  JOIN v2_dispatch_monitor m ON m.id=st.monitor_id AND m.version=st.version AND m.enabled AND NOT m.deleted
  JOIN v2_dispatch_monitor src ON src.id=$1 AND src.host<>m.host AND src.check_port=m.check_port
  JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id AND b.probe_id=st.probe_id
  WHERE st.probe_id=$2 AND NOT st.success AND st.resolved_ip=$3 AND st.reported_at BETWEEN $4::bigint-90 AND $4::bigint+90
  AND EXISTS(SELECT 1 FROM v2_dispatch_investigation_group g WHERE g.active AND g.monitor_id=m.id)`, monitor, p.ProbeID, p.ResolvedIP, p.Reported)
		if e != nil {
			return false, e
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return false, e
			}
			ids = append(ids, id)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return false, e
		}
		for _, id := range ids {
			_, other, fresh, err := investigationProbeConfig(ctx, tx, id)
			if err != nil {
				return false, err
			}
			match := false
			for _, v := range other {
				if v.Success || s.dispatchProbeResetBlocked(v.ProbeID) {
					fresh = false
				}
				if v.ProbeID == p.ProbeID && v.ResolvedIP == p.ResolvedIP && v.Reported >= p.Reported-90 && v.Reported <= p.Reported+90 {
					match = true
				}
			}
			if fresh && match {
				return true, nil
			}
		}
	}
	return s.entryNetworkFailure(ctx, tx, monitor, probes)
}

// Correlation only defers classification. One outside IP on the same probe
// is not sufficient. A shared resolved IP across ports, or an outage of
// several independent endpoints on a probe or carrier, warrants review.
func (s *DBService) entryNetworkFailure(ctx context.Context, tx *sql.Tx, monitor int64, probes []investigationProbe) (bool, error) {
	for _, p := range probes {
		if p.Success || s.dispatchProbeResetBlocked(p.ProbeID) {
			continue
		}
		rows, e := tx.QueryContext(ctx, `SELECT DISTINCT st.monitor_id,st.probe_id,COALESCE(st.resolved_ip,''),b.run_id,st.version,
   coalesce(pc.carrier,''),coalesce(other.carrier,'')
   FROM v2_dispatch_monitor_state st
   JOIN v2_dispatch_monitor m ON m.id=st.monitor_id AND m.version=st.version AND m.enabled AND NOT m.deleted
   JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id AND b.probe_id=st.probe_id
   LEFT JOIN v2_address_probe_carrier pc ON pc.probe_id=$2
   LEFT JOIN v2_address_probe_carrier other ON other.probe_id=st.probe_id
   WHERE NOT st.success AND st.monitor_id<>$1 AND st.reported_at BETWEEN $3::bigint-90 AND $3::bigint+90
   AND (st.probe_id=$2 OR (pc.carrier IN('电信','联通','移动') AND other.carrier=pc.carrier))
   AND EXISTS (SELECT 1 FROM v2_dispatch_investigation_group g WHERE g.active AND g.monitor_id=m.id
    AND NOT EXISTS(SELECT 1 FROM v2_entry_maintenance h WHERE h.group_id=g.id))`, monitor, p.ProbeID, p.Reported)
		if e != nil {
			return false, e
		}
		type ref struct {
			id, probe, run, version int64
			ip, carrier, other      string
		}
		var candidates []ref
		for rows.Next() {
			var r ref
			if e = rows.Scan(&r.id, &r.probe, &r.ip, &r.run, &r.version, &r.carrier, &r.other); e != nil {
				rows.Close()
				return false, e
			}
			candidates = append(candidates, r)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return false, e
		}
		ips := map[netip.Addr]bool{}
		networks := map[netip.Addr]bool{}
		peers := map[int64]bool{}
		target, _ := netip.ParseAddr(p.ResolvedIP)
		for _, r := range candidates {
			ip, e := netip.ParseAddr(r.ip)
			if e != nil || ip.IsUnspecified() || s.dispatchProbeResetBlocked(r.probe) {
				continue
			}
			_, states, fresh, e := investigationProbeConfig(ctx, tx, r.id)
			if e != nil {
				return false, e
			}
			if !fresh {
				continue
			}
			for _, state := range states {
				if state.ProbeID != r.probe || state.Success || state.RunID != r.run || state.Version != r.version || state.ResolvedIP != r.ip || state.Reported < p.Reported-90 || state.Reported > p.Reported+90 {
					continue
				}
				if r.probe == p.ProbeID {
					if target.IsValid() && target.Unmap() == ip.Unmap() {
						return true, nil
					}
					ips[ip.Unmap()] = true
				}
				if r.carrier != "" && r.carrier != "其他" && r.carrier == r.other && target.Unmap() != ip.Unmap() {
					networks[ip.Unmap()] = true
					peers[r.probe] = true
				}
				if len(ips) >= 2 || len(networks) >= 2 && len(peers) >= 2 {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func requireNoBusinessHold(ctx context.Context, tx *sql.Tx, userIDs string) error {
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_entry_maintenance h JOIN v2_dispatch_investigation_member m ON m.group_id=h.group_id WHERE m.user_id IN(SELECT value::bigint FROM jsonb_array_elements_text($1::jsonb)))`, userIDs).Scan(&held)
	if err != nil {
		return err
	}
	if held {
		return splitEditInvalid("成员关联的业务分配正在维护，暂不能调整全站覆盖")
	}
	return nil
}

func coolEntry(ctx context.Context, tx *sql.Tx, host string) error {
	// Legacy maintenance and restore still use the original ownership
	// tables. Limit cleanup here to the host this operation just released.
	host = routeHealthHost(host)
	var pool bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_dispatch_check_target WHERE kind='pool' AND host=$1)`, host).Scan(&pool); err != nil {
		return err
	}
	if !pool {
		return coolNonPoolEntry(ctx, tx, host)
	}
	refs, err := legacyPoolReferences(ctx, tx)
	if err != nil || len(refs[host]) > 0 {
		return err
	}
	at, _ := addressClock()
	resources, err := scopedRouteResources(ctx, tx, at)
	if err != nil || len(resources[host]) > 0 {
		return err
	}
	return clearPoolEntryChecks(ctx, tx, []string{host})
}

func coolNonPoolEntry(ctx context.Context, tx *sql.Tx, host string) error {
	now := time.Now().Unix()
	_, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_cooldown(host,released_at,until_at)
 SELECT $1::text,$2::bigint,$2::bigint+1800 WHERE NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_group WHERE active AND (host=$1 OR ordinary_host=$1 OR temporary_host=$1))
 AND NOT EXISTS(SELECT FROM v2_dispatch_check_target WHERE kind='pool' AND host=$1)
 ON CONFLICT(host) DO UPDATE SET released_at=EXCLUDED.released_at,until_at=EXCLUDED.until_at`, host, now)
	return err
}

func addReservedEntryHosts(ctx context.Context, db dispatchQueryer, hosts map[string]bool) error {
	rows, err := db.QueryContext(ctx, `SELECT host FROM v2_entry_maintenance
 UNION SELECT temporary_host FROM v2_dispatch_investigation_group WHERE active AND temporary_host<>''
 UNION SELECT host FROM v2_entry_incident WHERE closed_at=0 AND (marked_at>0 OR created_at>$1)`, time.Now().Unix()-86400)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		if err = rows.Scan(&h); err != nil {
			return err
		}
		hosts[h] = true
	}
	return rows.Err()
}
