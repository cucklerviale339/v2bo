package admin

import (
	"context"
	"database/sql"
	"fmt"
	usersvc "forest/go-api/internal/user"
	"sort"
	"strconv"
	"strings"
	"time"
)

type EntryCoverage struct {
	Reason, Destination string
	Count               int
}
type entryFilter struct{}
type entryEventsOnly struct{}
type entryDetailOnly struct{}

// WithEntryDetail restricts all totals to the requested allocation.
// Existing board callers still receive the site totals.
func WithEntryDetail(ctx context.Context) context.Context {
	return context.WithValue(ctx, entryDetailOnly{}, true)
}

func WithEventsOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, entryEventsOnly{}, true)
}

func entryHealthDetail(m DispatchMonitor) string {
	if m.Deleted {
		return "监控已删除"
	}
	if !m.Enabled {
		return "未启用监控"
	}
	if len(m.States) == 0 {
		return "未配置探针"
	}
	offline, stale, missing := 0, 0, 0
	for _, s := range m.States {
		switch {
		case !s.Online:
			offline++
		case s.ReportedAt == nil || *s.ReportedAt <= 0:
			missing++
		case s.Stale:
			stale++
		case s.Success == nil:
			missing++
		}
	}
	var labels []string
	if offline > 0 {
		labels = append(labels, fmt.Sprintf("%d 个探针离线", offline))
	}
	if stale > 0 {
		labels = append(labels, fmt.Sprintf("%d 份数据过期", stale))
	}
	if missing > 0 {
		labels = append(labels, fmt.Sprintf("%d 个探针缺少数据", missing))
	}
	return strings.Join(labels, "、")
}
func WithEntrySearch(ctx context.Context, raw string) context.Context {
	return context.WithValue(ctx, entryFilter{}, strings.TrimSpace(raw))
}

// An exact numeric lookup matches an event, a source or an allocation.
// A date is interpreted as a Shanghai calendar day regardless of DB timezone.
func entrySearch(ctx context.Context) (string, int64, int64, error) {
	q, _ := ctx.Value(entryFilter{}).(string)
	if len([]rune(q)) > 128 || strings.IndexByte(q, 0) >= 0 {
		return "", 0, 0, splitEditInvalid("搜索内容过长或无效")
	}
	if q == "" {
		return "", 0, 0, nil
	}
	if strings.HasPrefix(q, "#") {
		n, e := strconv.ParseInt(strings.TrimPrefix(q, "#"), 10, 64)
		if e != nil || n <= 0 {
			return "", 0, 0, splitEditInvalid("请输入有效编号")
		}
		return "", n, 0, nil
	}
	if day, e := time.ParseInLocation("2006-01-02", q, time.FixedZone("CST", 8*3600)); e == nil {
		return "", 0, day.Unix(), nil
	}
	return strings.ToLower(q), 0, 0, nil
}
func entryHealth(label string) string {
	if label == "" {
		return "未监控"
	}
	return label
}
func entryUnknown(label string) bool {
	return label != "正常" && label != "局部异常" && label != "异常"
}

func routeReasons(routes []usersvc.EntryRoute) (string, string) {
	if len(routes) == 0 {
		return "没有可见节点", ""
	}
	types, hosts := map[string]bool{}, map[string]bool{}
	for _, r := range routes {
		if r.Host == "" || r.Host == "<nil>" {
			continue
		}
		if r.Private {
			types["其他规则覆盖"] = true
			continue
		}
		reason := r.Reason
		switch {
		case r.Origin == "*":
			reason = "全站分配接管"
		case r.Group > 0:
			reason = fmt.Sprintf("其他业务分配 #%d", r.Group)
		case reason == "":
			reason = "节点原址"
		}
		types[reason] = true
		hosts[r.Host] = true
	}
	if len(types) == 0 {
		return "没有可见节点", ""
	}
	list := func(m map[string]bool) string {
		names := make([]string, 0, len(m))
		for k := range m {
			names = append(names, k)
		}
		sort.Strings(names)
		return strings.Join(names, "、")
	}
	return list(types), list(hosts)
}

// Every person appears once per allocation, even when nodes select multiple hosts.
func coverageRows(roster, effective map[int64]bool, byUser map[int64][]usersvc.EntryRoute, omitted map[int64]string) []EntryCoverage {
	counts := map[EntryCoverage]int{}
	for id, valid := range roster {
		if !valid || effective[id] {
			continue
		}
		reason, dest := routeReasons(byUser[id])
		if reason == "没有可见节点" && omitted[id] != "" {
			reason = omitted[id]
		}
		counts[EntryCoverage{Reason: reason, Destination: dest}]++
	}
	rows := make([]EntryCoverage, 0, len(counts))
	for k, n := range counts {
		k.Count = n
		rows = append(rows, k)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Reason != b.Reason {
			return a.Reason < b.Reason
		}
		return a.Destination < b.Destination
	})
	return rows
}

// Distinct roots for the exact same account and origin are ambiguous. The
// resolver stays deterministic, while the operator can review the overlap.
func entryOverlaps(st entryState) map[int64]int {
	type identity struct {
		user   int64
		origin string
	}
	first := map[identity]entryRelation{}
	disputed := map[int64]map[int64]bool{}
	for _, m := range st.Relations {
		if m.Origin == "*" || !st.Accounts[m.User] || !st.Groups[m.Group].Active {
			continue
		}
		k := identity{m.User, m.Origin}
		if prev, ok := first[k]; ok && prev.Root != m.Root {
			for _, g := range []int64{prev.Group, m.Group} {
				if disputed[g] == nil {
					disputed[g] = map[int64]bool{}
				}
				disputed[g][m.User] = true
			}
		} else {
			first[k] = m
		}
	}
	n := map[int64]int{}
	for id, u := range disputed {
		n[id] = len(u)
	}
	return n
}

// Limit inactivity suggestions to groups with a full observation window.
// An untouched roster is only a review suggestion, never a delete command.
func entryLastUse(ctx context.Context, tx *sql.Tx) (map[int64]int64, error) {
	rows, e := tx.QueryContext(ctx, `SELECT g.id,greatest(g.created_at,coalesce(d.at,0),coalesce(o.at,0),coalesce(r.at,0),obs.started_at)
 FROM v2_dispatch_investigation_group g CROSS JOIN v2_address_observation obs
 LEFT JOIN LATERAL (SELECT max(delivered_at) at FROM v2_dispatch_investigation_delivery_recent WHERE group_id=g.id) d ON true
 LEFT JOIN LATERAL (SELECT max(delivered_at) at FROM v2_entry_observation WHERE group_id=g.id) o ON true
 LEFT JOIN LATERAL (SELECT max(delivered_at) at FROM v2_dispatch_investigation_delivery WHERE group_id=g.id) r ON true
 WHERE g.active AND obs.id=1 AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_member m WHERE m.group_id=g.id) AND NOT EXISTS(SELECT 1 FROM v2_dispatch_global_member w WHERE w.group_id=g.id)`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	seen := map[int64]int64{}
	for rows.Next() {
		var g, at int64
		if e = rows.Scan(&g, &at); e != nil {
			return nil, e
		}
		seen[g] = at
	}
	return seen, rows.Err()
}

// A fixed address can equal a group's host. Attribute a user only when a
// node actually chose that fixed address, never from matching host text alone.
func describeFixedEntryUses(ctx context.Context, tx *sql.Tx, groups map[int64]*EntryAllocation, roster, effective map[int64]map[int64]bool, routes []usersvc.EntryRoute, only int64) error {
	byHost := map[string][]int64{}
	for id, g := range groups {
		if (only == 0 || only == id) && len(effective[id]) == 0 && len(roster[id]) > 0 {
			h := routeHealthHost(g.Host)
			if h != "" {
				byHost[h] = append(byHost[h], id)
			}
		}
	}
	if len(byHost) == 0 {
		return nil
	}
	type key struct{ group, address, user int64 }
	seen := map[key]bool{}
	counts := map[int64]map[int64]int{}
	for _, r := range routes {
		if r.Private || r.Group != 0 || r.Address <= 0 || r.Reason != "统一入口" {
			continue
		}
		for _, id := range byHost[routeHealthHost(r.Host)] {
			k := key{id, r.Address, r.User}
			if !roster[id][r.User] || seen[k] {
				continue
			}
			seen[k] = true
			if counts[r.Address] == nil {
				counts[r.Address] = map[int64]int{}
			}
			counts[r.Address][id]++
		}
	}
	if len(counts) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name FROM v2_node_address_group WHERE enabled=1 AND fixed_host<>'' ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var address int64
		var name string
		if err = rows.Scan(&address, &name); err != nil {
			return err
		}
		for group, n := range counts[address] {
			g := groups[group]
			g.Fixed = append(g.Fixed, EntryFixedUse{Address: address, Name: name, Count: n})
		}
	}
	return rows.Err()
}
