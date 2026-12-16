package admin

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	usersvc "forest/go-api/internal/user"
)

type AddressReport struct {
	Scope                          *addressScopeSummary `json:",omitempty"`
	Temporary                      map[string]int
	Origins                        map[string]*AddressOriginCounts `json:",omitempty"`
	Other, DirectAndCovered        int
	SourceUsers                    map[string]int `json:",omitempty"`
	Revision                       string
	Usage                          map[int64]AddressUsage
	Carriers                       map[int64]string
	Deleted, Missing, Insufficient int
	*usersvc.AddressReport
	Snapshot, Generated    int64
	Monitors               map[string]DispatchMonitor
	Risk, Partial, Unknown int
	Linked                 []int64
	Recovery               map[string][]int64
	Health                 map[string]string
	Roles                  map[int64]string
}

// AddressOriginCounts records the routes actually selected by the report, not
// configuration references. Keys can overlap when one account has several nodes.
type AddressOriginCounts struct {
	Sources     map[string]int
	Groups      map[int64]int
	DirectRules map[int64]int
	Unmatched   int
}

func addressOriginsByHost(members []usersvc.AddressMember) map[string]*AddressOriginCounts {
	out := make(map[string]*AddressOriginCounts)
	type destination struct{ host, source string }
	type assignment struct {
		host  string
		group int64
	}
	for _, m := range members {
		if !m.Valid || m.Outside || len(m.Routes) == 0 {
			continue
		}
		seen := map[destination]bool{}
		assigned := map[assignment]bool{}
		hosts := map[string]bool{}
		for _, r := range m.Routes {
			if r.Host == "" {
				continue
			}
			row := out[r.Host]
			if row == nil {
				row = &AddressOriginCounts{Sources: map[string]int{}, Groups: map[int64]int{}, DirectRules: map[int64]int{}}
				out[r.Host] = row
			}
			if m.Rule == 0 && m.BoundGroup == 0 && !hosts[r.Host] {
				hosts[r.Host] = true
				row.Unmatched++
			}
			key := destination{r.Host, r.Source}
			if !seen[key] {
				seen[key] = true
				row.Sources[r.Source]++
				if r.Source == "直接下发" && m.Rule > 0 {
					row.DirectRules[m.Rule]++
				}
			}
			g := assignment{r.Host, r.GroupID}
			if r.GroupID > 0 && !assigned[g] {
				assigned[g] = true
				row.Groups[r.GroupID]++
			}
		}
	}
	return out
}

func monitorLabel(m DispatchMonitor) string {
	if m.Deleted {
		return "已删除"
	}
	if !m.Enabled || len(m.States) == 0 {
		return "未监控"
	}
	failures, unknown := 0, 0
	for _, state := range m.States {
		if state.Stale || !state.Online || state.Success == nil {
			unknown++
		} else if !*state.Success {
			failures++
		}
	}
	switch {
	case failures == len(m.States):
		return "异常"
	case failures > 0:
		return "局部异常"
	case unknown > 0:
		return "数据不足"
	default:
		return "正常"
	}
}

func (s *DBService) NodeAddressReport(ctx context.Context, id, detail int64, preview bool) (AddressReport, error) {
	var out AddressReport
	if s.db == nil {
		return out, ErrUnavailable
	}
	allow := addressPreviewAllowed()
	if preview && !allow {
		return out, splitEditInvalid("当前未开放此预览")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	return s.addressReportTx(ctx, tx, id, detail, preview)
}
func (s *DBService) addressReportTx(ctx context.Context, tx *sql.Tx, id, detail int64, preview bool) (AddressReport, error) {
	var out AddressReport
	var err error
	allow := addressPreviewAllowed()
	if preview && !allow {
		return out, splitEditInvalid("当前未开放此预览")
	}
	config, err := listAddressConfig(ctx, tx, &id)
	if err != nil {
		return out, err
	}
	if len(config) != 1 {
		return out, errors.New("地址组已变更，请刷新配置")
	}
	enabled := config[0].Enabled == 1
	out.Revision = config[0].Revision
	out.Generated = time.Now().Unix()
	at, snapshot := addressClock()
	out.Snapshot = snapshot
	out.AddressReport, err = usersvc.AddressGroupReport(ctx, tx, id, detail, at, enabled, preview)
	if err != nil {
		return out, err
	}
	out.CanPreview = allow
	if err = loadAddressScopeSummary(ctx, tx, id, &out); err != nil {
		return out, err
	}
	if detail == -1 {
		out.Origins = addressOriginsByHost(out.All)
		out.SourceUsers = map[string]int{}
		for _, m := range out.All {
			if !m.Valid || m.Outside || len(m.Routes) == 0 {
				continue
			}
			seen := map[string]bool{}
			for _, route := range m.Routes {
				if !seen[route.Source] {
					out.SourceUsers[route.Source]++
					seen[route.Source] = true
				}
			}
			if matchesView(m, "其他来源", out.Health) {
				out.Other++
			}
			if seen["直接下发"] && (seen["业务分组"] || seen["全站分组"]) {
				out.DirectAndCovered++
			}
		}
	}
	out.Health = map[string]string{}
	out.Roles = map[int64]string{}
	out.Monitors = map[string]DispatchMonitor{}
	out.Recovery = map[string][]int64{}
	hostKeys := map[string]map[string]bool{}
	for _, r := range config[0].Rules {
		h := usersvc.NormalizeDispatchHost(r.Host)
		if h == "" {
			continue
		}
		if hostKeys[h] == nil {
			hostKeys[h] = map[string]bool{}
		}
		hostKeys[h][r.Host] = true
	}
	refs, err := tx.QueryContext(ctx, `SELECT DISTINCT m.origin_host,g.id FROM v2_dispatch_investigation_member m JOIN v2_dispatch_investigation_group g ON g.id=m.group_id WHERE g.active AND g.route_scope='business'
 AND NOT EXISTS(SELECT 1 FROM v2_entry_scope_member b WHERE b.address_id=$1 AND b.user_id=m.user_id)
 ORDER BY 2,1`, id)
	if err != nil {
		return out, err
	}
	for refs.Next() {
		var host string
		var gid int64
		if err := refs.Scan(&host, &gid); err != nil {
			refs.Close()
			return out, err
		}
		for raw := range hostKeys[usersvc.NormalizeDispatchHost(host)] {
			if ids := out.Recovery[raw]; len(ids) == 0 || ids[len(ids)-1] != gid {
				out.Recovery[raw] = append(ids, gid)
			}
		}
	}
	refs.Close()
	if refs.Err() != nil {
		return out, refs.Err()
	}

	hosts := map[string]bool{}
	for h := range out.Hosts {
		hosts[h] = true
	}
	for _, rule := range out.Rules {
		for host := range rule.Destinations {
			hosts[host] = true
		}
	}
	for _, change := range out.Changes {
		for _, host := range strings.Split(change.Before+", "+change.After, ", ") {
			if _, h, ok := strings.Cut(host, " → "); ok {
				host = h
			}
			if host != "" {
				hosts[host] = true
			}
		}
	}
	entries := make([]usersvc.DispatchEntry, 0, len(hosts))
	for h := range hosts {
		entries = append(entries, usersvc.DispatchEntry{Host: h})
	}
	monitors, err := s.readDispatchMonitorsAt(ctx, tx, entries, true, at)
	if err != nil {
		return out, err
	}
	for _, m := range monitors {
		out.Monitors[m.Host] = m
		out.Health[m.Host] = monitorLabel(m)

	}
	groups, err := tx.QueryContext(ctx, "SELECT g.id,g.lifecycle_role,g.ordinary_address_group_id,COALESCE(NULLIF(g.temporary_host,''),CASE WHEN h.source_event=0 AND h.host<>g.host THEN g.host ELSE '' END) FROM v2_dispatch_investigation_group g LEFT JOIN v2_entry_maintenance h ON h.group_id=g.id WHERE g.active ORDER BY g.id")
	if err != nil {
		return out, err
	}
	defer groups.Close()
	temp := map[int64]string{}
	for groups.Next() {
		var groupID, linked int64
		var role, temporary string
		if err := groups.Scan(&groupID, &role, &linked, &temporary); err != nil {
			return out, err
		}
		out.Roles[groupID] = role
		if temporary != "" {
			temp[groupID] = temporary
		}
		if linked == id {
			out.Linked = append(out.Linked, groupID)
		}
	}
	if err = groups.Err(); err != nil {
		return out, err
	}
	if err := addressUsage(ctx, tx, id, &out); err != nil {
		return out, err
	}
	out.Carriers = map[int64]string{}
	carriers, err := carrierRecords(ctx, tx)
	if err != nil {
		return out, err
	}
	for _, p := range carriers {
		out.Carriers[p.ID] = p.Carrier
	}
	out.Temporary = map[string]int{}
	for _, m := range out.All {
		if len(temp) > 0 && m.Valid {
			seen := map[string]bool{}
			for _, r := range m.Routes {
				if r.Host != "" && temp[r.GroupID] == r.Host && !seen[r.Host] {
					out.Temporary[r.Host]++
					seen[r.Host] = true
				}
			}
		}
		if matchesView(m, "已删除", out.Health) {
			out.Deleted++
		}
		if matchesView(m, "未监控", out.Health) {
			out.Missing++
		}
		if matchesView(m, "数据不足", out.Health) {
			out.Insufficient++
		}
		if matchesView(m, "异常", out.Health) {
			out.Risk++
		}
		if matchesView(m, "局部异常", out.Health) {
			out.Partial++
		}
		if matchesView(m, "监控不全", out.Health) {
			out.Unknown++
		}
	}
	return out, groups.Err()
}
