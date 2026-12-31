package admin

import (
	"context"
	"database/sql"
	"fmt"
	u "forest/go-api/internal/user"
	"sort"
	"time"
)

type EntryOwner struct {
	Group, Rule int64
	Name, Kind  string
	Enabled     bool
}
type EntryLink struct {
	Group, Root int64
	Kind        string
	Members     int
}
type EntryRollup struct {
	Origins             []u.AddressOrigin
	Host, Health        string
	Users, Direct, Port int
	Owners              []EntryOwner
	Links               []EntryLink
	Groups              []int64
}
type AddressIssue struct {
	Kind, Host, Label string
	Group, Rule       int64
	Count             int
}
type AddressOverview struct {
	Hosts         []*EntryRollup
	Issues        []AddressIssue
	At, Snapshot  int64
	Groups, Users int
}

// Use one repeatable-read snapshot. Count people once even when several groups
// resolve to the same endpoint. Unused configuration stays visible as well.
func (s *DBService) addressOverview(ctx context.Context) (AddressOverview, error) {
	var out AddressOverview
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	out.At, out.Snapshot = addressClock()
	groups, err := listAddressConfig(ctx, tx, nil)
	if err != nil {
		return out, err
	}
	hosts := map[string]*EntryRollup{}
	people := map[string]map[int64]bool{}
	all := map[int64]bool{}
	entry := func(h string) *EntryRollup {
		h = u.NormalizeDispatchHost(h)
		if hosts[h] == nil {
			hosts[h] = &EntryRollup{Host: h}
			people[h] = map[int64]bool{}
		}
		return hosts[h]
	}
	origins, err := u.AddressOrigins(ctx, tx)
	if err != nil {
		return out, err
	}
	for host, base := range origins {
		entry(host).Origins = base
	}
	reader := u.NewAddressReportReader(tx, out.At)
	for _, g := range groups {
		if g.FixedHost != "" {
			e := entry(g.FixedHost)
			e.Owners = append(e.Owners, EntryOwner{g.ID, 0, g.Name, "统一入口", g.Enabled == 1})
		}
		for _, r := range g.Rules {
			if r.Host == "" {
				continue
			}
			typ := "规则"
			if r.ArchivedAt > 0 {
				typ = "归档"
			} else if len(r.ExtraNodes) > 0 {
				typ = "额外节点规则的配置地址"
			}
			e := entry(r.Host)
			e.Owners = append(e.Owners, EntryOwner{g.ID, r.ID, g.Name, typ, g.Enabled == 1 && r.Enabled == 1})
		}
		if g.Enabled == 0 {
			continue
		}
		out.Groups++
		report, err := s.addressReportFor(ctx, tx, reader, g, -2, false, out.At, out.Snapshot)
		if err != nil {
			return out, err
		}
		for _, m := range report.All {
			if !m.Valid || m.Outside || len(m.Routes) == 0 {
				continue
			}
			all[m.ID] = true
			for _, route := range m.Routes {
				if route.Host == "" {
					continue
				}
				e := entry(route.Host)
				people[e.Host][m.ID] = people[e.Host][m.ID] || route.Source == "直接下发"
			}
		}
		for h, counts := range report.Hosts {
			e := entry(h)
			e.Groups = append(e.Groups, g.ID)
			if label := report.Health[h]; label != "正常" {
				out.Issues = append(out.Issues, AddressIssue{label, h, g.Name, g.ID, 0, counts.Total})
			}
		}
		if report.Hidden > 0 {
			out.Issues = append(out.Issues, AddressIssue{"无可见节点", "", g.Name, g.ID, 0, report.Hidden})
		}
		// Membership and fixed-address groups do not require a rule for
		// each subscriber. Normal node defaults remain visible as sources.
		ruleBased := !report.PathMode && g.FixedHost == "" && report.Scope == nil && len(report.Rules) > 0
		if ruleBased && report.Unmatched > 0 {
			out.Issues = append(out.Issues, AddressIssue{"未命中", "", g.Name, g.ID, 0, report.Unmatched})
		}
		for _, rule := range g.Rules {
			st := report.Rules[rule.ID]
			if st == nil {
				continue
			}
			label := fmt.Sprintf("%s · #%d", g.Name, rule.ID)
			add := func(kind string, n int) {
				out.Issues = append(out.Issues, AddressIssue{kind, rule.Host, label, g.ID, rule.ID, n})
			}
			if ruleBased && st.Valid > 0 && st.Direct == 0 && st.Sources["额外节点"] == 0 && st.Sources["无可见节点"] == 0 {
				add("全部覆盖", st.Valid)
			}
			if len(st.Overlap) > 0 {
				n := 0
				for _, c := range report.Conflicts {
					if c.Rule == rule.ID {
						n += c.Valid
					}
				}
				add("优先级重叠", n)
			}
			if len(st.Dependencies) > 0 || len(report.RuleRecovery[rule.ID]) > 0 {
				add("恢复依赖", st.Valid)
			}
			if report.Usage[rule.ID].Eligible {
				add("可审查归档", st.Valid)
			}
		}
	}
	out.Users = len(all)
	excluded, err := u.AddressExclusions(ctx, tx)
	if err != nil {
		return out, err
	}
	ids, err := tx.QueryContext(ctx, "SELECT id FROM v2_user")
	if err != nil {
		return out, err
	}
	hidden := []int64{}
	for ids.Next() {
		var uid int64
		if err = ids.Scan(&uid); err != nil {
			ids.Close()
			return out, err
		}
		if excluded(uid) {
			hidden = append(hidden, uid)
		}
	}
	ids.Close()
	if err = ids.Err(); err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, `WITH visible AS MATERIALIZED (
 SELECT id FROM v2_user WHERE id NOT IN (SELECT unnest($1::bigint[]))
 ),members AS (
 SELECT m.group_id,m.user_id,m.origin_host FROM v2_dispatch_investigation_member m JOIN visible v ON v.id=m.user_id
 ), global_counts AS (
 SELECT w.group_id,count(DISTINCT w.user_id) n FROM v2_dispatch_global_member w JOIN visible v ON v.id=w.user_id GROUP BY w.group_id
 )
 SELECT g.id,g.root_id,COALESCE(NULLIF(g.temporary_host,''),g.host),g.ordinary_host,g.route_scope,
 COALESCE(m.origin_host,''),GROUPING(m.origin_host)=1,count(distinct m.user_id), COALESCE(max(w.n),0)
 FROM v2_dispatch_investigation_group g LEFT JOIN members m ON m.group_id=g.id LEFT JOIN global_counts w ON w.group_id=g.id
 WHERE g.active GROUP BY g.id,g.root_id,g.host,g.temporary_host,g.ordinary_host,g.route_scope,GROUPING SETS ((m.origin_host),()) ORDER BY g.id, m.origin_host`, hidden)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var group, root int64
		var current, ordinary, scope, origin string
		var n, global int
		var total bool
		if err := rows.Scan(&group, &root, &current, &ordinary, &scope, &origin, &total, &n, &global); err != nil {
			rows.Close()
			return out, err
		}
		add := func(h, kind string, count int) {
			if h != "" && h != "*" {
				e := entry(h)
				e.Links = append(e.Links, EntryLink{group, root, kind, count})
			}
		}
		if total {
			if scope == "global" {
				add(current, "全站", global)
			} else {
				add(current, "业务", n)
				add(ordinary, "普通节点", n)
			}
		} else if scope != "global" {
			add(origin, "原入口", n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	var entries []u.DispatchEntry
	for h := range hosts {
		entries = append(entries, u.DispatchEntry{Host: h})
	}
	ms, err := s.readDispatchMonitorsAt(ctx, tx, entries, true, out.At)
	if err != nil {
		return out, err
	}
	for _, m := range ms {
		e := hosts[m.Host]
		e.Health = monitorLabel(m)
		if m.ID > 0 {
			e.Port = int(m.CheckPort)
		}
		e.Users = len(people[m.Host])
		for _, direct := range people[m.Host] {
			if direct {
				e.Direct++
			}
		}
		out.Hosts = append(out.Hosts, e)
	}
	sort.Slice(out.Hosts, func(i, j int) bool {
		a, b := out.Hosts[i], out.Hosts[j]
		if a.Users != b.Users {
			return a.Users > b.Users
		}
		return a.Host < b.Host
	})
	severity := map[string]int{"异常": 0, "局部异常": 1, "无可见节点": 1, "已删除": 2, "未监控": 3, "数据不足": 4, "未命中": 5, "优先级重叠": 6, "恢复依赖": 7, "全部覆盖": 8, "可审查归档": 9}
	sort.Slice(out.Issues, func(i, j int) bool {
		a, b := out.Issues[i], out.Issues[j]
		if a.Kind != b.Kind {
			return severity[a.Kind] < severity[b.Kind]
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Label+a.Host < b.Label+b.Host
	})
	return out, nil
}
