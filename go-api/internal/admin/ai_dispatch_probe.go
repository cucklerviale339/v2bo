package admin

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	usersvc "forest/go-api/internal/user"
)

// The assistant has no destination, timeout, URL, or port parameter. IDs are
// in separate namespaces. Only the primary ports of existing, enabled checks
// can be selected. A one-shot run never updates continuous health.
type AIProbeSelection struct {
	MonitorIDs []int64 `json:"monitor_ids,omitempty"`
	PoolIDs    []int64 `json:"pool_ids,omitempty"`
	ProbeIDs   []int64 `json:"probe_ids,omitempty"`
}

type AIProbePeer struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Session int64  `json:"session"`
}
type AIProbeTarget struct {
	Kind      string        `json:"kind"`
	ID        int64         `json:"id"`
	Host      string        `json:"host"`
	Port      int64         `json:"port"`
	Version   int64         `json:"version"`
	TimeoutMS int64         `json:"timeout_ms"`
	Probes    []AIProbePeer `json:"probes"`
}

var ErrProbePlanChanged = errors.New("探针或主检测目标已变化、未绑定或离线，请刷新后确认")

func (x AIProbeSelection) Valid() bool {
	if n := len(x.MonitorIDs) + len(x.PoolIDs); n < 1 || n > 20 || len(x.ProbeIDs) > 20 {
		return false
	}
	for _, ids := range [][]int64{x.MonitorIDs, x.PoolIDs, x.ProbeIDs} {
		seen := map[int64]bool{}
		for _, id := range ids {
			if id <= 0 || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	return true
}

// Lock the precise config that will be enqueued, including the probe
// session. A heartbeat timestamp alone does not invalidate a proposal.
func (s *DBService) CaptureAIProbePlan(ctx context.Context, tx *sql.Tx, sel AIProbeSelection) ([]AIProbeTarget, error) {
	if !sel.Valid() {
		return nil, ErrDNSProbeInvalidRequest
	}
	// A saved monitor can outlive its last ordinary owner. Recheck the
	// current inventory on both preview and approval, even for a known ID.
	var allowed map[string]bool
	if len(sel.MonitorIDs) > 0 {
		entries, err := usersvc.MonitorDispatchEntriesFrom(ctx, tx)
		if err != nil {
			return nil, err
		}
		allowed, err = dispatchTaskHosts(ctx, tx, entries)
		if err != nil {
			return nil, err
		}
	}
	out := make([]AIProbeTarget, 0, len(sel.MonitorIDs)+len(sel.PoolIDs))
	seen := map[string]bool{}
	peers := map[int64]bool{}
	pairs := 0
	now := time.Now().Unix()
	for _, kind := range []string{"entry", "pool"} {
		ids := sel.MonitorIDs
		query := `SELECT host, check_port, version, tcp_timeout_ms FROM v2_dispatch_monitor WHERE id=$1 AND enabled AND NOT deleted FOR SHARE`
		probes := `SELECT p.id,p.name,b.run_id,p.last_heartbeat_at FROM v2_dispatch_monitor_probe b JOIN v2_dns_probe p ON p.id=b.probe_id AND p.enabled=1 WHERE b.monitor_id=$1 ORDER BY p.id FOR SHARE OF p,b`
		if kind == "pool" {
			ids = sel.PoolIDs
			query = `SELECT host, port, version, tcp_timeout_ms FROM v2_dispatch_check_target WHERE kind='pool' AND id=$1 AND enabled FOR SHARE`
			probes = `SELECT p.id,p.name,b.session,p.last_heartbeat_at FROM v2_dispatch_check_binding b JOIN v2_dns_probe p ON p.id=b.probe_id AND p.enabled=1 WHERE b.target_id=$1 ORDER BY p.id FOR SHARE OF p,b`
		}
		sorted := slices.Clone(ids)
		slices.Sort(sorted)
		for _, id := range sorted {
			t := AIProbeTarget{Kind: kind, ID: id}
			if err := tx.QueryRowContext(ctx, query, id).Scan(&t.Host, &t.Port, &t.Version, &t.TimeoutMS); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, ErrProbePlanChanged
				}
				return nil, err
			}
			if kind == "entry" && !allowed[t.Host] {
				return nil, ErrProbePlanChanged
			}
			key := fmt.Sprintf("%s/%d", routeHealthHost(t.Host), t.Port)
			if seen[key] {
				return nil, ErrDNSProbeInvalidRequest
			}
			seen[key] = true
			rows, err := tx.QueryContext(ctx, probes, id)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var p AIProbePeer
				var last sql.NullInt64
				if err = rows.Scan(&p.ID, &p.Name, &p.Session, &last); err != nil {
					rows.Close()
					return nil, err
				}
				if len(sel.ProbeIDs) > 0 && !slices.Contains(sel.ProbeIDs, p.ID) {
					continue
				}
				if !dnsProbeHeartbeatFresh(last, now, defaultProbeOfflineSec) || p.Session <= 0 || s.dispatchProbeResetBlocked(p.ID) {
					rows.Close()
					return nil, ErrProbePlanChanged
				}
				t.Probes = append(t.Probes, p)
				peers[p.ID] = true
				pairs++
				if pairs > 100 || len(peers) > 20 {
					rows.Close()
					return nil, ErrDNSProbeInvalidRequest
				}
			}
			rows.Close()
			if err = rows.Err(); err != nil {
				return nil, err
			}
			if len(t.Probes) == 0 || len(sel.ProbeIDs) > 0 && len(sel.ProbeIDs) != len(t.Probes) {
				return nil, ErrProbePlanChanged
			}
			out = append(out, t)
		}
	}
	return out, nil
}

// Keep the action receipt and the existing queue in a single transaction.
// A lost response cannot create a second job on another approval attempt.
func (s *DBService) QueueAIProbePlan(ctx context.Context, tx *sql.Tx, sel AIProbeSelection, expected []AIProbeTarget) (int64, error) {
	targets, err := s.CaptureAIProbePlan(ctx, tx, sel)
	if err != nil {
		return 0, err
	}
	if len(targets) != len(expected) {
		return 0, ErrProbePlanChanged
	}
	selected := make([]dispatchSelection, 0, len(targets))
	for i, t := range targets {
		x := expected[i]
		if x.Kind != t.Kind || x.ID != t.ID || x.Host != t.Host || x.Port != t.Port || x.Version != t.Version || x.TimeoutMS != t.TimeoutMS || !slices.Equal(x.Probes, t.Probes) {
			return 0, ErrProbePlanChanged
		}
		item := dispatchSelection{host: t.Host, port: t.Port, timeout: t.TimeoutMS, name: t.Host, scope: usersvc.DispatchEntry{Host: t.Host, Sources: []string{fmt.Sprintf("AI 运维复测 %s #%d", t.Kind, t.ID)}, UserIDs: []string{}, UserIDRanges: []string{}}}
		for _, p := range t.Probes {
			item.probes = append(item.probes, p.ID)
		}
		selected = append(selected, item)
	}
	return insertDispatchRun(ctx, tx, selected)
}

// ListAIProbeStatus deliberately omits token material and install commands.
// A missing heartbeat and a heartbeat in the future both fail closed.
type AIProbeStatus struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Enabled         bool   `json:"enabled"`
	Status          string `json:"status"`
	Version         string `json:"version"`
	Arch            string `json:"arch"`
	PublicIP        string `json:"public_ip,omitempty"`
	LastHeartbeatAt *int64 `json:"last_heartbeat_at"`
	PrewarmCount    int64  `json:"prewarm_count"`
	ResetPending    bool   `json:"reset_pending"`
}
type AIProbeOverview struct {
	AsOf               int64 `json:"as_of"`
	OfflineAfter       int64 `json:"offline_after_seconds"`
	Enabled            int   `json:"enabled"`
	Online             int   `json:"online"`
	Offline            int   `json:"offline"`
	NeverSeen          int   `json:"never_seen"`
	InvalidClock       int   `json:"invalid_clock"`
	KnownOnlineExits   int   `json:"known_online_exits"`
	UnknownOnlineExits int   `json:"unknown_online_exits"`
}

func (s *DBService) ListAIProbeStatus(ctx context.Context) ([]AIProbeStatus, AIProbeOverview, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,enabled=1,version,arch,public_ip,last_heartbeat_at,prewarm_count FROM v2_dns_probe ORDER BY id`)
	info := AIProbeOverview{AsOf: time.Now().Unix(), OfflineAfter: defaultProbeOfflineSec}
	if err != nil {
		return nil, info, err
	}
	defer rows.Close()
	active := map[string]bool{}
	items := []AIProbeStatus{}
	for rows.Next() {
		var x AIProbeStatus
		var hb sql.NullInt64
		if err = rows.Scan(&x.ID, &x.Name, &x.Enabled, &x.Version, &x.Arch, &x.PublicIP, &hb, &x.PrewarmCount); err != nil {
			return nil, info, err
		}
		if hb.Valid {
			x.LastHeartbeatAt = &hb.Int64
		}
		x.ResetPending = s.dispatchProbeResetBlocked(x.ID)
		if x.Enabled {
			info.Enabled++
		}
		switch {
		case !x.Enabled:
			x.Status = "disabled"
		case !hb.Valid:
			x.Status = "never_seen"
			info.NeverSeen++
		case hb.Int64 > info.AsOf || hb.Int64 < 0:
			x.Status = "invalid_clock"
			info.InvalidClock++
		case dnsProbeHeartbeatFresh(hb, info.AsOf, info.OfflineAfter):
			x.Status = "online"
			info.Online++
			if x.PublicIP != "" {
				active[x.PublicIP] = true
			} else {
				info.UnknownOnlineExits++
			}
		default:
			x.Status = "offline"
			info.Offline++
		}
		items = append(items, x)
	}
	info.KnownOnlineExits = len(active)
	return items, info, rows.Err()
}

// References are reservations. This intentionally shares the pool's
// production reader, without performing a subscription simulation or DNS lookup.
type AIHostReference struct {
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	GroupID int64  `json:"group_id,omitempty"`
	RuleID  int64  `json:"rule_id,omitempty"`
	Alias   string `json:"alias,omitempty"`
}

func (s *DBService) ReadAIHostReferences(ctx context.Context, host string) (string, []AIHostReference, error) {
	if err := s.ensureDispatchMonitorSchema(ctx); err != nil {
		return "", nil, err
	}
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return "", nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	active, err := routeLifecycleActive(ctx, tx)
	if err != nil {
		return "", nil, err
	}
	host = routeHealthHost(host)
	result := []AIHostReference{}
	mode := "legacy"
	if active {
		mode = "scoped"
		at, _ := addressClock()
		inventory, err := scopedRouteResources(ctx, tx, at)
		if err != nil {
			return "", nil, err
		}
		for _, x := range inventory[host] {
			item := AIHostReference{Kind: "reservation", Label: x.Name, Alias: x.Alias}
			switch {
			case x.Owner > 0:
				item.GroupID = x.Owner
				item.Kind = "group"
			case x.Owner < 0:
				item.RuleID = -x.Owner
				item.Kind = "global"
			case x.Node != "":
				item.Kind = "node"
			}
			if x.Alias != "" {
				item.Kind = "alias"
			}
			result = append(result, item)
		}
	} else {
		refs, err := legacyDispatchReferences(ctx, tx, true)
		if err != nil {
			return "", nil, err
		}
		for _, label := range refs[host] {
			result = append(result, AIHostReference{Kind: "legacy", Label: label})
		}
	}
	slices.SortFunc(result, func(a, b AIHostReference) int {
		if n := strings.Compare(a.Kind, b.Kind); n != 0 {
			return n
		}
		if n := strings.Compare(a.Label, b.Label); n != 0 {
			return n
		}
		if n := cmp.Compare(a.GroupID, b.GroupID); n != 0 {
			return n
		}
		if n := cmp.Compare(a.RuleID, b.RuleID); n != 0 {
			return n
		}
		return strings.Compare(a.Alias, b.Alias)
	})
	return mode, slices.Compact(result), tx.Commit()
}
