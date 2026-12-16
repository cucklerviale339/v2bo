package admin

import (
	"context"
	"database/sql"
	"net/netip"
	"strings"

	u "forest/go-api/internal/user"
)

type autoFailureProof struct {
	First    int64
	Isolated bool
	Role     string
}

func recordAutomaticRouteEvidence(ctx context.Context, tx *sql.Tx, change int64, c RouteCommand) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_auto_evidence(change_id,digest,checked_at,source_group,failure_at,isolated,role)
   VALUES($1,$2,$3,$4,$5,$6,$7)`, change, c.Evidence, c.EvidenceAt, c.Group, c.autoProof.First, c.autoProof.Isolated, c.autoProof.Role)
	if err == nil && (c.Action == "split" || c.Action == "temporary") {
		// Retain an exact event link while the source group awaits a review.
		err = tx.QueryRowContext(ctx, `UPDATE v2_entry_maintenance SET automatic_event=$1
   WHERE group_id=$2 AND actor=0 AND source_event=0 AND automatic_event=0 RETURNING group_id`, change, c.Group).Scan(new(int64))
	}
	return err
}

func autoPriorFault(ctx context.Context, tx *sql.Tx, g autoGroup, first int64) (bool, error) {
	// Require a prior independent incident plus an intervening reviewed return
	// and fresh baseline. Retries and confirmed infrastructure incidents don't count.
	var prior bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_entry_auto_evidence e JOIN v2_entry_change c ON c.id=e.change_id
  WHERE e.source_group=$1 AND e.isolated AND e.role='whitelist' AND e.failure_at>0 AND e.failure_at BETWEEN $2::bigint-86400 AND $2::bigint-1
   AND c.address_id=$3 AND c.routing_epoch=$4 AND c.actor=0 AND c.command IN ('temporary','split')
   AND c.marked_at=0 AND c.closed_at=0 AND c.created_at<$5
   AND EXISTS(SELECT FROM v2_entry_change x WHERE x.routing_epoch=c.routing_epoch AND x.address_id=c.address_id
    AND x.group_id=$1 AND x.id>c.id AND x.command IN('return','keep') AND x.created_at<$2))`,
		g.ID, first, g.Address, g.Epoch, g.Since).Scan(&prior)
	return prior, err
}

func allFailedPorts(checks []routeEndpoint, ports []int64) bool {
	if len(checks) == 0 || len(ports) == 0 {
		return false
	}
	available := map[int64]bool{}
	for _, d := range checks {
		if !d.Known || d.Success || d.ProbeID <= 0 {
			return false
		}
		available[d.Port] = true
	}
	for _, port := range ports {
		if port <= 0 || port > 65535 || !available[port] {
			return false
		}
	}
	return true
}

// Count current recipients for service continuity. A split also requires a
// credible comparison population at the beginning of the incident. A newly
// registered, reassigned, unbanned or renewed account is not evidence that an
// earlier delivery reached only a subset of those eligible at that time.
func autoCurrentRecipients(ctx context.Context, tx *sql.Tx, g autoGroup, first, at int64) ([]int64, bool, error) {
	ids := []int64{}
	uncertain := map[int64]bool{}
	err := scanRouteRows(ctx, tx, `SELECT m.user_id,
   (m.updated_at<=0 OR m.updated_at>=$3 OR COALESCE(u.created_at,0)<=0 OR u.created_at>=$3
    OR COALESCE(x.changed_at,0)>=$3)
   FROM v2_entry_assignment m
   LEFT JOIN v2_user u ON u.id=m.user_id
   LEFT JOIN v2_entry_eligibility_cutoff x ON x.user_id=m.user_id
   WHERE m.address_id=$1 AND m.group_id=$2
    AND NOT EXISTS(SELECT FROM v2_entry_feedback_member f WHERE f.user_id=m.user_id)
   ORDER BY m.user_id`, func(row *sql.Rows) error {
		var uid int64
		var changed bool
		if err := row.Scan(&uid, &changed); err != nil {
			return err
		}
		if changed {
			uncertain[uid] = true
		}
		ids = append(ids, uid)
		return nil
	}, g.Address, g.ID, first)
	if err != nil || len(ids) == 0 {
		return nil, false, err
	}
	var recipients []int64
	var unknown bool
	err = u.VisitRouteDecisions(ctx, tx, at, ids, nil, func(uid int64, ds []u.RouteDecision) {
		received := false
		for _, d := range ds {
			if d.Replacement || d.Source == "feedback" {
				unknown = unknown || d.Unknown
				return
			}
			if d.Address != g.Address {
				continue
			}
			if d.Unknown {
				unknown = true
				continue
			}
			if d.User == uid && d.Source == "group" && d.Host == g.Host && d.Group == g.ID {
				received = true
			}
		}
		if received {
			recipients = append(recipients, uid)
			unknown = unknown || uncertain[uid]
		}
	})
	if err != nil {
		return nil, false, err
	}
	return recipients, unknown, nil
}

func autoResolvedIP(host, ip string) string {
	if ip == "" {
		ip = host
	}
	addr, err := netip.ParseAddr(strings.Trim(ip, "[]"))
	if err != nil || addr.IsUnspecified() || addr.Zone() != "" {
		return ""
	}
	return addr.Unmap().String()
}

// A successful probe is needed before each failure episode. A failed DNS
// lookup or changed backend may justify a switch, never a member split.
func autoFailureSpan(samples []DispatchHistorySample, d routeEndpoint, at, cutoff int64) (int64, bool) {
	first, ok := investigationTimeoutStart(samples, d.dispatchSplitCandidate, at, cutoff)
	if !ok {
		return 0, false
	}
	ip := autoResolvedIP(d.Host, d.IP)
	if ip == "" {
		return first, false
	}
	for _, x := range samples {
		if x.Source != d.Source || x.TargetID != d.ID || x.ProbeID != d.ProbeID || x.Port != d.Port || x.Host != d.Host ||
			autoResolvedIP(x.Host, x.ResolvedIP) != ip {
			return first, false
		}
		if x.Success {
			return first, true
		}
		if x.Error != "timeout" {
			return first, false
		}
	}
	return first, false
}

func (s *DBService) autoOutage(ctx context.Context, tx *sql.Tx, g autoGroup, checks []routeEndpoint, at int64) (*RouteCommand, string, error) {
	if !allFailedPorts(checks, g.Ports) {
		return nil, "部分线路或端口缺少一致失败证据，仅告警", nil
	}
	cutoff := max(g.Armed, g.Since)
	var first int64
	samplingSlop := int64(60)
	identities := map[string]bool{}
	probes := map[int64]map[string]bool{}
	isolated := g.Policy == "smart" && g.Role != "review"
	for _, d := range checks {
		samplingSlop = max(samplingSlop, d.Interval+(d.Timeout+999)/1000)
		samples, err := autoHistory(ctx, tx, d, max(cutoff+1, at-86400))
		if err != nil {
			return nil, "", err
		}
		start, valid := autoFailureSpan(samples, d, at, cutoff+1)
		if start == 0 {
			return nil, "待各线路具备正常基线和连续十分钟的失败证据", nil
		}
		if !valid {
			isolated = false
		}
		if first == 0 || start < first {
			first = start
		}
		identities[autoResolvedIP(g.Host, d.IP)] = true
		if probes[d.Port] == nil {
			probes[d.Port] = map[string]bool{}
		}
		if line := autoResolvedIP("", d.ProbeIP); line != "" {
			probes[d.Port][line] = true
		}
	}
	for _, p := range probes {
		if len(p) < 2 {
			isolated = false
		}
	}
	if len(identities) != 1 || identities[""] {
		isolated = false
	}
	recipients, unknown, err := autoCurrentRecipients(ctx, tx, g, first, at)
	if err != nil {
		return nil, "", err
	}
	count := len(recipients)
	if count == 0 {
		return nil, "暂无当前有效的分组下发成员，仅告警", nil
	}
	if unknown || count < 2 {
		isolated = false
	}
	resources, err := scopedRouteResources(ctx, tx, at)
	if err != nil {
		return nil, "", err
	}
	pool, err := s.availableWithResources(ctx, tx, g.Ports, at, 2, resources)
	if err != nil {
		return nil, "", err
	}
	if len(pool) == 0 {
		return nil, "没有覆盖全部端口且健康的空闲备用地址，仅告警", nil
	}
	if len(pool) < 2 {
		isolated = false
	}
	from := first - 7200
	correlateFrom := first - samplingSlop
	if from <= cutoff || correlateFrom < at-int64(dispatchSampleRetention.Seconds()) {
		isolated = false
	}
	if isolated {
		ip := sortedRouteKeys(identities)[0]
		isolated, err = autoResourceIsolated(ctx, tx, g, ip, from, correlateFrom, at, resources)
		if err != nil {
			return nil, "", err
		}
	}
	if isolated {
		isolated, err = autoHealthyControls(ctx, tx, checks, pool, first, at)
		if err != nil {
			return nil, "", err
		}
	}
	var ids []int64
	var evidence string
	if isolated {
		ids, evidence, err = autoReceiptUsers(ctx, tx, g, at, from, first-1)
		if err != nil {
			return nil, "", err
		}
		if len(ids) == 0 || len(ids) >= count {
			isolated = false
		}
	}
	if isolated {
		// These witnesses are a subset of the distinct recipients on this host.
		// A past recipient with no verifiable current node (including an expired
		// account or an interrupted entitlement) must not turn a whole-group
		// incident into an apparently isolated subgroup. Keep service for everyone.
		var delivered int
		if err = tx.QueryRowContext(ctx, `SELECT count(DISTINCT user_id) FROM v2_entry_receipt
   WHERE host=$1 AND delivered_at BETWEEN $2 AND $3`, g.Host, from, first-1).Scan(&delivered); err != nil {
			return nil, "", err
		}
		if delivered != len(ids) {
			isolated = false
		}
	}
	ready := isolated
	if ready && g.Role == "whitelist" {
		ready, err = autoPriorFault(ctx, tx, g, first)
		if err != nil {
			return nil, "", err
		}
	}
	c := &RouteCommand{Action: "temporary", Group: g.ID, Host: pool[0].Host, Hours: 24,
		Note:      "全部受监控端口持续故障，临时保通并保留原组和常用地址，待人工复核",
		autoProof: autoFailureProof{First: first, Isolated: isolated, Role: g.Role}}
	if ready {
		c.Action = "split"
		c.Users = ids
		c.ReserveHost = pool[1].Host
		c.Note = "连续故障，按故障前两小时内可核实的本组下发记录细分观察，原组临时保通。未作人员确认"
	} else if isolated && g.Role == "whitelist" {
		c.Note = "老实人组本轮首次独立故障，临时保通，保留全部归属待复核"
	}
	// A fresh plan is recomputed inside the command transaction. Include the
	// control users as well, so equal-sized roster swaps invalidate the preview.
	c.Evidence = entryDigest([]any{first, isolated, recipients, autoPoolIdentity(pool), evidence})
	return c, "", nil
}

// Require two independent healthy addresses throughout the same interval as
// every failed port and probe. A temporarily healthy backup alone is not proof.
func autoHealthyControls(ctx context.Context, tx *sql.Tx, checks []routeEndpoint, pool []autoPoolHost, first, at int64) (bool, error) {
	if len(pool) < 2 {
		return false, nil
	}
	for _, d := range checks {
		clean := map[string]bool{}
		for _, p := range pool {
			for _, c := range p.Pool {
				if c.Port != d.Port || c.ProbeID != d.ProbeID || !c.Known || !c.Success || c.Host == d.Host {
					continue
				}
				ip := autoResolvedIP(c.Host, c.IP)
				if ip == "" || ip == autoResolvedIP(d.Host, d.IP) {
					continue
				}
				samples, err := autoHistory(ctx, tx, c, first-max(int64(120), 3*(c.Interval+(c.Timeout+999)/1000)))
				if err != nil {
					return false, err
				}
				for _, x := range samples {
					if x.Host != c.Host || x.Port != c.Port || autoResolvedIP(x.Host, x.ResolvedIP) != ip {
						return false, nil
					}
				}
				if investigationControlSpan(samples, c.dispatchSplitCandidate, first, at) {
					clean[ip] = true
				}
			}
		}
		if len(clean) < 2 {
			return false, nil
		}
	}
	return true, nil
}

func autoResourceIsolated(ctx context.Context, tx *sql.Tx, g autoGroup, ip string, from, correlateFrom, at int64, resources routeResources) (bool, error) {
	if ip == "" {
		return false, nil
	}
	for _, host := range []string{g.Host, ip} {
		if shared, cooling := resources.occupied(host, g.ID); shared || cooling {
			return false, nil
		}
	}
	var blocked bool
	// Down events are emitted once per transition. Comparing only the last
	// ten minutes misses simultaneous outages recovered before the decision.
	// Anchor the exclusion at the first failed sample with one check interval
	// of tolerance, and include failed samples from ongoing earlier incidents.
	err := tx.QueryRowContext(ctx, `SELECT
   NOT EXISTS(SELECT FROM v2_entry_receipt_issue WHERE id=1 AND failure_at<$1)
   OR EXISTS(SELECT FROM v2_entry_receipt r WHERE r.host IN($2,$3) AND r.delivered_at BETWEEN $1 AND $4 AND
     (NOT r.precise OR r.source<>'group' OR r.host<>$2 OR r.port NOT BETWEEN 1 AND 65535
       OR r.group_id<>$5 OR r.address_id<>$6 OR r.generation<>$7 OR r.epoch<>$8
       OR r.insider_version<>$9 OR r.node_version<>$10
       OR NOT EXISTS(SELECT FROM v2_entry_assignment a JOIN v2_node_address_binding b ON b.address_group_id=a.address_id
         WHERE a.address_id=r.address_id AND a.user_id=r.user_id AND a.group_id=r.group_id
         AND a.version=r.relation_version AND b.version=r.binding_version AND r.node=b.server_type||'-'||b.server_id::text)))
   OR EXISTS(SELECT FROM v2_dispatch_monitor m JOIN v2_dispatch_monitor_state d ON d.monitor_id=m.id AND d.version=m.version
     WHERE m.enabled AND NOT m.deleted AND m.host<>$2 AND (d.resolved_ip=$3 OR (NOT d.success AND d.reported_at>=$11)))
   OR EXISTS(SELECT FROM v2_dispatch_monitor m JOIN v2_dispatch_monitor_port p ON p.monitor_id=m.id
     JOIN v2_dispatch_monitor_port_state d ON d.target_id=p.id AND d.version=m.version
     WHERE m.enabled AND NOT m.deleted AND m.host<>$2 AND (d.resolved_ip=$3 OR (NOT d.success AND d.reported_at>=$11)))
   OR EXISTS(SELECT FROM v2_dispatch_history h WHERE h.kind='event' AND h.source='entry' AND h.event_type='down'
     AND h.host<>$2 AND h.created_at BETWEEN $11 AND $4)
   OR EXISTS(SELECT FROM v2_dispatch_history h WHERE h.kind='sample' AND h.source='entry' AND NOT h.success
     AND h.host<>$2 AND h.created_at BETWEEN $11 AND $4)`, from, g.Host, ip, at, g.ID, g.Address, g.Generation, g.Epoch, g.GlobalVersion, g.NodeVersion, correlateFrom).Scan(&blocked)
	return !blocked && err == nil, err
}
