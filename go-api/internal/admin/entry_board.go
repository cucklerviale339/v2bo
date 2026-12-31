package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	usersvc "forest/go-api/internal/user"
)

type EntryFixedUse struct {
	Address int64
	Name    string
	Count   int
}
type EntryNodeUse struct {
	Node  string
	Count int
}
type EntryAllocation struct {
	Feedback                                                        bool            `json:",omitempty"`
	Nodes                                                           []EntryNodeUse  `json:",omitempty"`
	Removable                                                       bool            `json:",omitempty"`
	RemovalBlock                                                    string          `json:",omitempty"`
	Empty                                                           bool            `json:",omitempty"`
	DeleteBlock                                                     string          `json:",omitempty"`
	Fixed                                                           []EntryFixedUse `json:",omitempty"`
	Usual, Temporary, OriginalHealth, HealthDetail                  string
	ReadyToReturn, Dormant                                          bool
	Protected                                                       bool `json:",omitempty"`
	Conflict                                                        int
	Coverage                                                        []EntryCoverage
	ID, Root, Port, ReviewAt, Event                                 int64
	Host, Name, Scope, Role, Policy, Health, Original, Reason, Note string
	Roster, Effective, Current, Hidden, Inactive, Covered           int
	Roots                                                           map[int64]int
	Ordinary, Maintained, Due, Related                              bool
}
type EntryIssue struct {
	Group, Event int64
	Host, Reason string
	Count        int
}
type EntryEvent struct {
	Parent                              int64
	Temporary                           bool
	ID, Group, Root, At, Marked, Closed int64
	Kind, Host                          string
	Complete                            bool
}
type EntryCheck struct {
	Differences map[string]int
	Legacy      bool
	EntryResult
	Expected, Match, Responded, Partial, Waiting, Drift, Superseded int
	Health                                                          string
}
type EntryOriginCount struct {
	Members, Groups int
}

// Count people, not assignments. A member can reach two groups through
// different nodes, and their source can differ from either group's root.
func entryOriginCounts(st entryState, address int64) map[int64]EntryOriginCount {
	type person struct{ root, user int64 }
	sources, groups := map[person]bool{}, map[person]bool{}
	out := map[int64]EntryOriginCount{}
	for _, r := range st.Routes {
		g, ok := st.Groups[r.Group]
		if !ok || address > 0 && r.Address != address || st.Accounts != nil && !st.Accounts[r.User] {
			continue
		}
		if k := (person{r.Root, r.User}); k.root > 0 && r.Origin != "*" && !sources[k] {
			sources[k] = true
			c := out[k.root]
			c.Members++
			out[k.root] = c
		}
		if k := (person{g.Root, r.User}); k.root > 0 && !groups[k] {
			groups[k] = true
			c := out[k.root]
			c.Groups++
			out[k.root] = c
		}
	}
	return out
}

type EntryBoard struct {
	Unknown, Temporary, Zero int
	Origins                  map[int64]EntryOriginCount
	At, Snapshot             int64
	Write                    bool
	Groups                   []EntryAllocation
	Issues                   []EntryIssue
	Events                   []EntryEvent
	Changes                  []EntryCheck
	Pool                     []DispatchPoolSave
	More                     bool
}

func (s *DBService) EntryBoard(ctx context.Context, address, group, before int64) (EntryBoard, error) {
	b := EntryBoard{Write: entryOperationsAllowed(), Groups: []EntryAllocation{}, Issues: []EntryIssue{}, Changes: []EntryCheck{}, Events: []EntryEvent{}, Pool: []DispatchPoolSave{}}
	if address < 0 || group < 0 || before < 0 {
		return b, splitEditInvalid("范围无效")
	}
	if err := s.ensureInvestigation(ctx); err != nil {
		return b, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return b, err
	}
	defer tx.Rollback()
	b.At, b.Snapshot = addressClock()
	if ctx.Value(entryEventsOnly{}) == true {
		if group != 0 {
			return b, splitEditInvalid("事件检索范围无效")
		}
		if err = loadEntryEvents(ctx, tx, before, &b); err != nil {
			return b, err
		}
		return b, tx.Commit()
	}
	var detail int64
	if ctx.Value(entryDetailOnly{}) == true {
		if group <= 0 {
			return b, splitEditInvalid("请选择要查看的分配")
		}
		routed, err := routeLifecycleActive(ctx, tx)
		if err != nil {
			return b, err
		}
		if !routed {
			detail = group
		}
	}
	st, err := readEntryState(ctx, tx, b.At, detail)
	if err != nil {
		return b, err
	}
	// Keep private assignments in the write-side checks, but do not turn
	// them into visible recipients, failed deliveries, or empty rosters.
	excluded, err := usersvc.AddressExclusions(ctx, tx)
	if err != nil {
		return b, err
	}
	visible := st
	visible.Accounts = make(map[int64]bool, len(st.Accounts))
	for uid, valid := range st.Accounts {
		if !excluded(uid) {
			visible.Accounts[uid] = valid
		}
	}
	if group == 0 {
		b.Origins = entryOriginCounts(visible, address)
	}
	groups := map[int64]*EntryAllocation{}
	hosts := map[string]bool{}
	roster := map[int64]map[int64]bool{}
	byUser := map[int64][]usersvc.EntryRoute{}
	overlaps := entryOverlaps(visible)
	current := map[int64]map[int64]bool{}
	effective := map[int64]map[int64]bool{}
	standalone := map[int64]map[string]map[int64]bool{}
	source := map[int64]map[int64]map[int64]bool{}
	for id, g := range st.Groups {
		host := g.Host
		if g.Ordinary != "" {
			host = g.Ordinary
		}
		hosts[host] = true
		if detail != 0 && id != detail {
			continue
		}
		groups[id] = &EntryAllocation{ID: id, Root: g.Root, Port: g.Port, Host: host, Name: g.Name, Scope: g.Scope, Role: g.Role, Policy: g.Policy, Ordinary: g.Ordinary != "", Roots: map[int64]int{}}
		groups[id].Feedback = feedbackAllocation(g)
		roster[id] = map[int64]bool{}
		current[id] = map[int64]bool{}
		effective[id] = map[int64]bool{}
		source[id] = map[int64]map[int64]bool{}
	}
	for _, m := range st.Relations {
		if valid, exists := st.Accounts[m.User]; exists && roster[m.Group] != nil {
			if _, ok := visible.Accounts[m.User]; !ok {
				groups[m.Group].Protected = true
				continue
			}
			roster[m.Group][m.User] = valid
		}
	}
	for _, r := range visible.Routes {
		if _, ok := visible.Accounts[r.User]; !ok {
			continue
		}
		if groups[r.Group] == nil {
			continue
		}
		effective[r.Group][r.User] = true
		if r.Address == 0 && r.Node != "" && r.Origin != "*" {
			if standalone[r.Group] == nil {
				standalone[r.Group] = map[string]map[int64]bool{}
			}
			if standalone[r.Group][r.Node] == nil {
				standalone[r.Group][r.Node] = map[int64]bool{}
			}
			standalone[r.Group][r.Node][r.User] = true
		}
		if address == 0 || r.Address == address {
			current[r.Group][r.User] = true
			if source[r.Group][r.Root] == nil {
				source[r.Group][r.Root] = map[int64]bool{}
			}
			source[r.Group][r.Root][r.User] = true
		}
	}
	empty, err := emptyEntryReview(ctx, tx, st, group)
	if err != nil {
		return b, err
	}
	for id, reason := range empty {
		if g := groups[id]; g != nil {
			g.Empty = true
			g.DeleteBlock = reason
		}
	}
	unused, err := entryDeletionReview(ctx, tx, st, group, true)
	if err != nil {
		return b, err
	}
	if _, _, err = reviewDownloadable(ctx, tx, st, unused, b.At); err != nil {
		return b, err
	}
	for id, g := range groups {
		if reason, ok := unused[id]; ok {
			g.Removable, g.RemovalBlock = reason == "", reason
		} else if len(effective[id]) == 0 && (group == 0 || group == id) {
			g.RemovalBlock = "仍有实际下发，不能删除"
		}
	}
	if err = describeFixedEntryUses(ctx, tx, groups, roster, effective, st.Routes, group); err != nil {
		return b, err
	}
	// Only covered members need complete alternate route summaries. Avoid
	// copying every node on the site into a second per-account index.
	needRoutes := map[int64]bool{}
	for gid, rosterRows := range roster {
		if group != 0 && gid != group {
			continue
		}
		for uid, valid := range rosterRows {
			if valid && !effective[gid][uid] {
				needRoutes[uid] = true
			}
		}
	}
	for _, r := range st.Routes {
		if needRoutes[r.User] {
			byUser[r.User] = append(byUser[r.User], r)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT g.id,g.reason,COALESCE(h.host,''),g.host,g.temporary_host,COALESCE(h.source_event,0),COALESCE(h.review_at,0),COALESCE(h.note,'')
 FROM v2_dispatch_investigation_group g LEFT JOIN v2_entry_maintenance h ON h.group_id=g.id WHERE g.active ORDER BY g.id`)
	if err != nil {
		return b, err
	}
	for rows.Next() {
		var id int64
		var v EntryAllocation
		if err = rows.Scan(&id, &v.Reason, &v.Original, &v.Usual, &v.Temporary, &v.Event, &v.ReviewAt, &v.Note); err != nil {
			rows.Close()
			return b, err
		}
		if g := groups[id]; g != nil {
			g.Reason, g.Original, g.Event, g.ReviewAt, g.Note = v.Reason, v.Original, v.Event, v.ReviewAt, v.Note
			g.Usual, g.Temporary = v.Usual, v.Temporary
			if v.Event == 0 && v.Original != "" && v.Original != g.Host {
				g.Usual, g.Temporary = v.Original, g.Host
			}
			if g.Ordinary {
				g.Usual = g.Host
			}
			g.Maintained = v.ReviewAt > 0
			g.Due = g.Maintained && g.ReviewAt <= time.Now().Unix()
			g.Related = strings.HasPrefix(g.Reason, "疑似共同故障")
			if v.Original != "" {
				hosts[v.Original] = true
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return b, err
	}
	entries := make([]usersvc.DispatchEntry, 0, len(hosts))
	for host := range hosts {
		entries = append(entries, usersvc.DispatchEntry{Host: host})
	}
	monitors, err := s.readDispatchMonitorsAt(ctx, tx, entries, true, b.At)
	if err != nil {
		return b, err
	}
	labels := map[string]string{}
	details := map[string]string{}
	for _, m := range monitors {
		labels[m.Host] = monitorLabel(m)
		details[m.Host] = entryHealthDetail(m)
	}
	lastUse, err := entryLastUse(ctx, tx)
	if err != nil {
		return b, err
	}
	unknown, temporary := map[int64]bool{}, map[int64]bool{}
	for id, g := range groups {
		g.Roster = len(roster[id])
		g.Effective = len(effective[id])
		for _, node := range sortedRouteKeys(standalone[id]) {
			g.Nodes = append(g.Nodes, EntryNodeUse{node, len(standalone[id][node])})
		}
		g.Current = len(current[id])
		g.Health = entryHealth(labels[g.Host])
		g.HealthDetail = details[g.Host]
		g.Conflict = overlaps[id]
		if g.Effective == 0 {
			b.Zero++
		}
		if entryUnknown(g.Health) {
			for user := range effective[id] {
				unknown[user] = true
			}
		}
		g.Dormant = g.Empty && g.DeleteBlock == "" && !g.Maintained && lastUse[id] > 0 && b.At-lastUse[id] >= 30*86400
		if g.Original != "" {
			g.OriginalHealth = entryHealth(labels[g.Original])
		}
		if g.Temporary != "" {
			for user := range effective[id] {
				temporary[user] = true
			}
			if g.OriginalHealth == "正常" && g.Event == 0 {
				var raw []byte
				var since int64
				if err = tx.QueryRowContext(ctx, `SELECT original,started_at FROM v2_entry_maintenance WHERE group_id=$1`, id).Scan(&raw, &since); err != nil {
					return b, err
				}
				var original entryTrace
				if err = json.Unmarshal(raw, &original); err != nil {
					return b, err
				}
				reason, e := s.entryHealthy(ctx, tx, original.Group, since)
				if e != nil {
					return b, e
				}
				g.ReadyToReturn = reason == ""
			}
		}
		for k, v := range source[id] {
			g.Roots[k] = len(v)
		}
		g.Hidden = g.Roster - g.Effective
		for uid, valid := range roster[id] {
			if effective[id][uid] {
				continue
			}
			if valid {
				g.Covered++
			} else {
				g.Inactive++
			}
		}
		if group == 0 || id == group {
			if g.Covered > 0 {
				g.Coverage = coverageRows(roster[id], effective[id], byUser, st.Omitted)
			}
			b.Groups = append(b.Groups, *g)
		}
	}
	b.Unknown, b.Temporary = len(unknown), len(temporary)
	sort.Slice(b.Groups, func(i, j int) bool {
		x, y := b.Groups[i], b.Groups[j]
		if x.Current != y.Current {
			return x.Current > y.Current
		}
		if x.Effective != y.Effective {
			return x.Effective > y.Effective
		}
		return x.ID < y.ID
	})
	for _, g := range b.Groups {
		reason := ""
		switch {
		case g.ReadyToReturn:
			reason = "常用入口已连续正常，待核对回切"
		case g.Due:
			reason = "维护到期，待复核"
		case g.Maintained:
			reason = "正在维护"
		case g.Related:
			reason = "疑似共同故障"
		case g.Health == "异常" || g.Health == "局部异常":
			reason = g.Health
		case strings.HasPrefix(g.Reason, "等待 ") && strings.Contains(g.Reason, "备用 IP") || strings.Contains(g.Reason, "未修改") || strings.Contains(g.Reason, "备用") && strings.Contains(g.Reason, "不足") || strings.Contains(g.Reason, "超时"):
			reason = g.Reason
		}
		if g.Conflict > 0 {
			b.Issues = append(b.Issues, EntryIssue{g.ID, g.Event, g.Host, "同一成员的同一来源存在多个归属", g.Conflict})
		}
		// An unused allocation is a roster state, not an outage. Keep it
		// available under the zero-delivery filter without masking real alerts.
		if g.Effective > 0 && entryUnknown(g.Health) && !g.Maintained {
			label := g.HealthDetail
			if label == "" {
				label = g.Health
			}
			b.Issues = append(b.Issues, EntryIssue{g.ID, g.Event, g.Host, "健康未知 · " + label, g.Effective})
		}
		if g.Maintained && g.Health != "正常" {
			reason += " · 当前入口" + g.Health
		}
		if reason != "" && (g.Effective > 0 || g.Maintained || g.Related) {
			b.Issues = append(b.Issues, EntryIssue{g.ID, g.Event, g.Host, reason, g.Effective})
		}
	}
	if group > 0 {
		if g := groups[group]; g != nil && g.Port > 0 && !g.Ordinary && !g.Maintained {
			refs, e := dispatchPoolReferences(ctx, tx)
			if e != nil {
				return b, e
			}
			b.Pool, e = s.entryPool(ctx, tx, refs, st.Groups[g.ID], 0)
			if e != nil {
				return b, e
			}
		}
	} else {
		if err = loadEntryEvents(ctx, tx, before, &b); err != nil {
			return b, err
		}
	}
	b.Changes, err = entryRecentChecks(ctx, tx, group, st, labels)
	if err != nil {
		return b, err
	}
	for _, v := range b.Changes {
		if v.Drift > 0 {
			b.Issues = append(b.Issues, EntryIssue{v.Destination, 0, v.To, fmt.Sprintf("变更 #%d 与当前下发有偏差", v.ID), v.Drift})
		}
		if !v.Legacy && v.Waiting+v.Partial > 0 && time.Now().Unix()-v.At >= 86400 {
			b.Issues = append(b.Issues, EntryIssue{v.Destination, 0, v.To, fmt.Sprintf("变更 #%d 已过 24 小时，仍缺写出证据", v.ID), v.Waiting + v.Partial})
		}
	}
	sort.SliceStable(b.Issues, func(i, j int) bool { return b.Issues[i].Count > b.Issues[j].Count })
	return b, tx.Commit()
}

// Active expectations are indexed by user and node. Read all still-active
// obligations plus recent audit operations, including those without any routes.
// Never let an unrelated, newer operation hide an unresolved discrepancy.
func entryRecentChecks(ctx context.Context, tx *sql.Tx, group int64, st entryState, labels map[string]string) ([]EntryCheck, error) {
	rows, err := tx.QueryContext(ctx, `WITH recent AS (
 SELECT id FROM v2_entry_change WHERE $1::bigint=0 OR group_id=$1 OR (summary->>'Destination')::bigint=$1
 OR (command='deleteUnused' AND summary->'Removal'->'Groups' @> jsonb_build_array($1::bigint)) ORDER BY id DESC LIMIT 12
)
SELECT c.id,c.summary,COALESCE(c.summary->>'Tracked','')='' AND jsonb_typeof(c.detail->'Expected')='array'
FROM v2_entry_change c WHERE (c.id IN (SELECT id FROM recent)
 OR ( ($1::bigint=0 OR c.group_id=$1 OR (c.summary->>'Destination')::bigint=$1)
 AND EXISTS(SELECT 1 FROM v2_entry_expected x WHERE x.change_id=c.id))) ORDER BY c.id DESC`, group)
	if err != nil {
		return nil, err
	}
	var ids []int64
	legacyChecks := map[int64]bool{}
	out := []EntryCheck{}
	type evidence struct {
		nodes, written int
		match          bool
		reason         string
	}
	all := map[int64]map[int64]evidence{}
	for rows.Next() {
		var c EntryCheck
		var id int64
		var raw []byte
		var legacy sql.NullBool
		if err = rows.Scan(&id, &raw, &legacy); err != nil {
			rows.Close()
			return nil, err
		}
		if err = json.Unmarshal(raw, &c.EntryResult); err != nil {
			rows.Close()
			return nil, err
		}
		c.ID = id
		if legacy.Bool {
			c.Tracked = c.Selected
			legacyChecks[id] = true
			c.Legacy = true
		}
		c.Differences = map[string]int{}
		c.Health = labels[c.To]
		all[id] = map[int64]evidence{}
		ids = append(ids, id)
		out = append(out, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(ids) == 0 {
		return out, err
	}
	type key struct {
		user int64
		node string
	}
	live := make(map[key]usersvc.EntryRoute, len(st.Routes))
	for _, r := range st.Routes {
		live[key{r.User, r.Node}] = r
	}
	rows, err = tx.QueryContext(ctx, `SELECT x.change_id,x.route,coalesce(o.delivered_at,0)
 FROM v2_entry_expected x LEFT JOIN v2_entry_observation o ON o.user_id=x.user_id AND o.node=x.node
 AND (o.group_id,o.generation,o.root_id,o.origin_host,o.address_id,o.host,o.ordinary_revision,o.relation_version)=
 ((x.route->>'Group')::bigint,(x.route->>'Round')::bigint,(x.route->>'Root')::bigint,x.route->>'Origin',
 (x.route->>'Address')::bigint,x.route->>'Host',(x.route->>'Ordinary')::bigint,COALESCE((x.route->>'Version')::bigint,0))
 WHERE x.change_id=ANY($1::bigint[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	at := map[int64]int64{}
	for _, c := range out {
		at[c.ID] = c.At
	}
	for rows.Next() {
		var id, written int64
		var raw []byte
		if err = rows.Scan(&id, &raw, &written); err != nil {
			return nil, err
		}
		var r usersvc.EntryRoute
		if err = json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		current, ok := live[key{r.User, r.Node}]
		// V5 had no relationship stamps in its JSON. Never infer a receipt
		// from the legacy group counters, even if the current route matches.
		if legacyChecks[id] {
			current.Version = 0
		}
		m := all[id][r.User]
		m.match = (m.nodes == 0 || m.match) && ok && current == r
		if !m.match && m.reason == "" {
			switch {
			case !st.Accounts[r.User]:
				m.reason = "订阅无效或账号已退出"
			case !ok:
				m.reason = "节点已移除或不再可见"
			case current.Host != r.Host:
				m.reason = "最终入口变化"
			case current.Address != r.Address || current.Group != r.Group || current.Origin != r.Origin || current.Root != r.Root:
				m.reason = "分配或来源变化"
			default:
				m.reason = "成员版本或观察轮次变化"
			}
		}
		m.nodes++
		if written > 0 && written >= at[id] && !legacyChecks[id] {
			m.written++
		}
		all[id][r.User] = m
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		c := &out[i]
		c.Expected = len(all[c.ID])
		c.Superseded = max(0, c.Tracked-c.Expected)
		for _, e := range all[c.ID] {
			if !e.match {
				c.Drift++
				c.Differences[e.reason]++
				continue
			}
			c.Match++
			switch {
			case e.nodes == e.written:
				c.Responded++
			case e.written > 0:
				c.Partial++
			default:
				c.Waiting++
			}
		}
	}
	return out, nil
}

func loadEntryEvents(ctx context.Context, tx *sql.Tx, before int64, b *EntryBoard) error {
	needle, number, day, e := entrySearch(ctx)
	if e != nil {
		return e
	}
	rows, err := tx.QueryContext(ctx, `SELECT e.id,e.group_id,e.root_id,e.created_at,e.kind,COALESCE(i.host,e.payload->'before'->>'host',''),
   i.event_id IS NOT NULL,COALESCE(i.marked_at,0),COALESCE(i.closed_at,0),COALESCE(i.parent_event,0),COALESCE(i.automatic_hold,false)
   FROM v2_dispatch_investigation_event e LEFT JOIN v2_entry_incident i ON i.event_id=e.id
   WHERE e.kind IN('filtered','bisected','no_pulls','recovered','observation_repaired','whitelist_failed_over','whitelist_bisected')
   AND ($1::bigint=0 OR e.id<$1)
   AND ($2::text='' OR strpos(lower(COALESCE(i.host,e.payload->'before'->>'host','')),$2)>0)
   AND ($3::bigint=0 OR $3 IN(e.id,e.group_id,e.root_id))
   AND ($4::bigint=0 OR (e.created_at>=$4 AND e.created_at<$4+86400))
   ORDER BY e.id DESC LIMIT 31`, before, needle, number, day)
	if err != nil {
		return err
	}
	for rows.Next() {
		var v EntryEvent
		if err = rows.Scan(&v.ID, &v.Group, &v.Root, &v.At, &v.Kind, &v.Host, &v.Complete, &v.Marked, &v.Closed, &v.Parent, &v.Temporary); err != nil {
			rows.Close()
			return err
		}
		if len(b.Events) < 30 {
			b.Events = append(b.Events, v)
		} else {
			b.More = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	return nil
}
