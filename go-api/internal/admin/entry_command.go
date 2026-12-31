package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	usersvc "forest/go-api/internal/user"
	"regexp"
	"strings"
	"time"
)

type EntryCommand struct {
	// An explicit selection only. An omitted list never means "all groups".
	Targets                           []int64 `json:",omitempty"`
	Mode                              string
	Action                            string
	Group, Address, Root, Pool, Event int64
	Hours                             int
	Note, Revision, Request           string
	Partial                           bool
	Chain                             bool
	Rebind                            bool
}
type EntryResult struct {
	Removal                                                                    *EntryRemoval `json:",omitempty"`
	Tracked                                                                    int
	Linked                                                                     []int64
	MonitorBefore, MonitorAfter                                                int64
	Action, From, To, Revision, Blocked                                        string
	ID, Group, Destination, Event, At, ReviewAt                                int64
	Roster, Effective, Selected, Nodes, Later, Pending, Skipped, Relationships int
	Reasons                                                                    map[string]int
	Committed                                                                  bool
}
type entryPlan struct {
	EntryResult
	cmd            EntryCommand
	state          entryState
	group          entryGroup
	pool           DispatchPoolSave
	poolVersion    int64
	original       entryTrace
	moves          []entryRelation
	after          []entryRelation
	target         map[entryKey]int64
	touched        []int64
	downloads      []int64
	downloadDigest string
	incident       entryIncident
	chain          []entryChainLink
	actor          int64
	version        string
}
type entryDetail struct {
	Before, After []entryRelation
	Expected      []usersvc.EntryRoute
	Prior, Next   []entryGroup
}

var entryRequestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{12,80}$`)

func (s *DBService) ManageEntry(ctx context.Context, c EntryCommand) (EntryResult, error) {
	var out EntryResult
	actor, _ := ctx.Value(addressActor{}).(int64)
	if actor <= 0 {
		return out, splitEditInvalid("请重新登录管理员账号")
	}
	if !entryOperationsAllowed() {
		return out, splitEditInvalid("当前环境未开放入口操作")
	}
	apply := c.Mode == "apply"
	if (!apply && c.Mode != "preview") || c.Group <= 0 || c.Event < 0 || c.Address < 0 || c.Root < 0 || c.Pool < 0 || len([]rune(c.Note)) > 240 || (apply && (!entryRequestID.MatchString(c.Request) || len(c.Revision) != 64)) {
		return out, splitEditInvalid("请检查操作参数并重新核对")
	}
	if c.Chain && c.Action != "mark" {
		return out, splitEditInvalid("仅在标记故障时选择后续事件")
	}
	c.Note = strings.TrimSpace(c.Note)
	if c.Rebind && (c.Action != "return" || c.Note == "") {
		return out, splitEditInvalid("重新核对监控仅适用于回切，请填写复核原因")
	}
	if c.Action != "deleteUnused" && len(c.Targets) != 0 {
		return out, splitEditInvalid("只有删除零下发组可以指定多个分组")
	}
	switch c.Action {
	case "deleteUnused":
		if err := validateRemoval(c); err != nil {
			return out, err
		}
	case "batch", "whole", "maintain", "return", "keep", "mark", "restore", "dismiss", "deleteEmpty":
	default:
		return out, splitEditInvalid("未知入口操作")
	}
	if err := s.ensureInvestigation(ctx); err != nil {
		return out, err
	}
	opts := &sql.TxOptions{}
	if !apply {
		opts.ReadOnly = true
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='3s'; SET LOCAL statement_timeout='15s'`); err != nil {
		return out, err
	}
	if apply {
		if err = acquireInvestigationLock(ctx, tx, true); err != nil {
			return out, err
		}
	}
	fingerprint := entryDigest(c)
	if apply {
		var prior string
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT id,request_hash,summary FROM v2_entry_change WHERE actor=$1 AND request_id=$2`, actor, c.Request).Scan(&out.ID, &prior, &raw)
		if err == nil {
			id := out.ID
			if prior != fingerprint {
				return out, splitEditInvalid("此操作编号已经用于其他内容，请重新核对")
			}
			if err = json.Unmarshal(raw, &out); err != nil {
				return out, err
			}
			out.ID = id
			return out, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		if err = lockInvestigationAddresses(ctx, tx); err != nil {
			return out, err
		}
		if _, err = tx.ExecContext(ctx, `LOCK TABLE v2_dispatch_investigation_member,v2_dispatch_global_member,v2_dispatch_investigation_group IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return out, err
		}
	}
	if apply && c.Action == "deleteUnused" {
		if err = lockRemoval(ctx, tx, c.Targets); err != nil {
			return out, err
		}
	}
	asOf, _ := addressClock()
	st, err := currentEntryState(ctx, tx, asOf)
	if err != nil {
		return out, err
	}
	p := entryPlan{cmd: c, actor: actor, state: st, group: st.Groups[c.Group], target: map[entryKey]int64{}, EntryResult: EntryResult{Action: c.Action, Group: c.Group, Event: c.Event, At: time.Now().Unix(), Reasons: map[string]int{}}}
	if c.Action == "deleteUnused" {
		err = planUnusedRemoval(ctx, tx, &p, asOf)
	} else if c.Action == "deleteEmpty" {
		err = planEmptyEntry(ctx, tx, &p)
	} else if c.Action == "mark" || c.Action == "restore" || c.Action == "dismiss" {
		err = s.planEntryIncident(ctx, tx, &p)
	} else {
		err = s.planEntryRoute(ctx, tx, &p)
	}
	if err != nil {
		return out, err
	}
	if p.Blocked != "" {
		if apply {
			return out, splitEditInvalid(p.Blocked)
		}
		return p.EntryResult, nil
	}
	p.Revision, err = p.reviewRevision(ctx, tx)
	if err != nil {
		return out, err
	}
	if !apply {
		return p.EntryResult, nil
	}
	if c.Revision != p.Revision {
		return out, splitEditInvalid("名单、节点、监控或分配版本已变化，请重新核对")
	}
	if len(p.moves) > 0 {
		ids := entryIDs(p.moves)
		rows, e := tx.QueryContext(ctx, `SELECT id FROM v2_user WHERE id=ANY($1::bigint[]) ORDER BY id FOR SHARE`, ids)
		if e != nil {
			return out, e
		}
		for rows.Next() {
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return out, e
		}
	}
	if c.Action == "deleteUnused" {
		err = removeUnusedAllocations(ctx, tx, &p)
	} else if c.Action == "deleteEmpty" {
		err = deleteEmptyEntry(ctx, tx, &p)
	} else if c.Action == "mark" || c.Action == "restore" || c.Action == "dismiss" {
		err = s.applyEntryIncident(ctx, tx, &p)
	} else {
		err = s.applyEntryRoute(ctx, tx, &p)
	}
	if err != nil {
		return out, err
	}
	latest, _ := addressClock()
	next, err := currentEntryState(ctx, tx, latest)
	if err != nil {
		return out, err
	}
	if p.Removal != nil {
		if err = verifyUnusedRemoval(ctx, tx, &st, next, &p, latest); err != nil {
			return out, err
		}
	}
	if err = verifyEntryChange(st, next, p.target); err != nil {
		return out, err
	}
	for _, m := range p.moves {
		before, was := st.Accounts[m.User]
		after, exists := next.Accounts[m.User]
		if was != exists || before != after {
			return out, splitEditInvalid("成员资格已变化，已回滚，请重新核对")
		}
	}
	if err = checkDispatchCapacity(ctx, tx); err != nil {
		return out, err
	}
	detail := entryDetail{Before: p.moves}
	groups := map[int64]bool{c.Group: true}
	if p.Removal != nil {
		// The deletion audit is a count and group numbers, not a second roster.
		groups = nil
	}
	for _, m := range p.moves {
		n := next.ByKey[m.entryKey]
		detail.After = append(detail.After, n)
		groups[m.Group] = true
		groups[n.Group] = true
	}
	for _, r := range next.Routes {
		if _, ok := p.target[entryRouteKey(r)]; ok {
			detail.Expected = append(detail.Expected, r)
		}
	}
	for id := range groups {
		if g, ok := st.Groups[id]; ok {
			detail.Prior = append(detail.Prior, g)
		}
		if g, ok := next.Groups[id]; ok {
			detail.Next = append(detail.Next, g)
		}
	}
	if err = storeEntryChange(ctx, tx, actor, c.Request, fingerprint, &p.EntryResult, detail); err != nil {
		return out, err
	}
	if p.Removal != nil {
		err = auditUnusedRemoval(ctx, tx, &p)
	} else {
		err = investigationAudit(ctx, tx, p.group.Root, c.Group, "entry_"+c.Action, 0, map[string]any{"change_id": p.ID, "source_event": c.Event, "actor": actor, "note": c.Note, "count": p.Selected, "target_group_id": p.Destination})
	}
	if err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	s.invalidateDispatchCatalog()
	s.addressCache.clear()
	return p.EntryResult, nil
}

func (p *entryPlan) block(message string) error { p.Blocked = message; return nil }
func (s *DBService) planEntryRoute(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	c, g, st := p.cmd, p.group, p.state
	if g.ID == 0 || !g.Active {
		return p.block("分配已停用，请重新选择")
	}
	if g.Ordinary != "" {
		return p.block("此分配有独立的普通节点入口，请在分配详情核对专用地址")
	}
	if c.Event != 0 || c.Partial || (c.Action != "batch" && (c.Address != 0 || c.Root != 0)) || (c.Action != "maintain" && c.Hours != 0) || ((c.Action == "return" || c.Action == "keep") && c.Pool != 0) || (g.Scope == "global" && c.Root != 0) {
		return p.block("当前操作的范围不匹配")
	}
	if (c.Action == "whole" || c.Action == "batch") && entryOverlaps(st)[g.ID] > 0 {
		return p.block("同一成员的同一来源存在多个归属，请先核对后再永久换址")
	}
	p.From, p.To, p.Destination = g.Host, g.Host, g.ID
	held, err := entryHeld(ctx, tx, g.ID)
	if err != nil {
		return err
	}
	finishing := c.Action == "return" || c.Action == "keep"
	if held != finishing {
		return p.block("维护状态已变化，请刷新后重新选择")
	}
	rows := st.groupRows(g.ID)
	hits := st.hits(g.ID)
	effective := map[int64]bool{}
	for _, m := range rows {
		match, other := false, false
		for _, r := range hits[m.entryKey] {
			effective[r.User] = true
			if c.Action == "batch" && ((c.Address > 0 && r.Address != c.Address) || (c.Root > 0 && r.Root != c.Root)) {
				other = true
				continue
			}
			match = true
			p.Nodes++
		}
		if match && other {
			return p.block("同一条成员关系还影响其他节点，无法单独换址。请在完整分配中核对范围")
		}
		if c.Action != "batch" || match {
			p.moves = append(p.moves, m)
		}
	}
	p.Roster, p.Effective = st.roster(rows), len(effective)
	p.Relationships = len(p.moves)
	p.Selected = p.Effective
	if c.Action == "batch" {
		p.Selected = len(entryIDs(p.moves))
	}
	p.Later = p.Roster - p.Selected
	if c.Action == "batch" && (c.Address <= 0 || len(p.moves) == 0) {
		return p.block("此地址组当前没有可单独迁移的有效关系")
	}
	if c.Action == "maintain" {
		if c.Hours < 1 || c.Hours > 168 || c.Note == "" {
			return p.block("请填写维护原因和 1 至 168 小时的复核时间")
		}
		p.ReviewAt = p.At + int64(c.Hours)*3600
		owner, e := entryOwnership(ctx, tx, g.Host)
		if e != nil {
			return e
		}
		p.original = entryTrace{Group: g, Relations: rows, Ownership: owner}
	}
	if finishing {
		var raw []byte
		var started, event int64
		if err = tx.QueryRowContext(ctx, `SELECT original,started_at,source_event FROM v2_entry_maintenance WHERE group_id=$1`, g.ID).Scan(&raw, &started, &event); err != nil {
			return err
		}
		if event != 0 {
			return p.block("此维护由故障事件发起，请在对应事件中处理")
		}
		if err = json.Unmarshal(raw, &p.original); err != nil {
			return err
		}
		old := p.original.Group
		if old.ID != g.ID || entryDigest(rows) != entryDigest(p.original.Relations) {
			return p.block("维护期间成员关系变化，需人工复核")
		}
		if c.Action == "return" {
			p.To = old.Host
			owner, e := entryOwnership(ctx, tx, old.Host)
			if e != nil {
				return e
			}
			if owner != p.original.Ownership {
				return p.block("原址的基础规则或归属已变化")
			}
			if old.Host != g.Host {
				for _, v := range st.Groups {
					if v.ID != g.ID && (v.Host == old.Host || v.Ordinary == old.Host) {
						return p.block("原入口已由其他分配使用")
					}
				}
			}
		} else {
			old = g
		}
		if c.Rebind {
			var updated entryGroup
			updated = old
			e := tx.QueryRowContext(ctx, `SELECT id,version FROM v2_dispatch_monitor WHERE host=$1 AND check_port=$2 AND enabled AND NOT deleted`, old.Host, old.Port).Scan(&updated.Monitor, &updated.MonitorVersion)
			if e == sql.ErrNoRows {
				return p.block("请先在备用监控恢复常用入口的同端口探测")
			}
			if e != nil {
				return e
			}
			if old.Monitor == updated.Monitor && old.MonitorVersion == updated.MonitorVersion {
				return p.block("原监控未更换，请取消重新绑定")
			}
			p.MonitorBefore, p.MonitorAfter = old.MonitorVersion, updated.MonitorVersion
			p.version = entryDigest([]any{p.original, started, updated})
			p.original.Group = updated
			old = updated
		}
		reason, e := s.entryHealthy(ctx, tx, old, started)
		if e != nil {
			return e
		}
		if reason != "" {
			return p.block(reason)
		}
		return nil
	}
	if c.Pool == 0 && c.Action == "maintain" {
		if !g.Enabled {
			return p.block("请先启用原入口监控，维护期间需持续探测")
		}
		return nil
	}
	if c.Pool <= 0 {
		return p.block("请选择健康、空闲且端口匹配的备用地址")
	}
	if !g.Enabled {
		return p.block("当前监控已停用或配置不匹配，无法复制探测任务")
	}
	refs, e := dispatchPoolReferences(ctx, tx)
	if e != nil {
		return e
	}
	var item DispatchPoolSave
	query := `SELECT id,host,port,global_compatible,version FROM v2_dispatch_check_target WHERE id=$1 AND kind='pool' AND enabled`
	if c.Mode == "apply" {
		query += " FOR UPDATE"
	}
	e = tx.QueryRowContext(ctx, query, c.Pool).Scan(&item.ID, &item.IP, &item.Port, &item.GlobalCompatible, &p.poolVersion)
	if errors.Is(e, sql.ErrNoRows) {
		return p.block("备用资源不存在或已停用")
	}
	if e != nil {
		return e
	}
	if item.Port != g.Port || item.IP == g.Host || len(refs[item.IP]) > 0 || (g.Scope == "global" && !item.GlobalCompatible) {
		return p.block("备用资源与端口、全站兼容性或占用状态不匹配")
	}
	choices, e := s.entryPool(ctx, tx, refs, g, item.ID)
	if e != nil {
		return e
	}
	if len(choices) != 1 || choices[0].IP != item.IP {
		return p.block("目标探测尚未连续正常或已被占用")
	}
	p.pool, p.To = choices[0], item.IP
	if c.Action == "batch" {
		p.Destination = 0
	}
	return nil
}

func changeEntryHost(ctx context.Context, tx *sql.Tx, id int64, host string, monitor, now int64, reason string) error {
	_, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET host=$2,monitor_id=$3,temporary_host='',temporary_monitor_id=0,epoch_at=$4,ready_at=0,
 generation=generation+1,revision=revision+1,config_key='',normal_since=0,normal_checkpoints='{}',reason=$5 WHERE id=$1 AND active`, id, host, monitor, now, reason)
	return err
}
func transferEntryRows(ctx context.Context, tx *sql.Tx, rows []entryRelation, dest int64, global bool) error {
	if len(rows) == 0 {
		return nil
	}
	query := `UPDATE v2_dispatch_investigation_member m SET group_id=$2 FROM jsonb_to_recordset($1::jsonb) x(root bigint,origin text,usr bigint,grp bigint,ver bigint)
 WHERE (m.root_id,m.origin_host,m.user_id,m.group_id,m.entry_version)=(x.root,x.origin,x.usr,x.grp,x.ver)`
	if global {
		query = `UPDATE v2_dispatch_global_member m SET group_id=$2,joined_at=EXTRACT(EPOCH FROM clock_timestamp())::bigint
 FROM jsonb_to_recordset($1::jsonb) x(usr bigint,grp bigint,ver bigint) WHERE (m.user_id,m.group_id,m.entry_version)=(x.usr,x.grp,x.ver)`
	}
	r, e := tx.ExecContext(ctx, query, entryJSON(rows), dest)
	if e != nil {
		return e
	}
	if n, e := r.RowsAffected(); e != nil || int(n) != len(rows) {
		return splitEditInvalid("成员来源或当前分配已变化，已回滚")
	}
	return nil
}
func resetEntryClocks(ctx context.Context, tx *sql.Tx, rows []entryRelation) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM v2_dispatch_stability_receipt d USING jsonb_to_recordset($1::jsonb) x(origin text,usr bigint)
 WHERE d.origin_host=x.origin AND d.user_id=x.usr`, entryJSON(append([]entryRelation{}, rows...)))
	return err
}
func (s *DBService) applyEntryRoute(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	c, g := p.cmd, p.group
	monitor := g.Monitor
	if p.pool.ID > 0 {
		m, e := cloneDispatchPoolMonitorAtPort(ctx, tx, g.Monitor, p.To, g.Port)
		if e != nil {
			return e
		}
		monitor = m
	} else if c.Action == "return" {
		monitor = p.original.Group.Monitor
	}
	if c.Action == "maintain" {
		if _, e := tx.ExecContext(ctx, `INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,note)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, g.ID, p.actor, g.Host, g.Monitor, entryJSON(p.original), p.At, p.ReviewAt, c.Note); e != nil {
			return e
		}
	}
	if c.Action == "return" || c.Action == "keep" {
		if _, e := tx.ExecContext(ctx, `UPDATE v2_entry_incident i SET closed_at=$2 FROM v2_entry_maintenance h
 WHERE h.group_id=$1 AND h.automatic_event=i.event_id AND i.group_id=h.group_id AND i.automatic_hold AND i.closed_at=0`, g.ID, p.At); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `DELETE FROM v2_entry_maintenance WHERE group_id=$1 AND source_event=0`, g.ID); e != nil {
			return e
		}
	}
	if c.Action == "batch" {
		if e := tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group(root_id,parent_id,legacy_root_id,name,kind,host,monitor_id,manual_only,epoch_at,created_at,route_scope,lifecycle_role,policy,roster_frozen,reason)
   VALUES($1,$2,$3,$4,'observation',$5,$6,true,$7,$7,$8,$9,'fixed',true,'按本次有效关系换址，固定名单') RETURNING id`, g.Root, g.ID, g.Legacy, "固定分配", p.To, monitor, p.At, g.Scope, g.Role).Scan(&p.Destination); e != nil {
			return e
		}
		if e := transferEntryRows(ctx, tx, p.moves, p.Destination, g.Scope == "global"); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1`, g.ID); e != nil {
			return e
		}
	} else if c.Action == "maintain" && p.To != p.From {
		// Keep the normal route and the member keys intact. Old responses
		// belong to the preceding generation, even on a later switch back.
		if e := activateTemporary(ctx, tx, g.ID, p.To, monitor, p.At); e != nil {
			return e
		}
	} else if c.Action == "maintain" && p.To == p.From {
		if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1,reason='维护中，暂停自动处理' WHERE id=$1`, g.ID); e != nil {
			return e
		}
	} else {
		if e := changeEntryHost(ctx, tx, g.ID, p.To, monitor, p.At, "等待新一轮探测与订阅响应"); e != nil {
			return e
		}
		if p.From != p.To {
			if e := coolEntry(ctx, tx, p.From); e != nil {
				return e
			}
		}
	}
	if c.Action == "keep" && p.original.Group.Host != "" && p.original.Group.Host != p.To {
		if e := coolEntry(ctx, tx, p.original.Group.Host); e != nil {
			return e
		}
	}
	if p.From != p.To || c.Action == "return" || c.Action == "keep" {
		if e := resetEntryClocks(ctx, tx, p.moves); e != nil {
			return e
		}
		for _, m := range p.moves {
			p.target[m.entryKey] = p.Destination
		}
	}
	return nil
}
