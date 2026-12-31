package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"forest/go-api/internal/platform/postgres"
	usersvc "forest/go-api/internal/user"
	"sort"
	"time"
)

type entryIncident struct {
	Parent                      int64
	Automatic                   bool
	ID, Created, Marked, Closed int64
	Trace                       entryTrace
	Restored                    []entryRelation
}

func captureEntryIncident(ctx context.Context, tx *sql.Tx, g InvestigationGroup, ids []int64, first int64) (entryTrace, error) {
	t := entryTrace{Failure: first, RouteKeys: map[string][]string{}}
	entries, err := entryGroups(ctx, tx, []int64{g.ID})
	if err != nil {
		return t, err
	}
	t.Group = entries[g.ID]
	t.Ownership, err = entryOwnership(ctx, tx, g.Host)
	if err != nil {
		return t, err
	}
	rel, err := entryRelations(ctx, tx, []int64{g.ID})
	if err != nil {
		return t, err
	}
	users := map[int64]bool{}
	for _, id := range ids {
		users[id] = true
	}
	for _, m := range rel {
		if users[m.User] {
			t.Relations = append(t.Relations, m)
		}
	}
	if len(entryIDs(t.Relations)) != len(users) {
		return t, splitEditInvalid("故障前的精确关系不完整")
	}
	if editableFeedbackRoster(g) {
		t.FeedbackResidual = feedbackResidual(rel, t.Relations)
	}
	now, _ := addressClock()
	routes, err := usersvc.EntryRoutes(ctx, tx, now)
	if err != nil {
		return t, err
	}
	for _, r := range routes {
		if r.Group == g.ID && users[r.User] {
			k := entryDigest(entryRouteKey(r))
			t.RouteKeys[k] = append(t.RouteKeys[k], entryNode(r))
		}
	}
	return t, nil
}

func recordEntryIncident(ctx context.Context, tx *sql.Tx, t entryTrace, parts []investigationPartition, now int64) error {
	expected := map[int64]int64{}
	var ids []int64
	for _, part := range parts {
		ids = append(ids, part.GroupID)
		for _, id := range part.IDs {
			expected[id] = part.GroupID
		}
	}
	groups, err := entryGroups(ctx, tx, ids)
	if err != nil {
		return err
	}
	for _, g := range groups {
		t.Destinations = append(t.Destinations, g)
	}
	sort.Slice(t.Destinations, func(i, j int) bool { return t.Destinations[i].ID < t.Destinations[j].ID })
	current, err := entryRelations(ctx, tx, ids)
	if err != nil {
		return err
	}
	m := map[entryKey]entryRelation{}
	for _, r := range current {
		m[r.entryKey] = r
	}
	for _, r := range t.Relations {
		next, ok := m[r.entryKey]
		if !ok || next.Group != expected[r.User] {
			return splitEditInvalid("未能核对故障后归属，已回滚")
		}
		t.After = append(t.After, next)
	}
	// The audit insert and its private snapshot share a connection and savepoint.
	_, err = tx.ExecContext(ctx, `INSERT INTO v2_entry_incident(event_id,group_id,host,monitor_id,created_at,snapshot)
 VALUES(currval(pg_get_serial_sequence('v2_dispatch_investigation_event','id')),$1,$2,$3,$4,$5)`, t.Group.ID, t.Group.Host, t.Group.Monitor, now, entryJSON(t))
	return err
}

func readEntryIncident(ctx context.Context, tx *sql.Tx, event, group int64) (entryIncident, error) {
	var v entryIncident
	var raw, restored []byte
	err := tx.QueryRowContext(ctx, `SELECT i.event_id,i.created_at,i.marked_at,i.closed_at,i.snapshot,i.restored,i.parent_event,i.automatic_hold
 FROM v2_entry_incident i JOIN v2_dispatch_investigation_event e ON e.id=i.event_id AND e.group_id=i.group_id
 WHERE i.event_id=$1 AND i.group_id=$2`, event, group).Scan(&v.ID, &v.Created, &v.Marked, &v.Closed, &raw, &restored, &v.Parent, &v.Automatic)
	if err != nil {
		return v, err
	}
	if err = json.Unmarshal(raw, &v.Trace); err != nil {
		return v, err
	}
	return v, json.Unmarshal(restored, &v.Restored)
}

func (s *DBService) planEntryIncident(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	c, st := p.cmd, p.state
	if c.Event <= 0 || c.Pool != 0 || c.Root != 0 || c.Address != 0 || c.Hours != 0 || c.Partial && c.Action != "restore" {
		return p.block("请按单次故障事件核对")
	}
	inc, err := readEntryIncident(ctx, tx, c.Event, c.Group)
	if err == sql.ErrNoRows {
		return p.block("此事件缺少故障前后的精确成员关系，待核实，不能自动恢复")
	}
	if err != nil {
		return err
	}
	t := inc.Trace
	if inc.Closed != 0 {
		return p.block("此事件已经处理完毕")
	}
	if len(t.Relations) == 0 || len(t.Relations) != len(t.After) || len(t.Destinations) == 0 || t.Group.ID != c.Group {
		return p.block("事件记录不完整，待核实")
	}
	if inc.Parent != 0 {
		return p.block("该事件已纳入更早的故障复核，请从主事件处理")
	}
	if inc.Automatic {
		return p.block("当前为整组临时切换，请从分配详情回切或保留现址")
	}
	t, p.chain, err = followEntryChain(ctx, tx, inc, c.Chain)
	if err != nil {
		return err
	}
	for _, link := range p.chain {
		p.Linked = append(p.Linked, link.Event)
	}
	p.incident, p.group, p.original = inc, t.Group, t
	p.version = entryDigest([]any{inc, p.chain})
	p.Roster = len(entryIDs(t.Relations))
	p.To = t.Group.Host
	p.Destination = t.Group.ID
	if c.Action == "dismiss" {
		if inc.Marked == 0 || c.Note == "" {
			return p.block("请填写结束复核的原因")
		}
		return nil
	}
	if c.Action == "mark" && (inc.Marked != 0 || c.Note == "") {
		return p.block("请核对标记状态并填写服务器故障原因")
	}
	if c.Action == "restore" && inc.Marked == 0 {
		return p.block("请先标记服务器故障，暂停相关分配的自动处理")
	}
	dests := map[int64]entryGroup{}
	for _, g := range t.Destinations {
		dests[g.ID] = g
		current, ok := st.Groups[g.ID]
		if !ok || current.Host != g.Host || current.Monitor != g.Monitor || current.Ordinary != g.Ordinary || current.Scope != g.Scope {
			continue
		}
		var event int64
		e := tx.QueryRowContext(ctx, `SELECT source_event FROM v2_entry_maintenance WHERE group_id=$1`, g.ID).Scan(&event)
		if e != nil && e != sql.ErrNoRows {
			return e
		}
		if e == nil && event != inc.ID {
			return p.block("关联分配已在其他维护或故障处理中")
		}
		if inc.Marked > 0 && e != nil {
			return p.block("关联维护记录已经变化，请复核")
		}
		p.touched = append(p.touched, g.ID)
	}
	if c.Action == "mark" {
		if len(p.touched) == 0 {
			return p.block("原分支已再次变更，请先从后续事件逐轮核对")
		}
		for _, id := range p.touched {
			if id != c.Group && st.Groups[id].Parent != c.Group {
				owned := map[entryKey]bool{}
				for _, r := range t.After {
					if r.Group == id {
						owned[r.entryKey] = true
					}
				}
				for _, r := range st.groupRows(id) {
					if !owned[r.entryKey] {
						p.Reasons["共享接收组将暂停自动处理，原有成员保留"]++
						break
					}
				}
			}
		}
		p.Selected = p.Roster
		p.Relationships = len(t.After)
		p.ReviewAt = p.At + 86400
		return nil
	}
	// A partial restore can only add to the same isolated destination. Previously
	// restored rows and unrelated rows in a shared receiver must remain untouched.
	for _, r := range inc.Restored {
		p.Destination = r.Group
	}
	already := map[entryKey]bool{}
	for _, r := range inc.Restored {
		if st.ByKey[r.entryKey] != r {
			return p.block("已恢复的成员又发生变化，请单独核实")
		}
		already[r.entryKey] = true
	}
	if len(inc.Restored) > 0 {
		dest, exists := st.Groups[p.Destination]
		if !exists || dest.Host != t.Group.Host || dest.Monitor != t.Group.Monitor || dest.Scope != t.Group.Scope || dest.Ordinary != "" || dest.Role != t.Group.Role || dest.Policy != t.Group.Policy || dest.Manual != t.Group.Manual || dest.Kind != t.Group.Kind || dest.Root != t.Group.Root {
			return p.block("已恢复的分配又发生变化，请复核")
		}
		if len(st.groupRows(p.Destination)) != len(already) {
			return p.block("已恢复的分配有其他成员加入，请复核")
		}
		var held bool
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_entry_maintenance WHERE group_id=$1 AND source_event=$2)`, p.Destination, c.Event).Scan(&held); e != nil {
			return e
		}
		if !held {
			return p.block("已恢复分配的维护状态已变化，请复核")
		}
	}
	sourceInPlace := false
	for _, d := range t.Destinations {
		if d.ID == t.Group.ID {
			sourceInPlace = true
		}
	}
	if sourceInPlace {
		if _, ok := st.Groups[t.Group.ID]; !ok {
			return p.block("整组切换后又发生细分，请先处理后续事件")
		}
		if !sourceMatchesIncident(st.groupRows(t.Group.ID), t) {
			return p.block("整组切换后名单变化，不能覆盖后加入的成员")
		}
	} else if len(inc.Restored) == 0 {
		if _, active := st.Groups[t.Group.ID]; active {
			return p.block("原组已重新启用，需复核其归属")
		}
		if len(st.groupRows(t.Group.ID)) != 0 {
			p.Destination = 0
		}
	}
	hits := map[entryKey][]string{}
	for _, r := range st.Routes {
		if r.Group > 0 {
			k := entryRouteKey(r)
			hits[k] = append(hits[k], entryNode(r))
		}
	}
	for i, post := range t.After {
		pre := t.Relations[i]
		if pre.entryKey != post.entryKey || pre.Group != c.Group {
			return p.block("事件来源不连续，不能自动恢复")
		}
		if already[post.entryKey] {
			p.Skipped++
			continue
		}
		now, ok := st.ByKey[post.entryKey]
		d := dests[post.Group]
		g := st.Groups[post.Group]
		nodes := t.RouteKeys[entryDigest(post.entryKey)]
		why := ""
		switch {
		case !ok || now != post:
			why = "后续转组、退出或再次细分"
		case g.ID == 0 || g.Host != d.Host || g.Monitor != d.Monitor || g.MonitorVersion != d.MonitorVersion || g.Port != d.Port || g.Round != d.Round || g.Scope != d.Scope || g.Ordinary != d.Ordinary || g.OrdinaryRevision != d.OrdinaryRevision || g.Kind != d.Kind || g.Policy != d.Policy || g.Role != d.Role || g.Manual != d.Manual:
			why = "分配策略或监控身份已变化"
		case len(nodes) == 0:
			why = "事件发生时无有效节点证据"
		case len(hits[post.entryKey]) == 0:
			why = "当前订阅无效、被覆盖或已无可见节点"
		case entryDigest(nodes) != entryDigest(hits[post.entryKey]):
			why = "节点范围或权限发生变化"
		}
		if why != "" {
			p.Reasons[why]++
			p.Pending++
			continue
		}
		p.moves = append(p.moves, post)
		p.Nodes += len(nodes)
	}
	p.Effective = len(entryIDs(p.moves))
	p.Selected = p.Effective
	p.Relationships = len(p.moves)
	if len(p.moves) == 0 {
		return p.block("没有可直接恢复的关系，请核对后续变更")
	}
	if p.Pending > 0 && (sourceInPlace || !c.Partial) {
		return p.block("存在待复核关系，不允许整批覆盖")
	}
	owner, e := entryOwnership(ctx, tx, t.Group.Host)
	if e != nil {
		return e
	}
	if owner != t.Ownership {
		return p.block("故障前的入口归属或基础配置已经变化")
	}
	for _, v := range st.Groups {
		if v.Host != p.To && v.Ordinary != p.To {
			continue
		}
		if v.ID == p.Destination && len(inc.Restored) > 0 {
			continue
		}
		d, ok := dests[v.ID]
		if !ok || d.Monitor != t.Group.Monitor || d.Host != p.To {
			return p.block("原入口已经由不相关的分配使用")
		}
		selected := map[entryKey]bool{}
		for _, m := range p.moves {
			selected[m.entryKey] = true
		}
		for _, r := range st.groupRows(v.ID) {
			if !selected[r.entryKey] {
				return p.block("原入口仍有其他成员使用，需复核")
			}
		}
	}
	why, e := s.entryHealthy(ctx, tx, t.Group, inc.Created)
	if e != nil {
		return e
	}
	if why != "" {
		return p.block(why)
	}
	return nil
}

func (s *DBService) applyEntryIncident(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	c, inc, t := p.cmd, p.incident, p.original
	if c.Action == "mark" {
		if e := updateEntryChain(ctx, tx, p); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `UPDATE v2_entry_incident SET marked_at=$2 WHERE event_id=$1`, c.Event, p.At); e != nil {
			return e
		}
		for _, id := range p.touched {
			if _, e := tx.ExecContext(ctx, `INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,source_event,note) VALUES($1,$2,$3,$4,'{}',$5,$6,$7,$8)`, id, p.actor, t.Group.Host, t.Group.Monitor, p.At, p.ReviewAt, c.Event, c.Note); e != nil {
				return e
			}
			if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1`, id); e != nil {
				return e
			}
		}
		return nil
	}
	if c.Action == "restore" {
		g := t.Group
		if p.Destination == 0 {
			if e := tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group(root_id,parent_id,legacy_root_id,name,kind,host,monitor_id,manual_only,epoch_at,created_at,route_scope,lifecycle_role,policy,roster_frozen,reason)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$9,$10,$11,$12,true,'已按事件单独恢复') RETURNING id`, g.Root, g.ID, g.Legacy, g.Name, g.Kind, g.Host, g.Monitor, g.Manual, p.At, g.Scope, g.Role, g.Policy).Scan(&p.Destination); e != nil {
				return e
			}
		} else if len(inc.Restored) > 0 {
			// Adding the pending rows must not invalidate new receipts of the first batch.
			if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1 AND active`, p.Destination); e != nil {
				return e
			}
		} else {
			if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET active=true,kind=$2,lifecycle_role=$3,policy=$4,manual_only=$5,name=$6,roster_frozen=$7 WHERE id=$1`, p.Destination, g.Kind, g.Role, g.Policy, g.Manual, g.Name, g.Frozen || p.Destination != g.ID); e != nil {
				return e
			}
			if e := changeEntryHost(ctx, tx, p.Destination, g.Host, g.Monitor, p.At, "已按事件恢复，重新观察"); e != nil {
				return e
			}
		}
		if e := transferEntryRows(ctx, tx, p.moves, p.Destination, g.Scope == "global"); e != nil {
			return e
		}
		if e := resetEntryClocks(ctx, tx, p.moves); e != nil {
			return e
		}
		sources := map[int64]bool{}
		for _, m := range p.moves {
			p.target[m.entryKey] = p.Destination
			sources[m.Group] = true
		}
		for id := range sources {
			if id != p.Destination {
				if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1,active=EXISTS(SELECT 1 FROM v2_dispatch_investigation_member WHERE group_id=$1) OR EXISTS(SELECT 1 FROM v2_dispatch_global_member WHERE group_id=$1) WHERE id=$1`, id); e != nil {
					return e
				}
			}
			if e := coolEntry(ctx, tx, p.state.Groups[id].Host); e != nil {
				return e
			}
		}
		restored, e := entryRelations(ctx, tx, []int64{p.Destination})
		if e != nil {
			return e
		}
		for _, m := range restored {
			if p.target[m.entryKey] > 0 {
				inc.Restored = append(inc.Restored, m)
			}
		}
		if _, e = tx.ExecContext(ctx, `UPDATE v2_entry_incident SET restored=$2 WHERE event_id=$1`, inc.ID, entryJSON(inc.Restored)); e != nil {
			return e
		}
		if p.Pending > 0 {
			if _, e = tx.ExecContext(ctx, `INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,source_event,note) VALUES($1,$2,$3,$4,'{}',$5,$6,$7,'部分恢复，等待剩余关系复核') ON CONFLICT(group_id) DO NOTHING`, p.Destination, p.actor, g.Host, g.Monitor, p.At, p.At+86400, c.Event); e != nil {
				return e
			}
			return nil
		}
		if e = updateEntryChain(ctx, tx, p); e != nil {
			return e
		}
		if e = investigationAudit(ctx, tx, g.Root, g.ID, "server_restored", t.Failure, map[string]any{"event_id": inc.ID, "generation": g.Round, "actor": p.actor}); e != nil {
			return e
		}
		if e = postgres.RefreshDispatchRisk(ctx, tx); e != nil {
			return e
		}
		issue, e := postgres.ReadDispatchRiskHistoryIssue(ctx, tx)
		if e != nil {
			return e
		}
		if issue != nil {
			return splitEditInvalid("风险历史不完整，无法核对恢复结果，已回滚")
		}
	}
	if c.Action == "dismiss" {
		if e := updateEntryChain(ctx, tx, p); e != nil {
			return e
		}
	}
	if _, e := tx.ExecContext(ctx, `UPDATE v2_entry_incident SET closed_at=$2 WHERE event_id=$1`, inc.ID, time.Now().Unix()); e != nil {
		return e
	}
	if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET generation=generation+1,revision=revision+1,epoch_at=$2,ready_at=0,config_key='',normal_since=0,normal_checkpoints='{}',reason='故障复核结束，重新观察' WHERE active AND id IN(SELECT group_id FROM v2_entry_maintenance WHERE source_event=$1) AND id<>$3`, inc.ID, p.At, map[bool]int64{true: p.Destination}[c.Action == "restore"]); e != nil {
		return e
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM v2_entry_maintenance WHERE source_event=$1`, inc.ID)
	return err
}
