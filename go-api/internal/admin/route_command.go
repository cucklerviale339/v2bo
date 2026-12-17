package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	u "forest/go-api/internal/user"
)

type routeEdit struct {
	svc           *DBService
	tx            *sql.Tx
	command       RouteCommand
	actor         int64
	pre           *routeSnapshot
	result        RouteResult
	selected      map[int64]bool
	moves         map[int64]int64
	notes         map[int64]RouteImpact
	affectedNodes map[string]bool
	touched       map[int64]bool
	restored      map[int64][]int64
	generated     bool
	extraChanged  bool
	resources     routeResources
	checkedPorts  map[string]int64
	from, to      string
}

func (s *DBService) ManageRoutes(ctx context.Context, c RouteCommand) (RouteResult, error) {
	actor, _ := ctx.Value(addressActor{}).(int64)
	if actor <= 0 {
		return RouteResult{}, errors.New("请先登录管理员账号")
	}
	return s.runRouteCommand(ctx, c, actor)
}
func (s *DBService) previewAutomaticRoute(ctx context.Context, c RouteCommand) (string, error) {
	c.Mode = "preview"
	c.Revision = ""
	c.Request = ""
	result, err := s.runRouteCommand(ctx, c, 0)
	if err == nil && len(result.Blocked) > 0 {
		err = errors.New(strings.Join(result.Blocked, "，"))
	}
	return result.Revision, err
}
func (s *DBService) applyAutomaticRoute(ctx context.Context, c RouteCommand) error {
	c.Mode = "apply"
	c.Request = "auto-" + entryDigest([]any{c.Revision, c.Evidence})[:40]
	_, err := s.runRouteCommand(ctx, c, 0)
	return err
}
func normalizedRouteCommand(c RouteCommand) RouteCommand {
	c.Mode = ""
	c.Request = ""
	c.Revision = ""
	c.Note = strings.TrimSpace(c.Note)
	c.Name = strings.TrimSpace(c.Name)
	c.Host = u.NormalizeDispatchHost(c.Host)
	c.Nodes = slices.Clone(c.Nodes)
	sort.Strings(c.Nodes)
	c.Nodes = slices.Compact(c.Nodes)
	c.Users = slices.Clone(c.Users)
	slices.Sort(c.Users)
	c.Users = slices.Compact(c.Users)
	c.Groups = slices.Clone(c.Groups)
	slices.Sort(c.Groups)
	c.Groups = slices.Compact(c.Groups)
	return c
}
func (s *DBService) runRouteCommand(ctx context.Context, raw RouteCommand, actor int64) (RouteResult, error) {
	var out RouteResult
	apply := raw.Mode == "apply"
	if !apply && raw.Mode != "preview" || apply && (!entryRequestID.MatchString(raw.Request) || len(raw.Revision) != 64) {
		return out, errors.New("请先确认预览并检查操作编号")
	}
	if raw.Address < 0 || raw.Group < 0 || raw.Target < 0 || raw.Event < 0 || len([]rune(raw.Note)) > 500 || len([]rune(raw.Name)) > 120 || len(raw.Users) > 100000 || len(raw.Nodes) > 10000 || len(raw.Groups) > 10000 {
		return out, errors.New("参数超出范围")
	}
	c := normalizedRouteCommand(raw)
	if c.Action == "" || len(c.Users) > 0 && c.Users[0] <= 0 || len(c.Groups) > 0 && c.Groups[0] <= 0 {
		return out, errors.New("操作或选择编号无效")
	}
	if actor > 0 && (c.AcceptUnknown || c.Shared) && c.Note == "" {
		return out, errors.New("人工确认目标或共享时须填写核实依据")
	}
	if actor == 0 {
		switch c.Action {
		case "move", "split", "promote", "temporary":
		default:
			return out, errors.New("自动处理不支持此操作")
		}
		if c.Evidence == "" || c.EvidenceAt <= 0 || c.AcceptUnknown || c.Shared {
			return out, errors.New("自动处理缺少可核实的证据")
		}
	}
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return out, err
	}
	if err := s.ensureDispatchMonitorSchema(ctx); err != nil {
		return out, err
	}
	if strings.HasPrefix(c.Action, "server") {
		if err := s.ensureClientEntrySchema(ctx); err != nil {
			return out, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='3s'; SET LOCAL statement_timeout='15s'; SET LOCAL forest.route_command='on'`); err != nil {
		return out, err
	}
	if apply {
		if err = acquireInvestigationLock(ctx, tx, true); err != nil {
			return out, err
		}
		// acquireInvestigationLock owns the site advisory lock for this transaction.
	}
	st, err := routeState(ctx, tx)
	if err != nil {
		return out, err
	}
	if !st.Enabled {
		return out, errors.New(routeDisabled)
	}
	fingerprint := entryDigest([]any{c, c.ExpectedRevision, c.ExpectedGeneration, c.Evidence, c.EvidenceAt, c.ReserveHost, st.Epoch})
	if apply {
		var prior string
		var payload []byte
		err = tx.QueryRowContext(ctx, `SELECT request_hash,detail FROM v2_entry_change WHERE actor=$1 AND request_id=$2`, actor, raw.Request).Scan(&prior, &payload)
		if err == nil {
			if fingerprint != prior {
				return out, errors.New("操作编号已被其他内容使用")
			}
			err = json.Unmarshal(payload, &out)
			return out, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
	}
	if actor == 0 {
		if !st.AutoEnabled {
			return out, errors.New("自动处理已暂停")
		}
		if err = s.checkAutomaticRoute(ctx, tx, c, st.At); err != nil {
			return out, err
		}
	}
	// Validate the original evidence before clearing old entry history.
	// Reconcile before checking manual destinations or pinning a new port.
	if err = reconcileReleasedPool(ctx, tx, st.At, false); err != nil {
		return out, err
	}
	if actor == 0 {
		if err = pinAutomaticPoolPort(ctx, tx, c); err != nil {
			return out, err
		}
	}
	p, err := loadRouteSnapshot(ctx, tx, st, nil, true, 0)
	if err != nil {
		return out, err
	}
	p.override, err = u.ReadRouteOverrides(ctx, tx)
	if err != nil {
		return out, err
	}
	if c.Address != 0 && p.scopes[c.Address] == nil {
		return out, errors.New("所选范围不存在或已归档")
	}
	edit := routeEdit{svc: s, tx: tx, command: c, actor: actor, pre: p, selected: map[int64]bool{}, moves: map[int64]int64{}, touched: map[int64]bool{}, restored: map[int64][]int64{}, notes: map[int64]RouteImpact{}, affectedNodes: map[string]bool{}, result: RouteResult{Action: c.Action, Address: c.Address, Group: c.Group, Items: []RouteImpact{}, Warnings: []string{}, Blocked: []string{}}}
	if err = edit.mutate(ctx); err != nil {
		return out, err
	}
	if !edit.selectionConsistent() {
		return out, errors.New("超出已选节点范围")
	}
	if len(edit.affectedNodes) > 0 {
		if err = ensureNoDuplicateBinding(ctx, tx); err != nil {
			return out, err
		}
	}
	if len(edit.result.Blocked) > 0 {
		if apply {
			return out, errors.New(strings.Join(edit.result.Blocked, "，"))
		}
		return edit.result, nil
	}
	if _, err = tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
		return out, err
	}
	next, err := loadRouteSnapshot(ctx, tx, st, nil, true, 0)
	if err != nil {
		return out, err
	}
	next.override, err = u.ReadRouteOverrides(ctx, tx)
	if err != nil {
		return out, err
	}
	if err = edit.compare(next); err != nil {
		return out, err
	}
	if err = edit.validateDestinations(ctx, next); err != nil {
		return out, err
	}
	sort.Strings(edit.result.Warnings)
	sort.Strings(edit.result.Blocked)
	// The hash excludes allocated identities and timestamps from the rolled-back
	// preview. It includes current owners, all decision inputs and affected IDs.
	var groups []any
	for _, k := range sortedRouteKeys(p.groups) {
		g := p.groups[k]
		groups = append(groups, []any{k, g.Address, g.Revision, g.Generation, g.Active, g.Host, g.ReviewAt, g.Policy, g.Kind, g.Role, g.RosterFrozen})
	}
	if len(edit.result.DeletedGroups) > 0 {
		groups = append(groups, edit.result.DeletedGroups)
	}
	accounts := edit.accountDigests(next)
	type impactKey struct {
		ID       int64
		Category string
	}
	var impacts []impactKey
	for _, i := range edit.result.Items {
		impacts = append(impacts, impactKey{i.User, i.Bucket})
	}
	profiles := map[string]string{}
	for k, n := range p.nodes {
		profiles[k] = n.profile
	}
	edit.result.Revision = entryDigest([]any{fingerprint, actor, st.Revision, st.Epoch, st.NodeVersion, st.GlobalVersion, st.PromotionPaused, st.PromotionObservationOnly, p.scopes, groups, p.nodes, profiles, accounts, impacts, edit.checkedPorts, edit.result.Warnings, edit.result.Blocked})
	if !apply {
		edit.describePendingEntities()
		return edit.result, nil
	}
	if raw.Revision != edit.result.Revision {
		return out, errors.New("名单、下发结果或配置已经变化，请重新预览")
	}
	if len(edit.result.Blocked) > 0 || edit.result.Conflicts > 0 {
		return out, errors.New("请先处理冲突后重新预览")
	}
	if err = edit.record(ctx, raw.Request, fingerprint, next); err != nil {
		return out, err
	}
	// Check final ownership after all group, maintenance and node edits.
	if err = reconcileReleasedPool(ctx, tx, st.At, false); err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	s.addressCache.clear()
	s.invalidateDispatchCatalog()
	return edit.result, nil
}

func (e *routeEdit) mutate(ctx context.Context) error {
	c := e.command
	switch c.Action {
	case "scope", "bind", "scopeArchive", "nodeHost", "serverSave", "serverUpdate", "serverDelete", "serverCopy":
		return e.nodeAction(ctx)
	case "insider", "insiderDelete":
		return e.insiderAction(ctx)
	case "promotion":
		switch {
		case c.Address > 0 && e.pre.scopes[c.Address].PromotionPaused:
			e.from = "暂停晋级"
		case c.Address > 0:
			e.from = "跟随全站"
		case e.pre.state.PromotionPaused:
			e.from = "暂停晋级"
		case e.pre.state.PromotionObservationOnly:
			e.from = "仅普通观察组"
		default:
			e.from = "按阶段晋级"
		}
		e.to = map[string]string{"inherit": "跟随全站", "observation": "仅普通观察组", "all": "按阶段晋级", "paused": "暂停晋级"}[c.Policy]
		return applyRoutePromotion(ctx, e.tx, e.pre, c)
	case "stageCreate":
		if c.Address <= 0 || c.Group != 0 || c.Target != 0 || c.Event != 0 || c.Note == "" || len(c.Groups)+len(c.Users)+len(c.Nodes) != 0 || (c.Policy != "stable" && c.Policy != "whitelist") || c.Insider != nil || c.Server != nil || c.Enabled || c.Hours != 0 {
			return errors.New("请选择节点范围、阶段及建组原因。阶段组须先建空组，再按证据或人工核对转入")
		}
		_, err := e.newGroup(ctx, c.Policy, nil)
		return err
	case "feedbackCreate", "feedbackAdd", "feedbackRemove":
		return e.feedbackAction(ctx)
	case "carrier":
		var name string
		if c.Target <= 0 {
			return errors.New("请选择探针")
		}
		if err := e.tx.QueryRowContext(ctx, `SELECT p.name,COALESCE(c.carrier,'') FROM v2_dns_probe p LEFT JOIN v2_address_probe_carrier c ON c.probe_id=p.id WHERE p.id=$1 FOR SHARE OF p`, c.Target).Scan(&name, &e.from); err != nil {
			return errors.New("找不到探针")
		}
		e.to = c.Name
		e.warn("探针 " + name + " 的线路标注会更新，不会修改下发地址")
		if c.Name == "" {
			_, err := e.tx.ExecContext(ctx, `DELETE FROM v2_address_probe_carrier WHERE probe_id=$1`, c.Target)
			return err
		}
		if !slices.Contains([]string{"电信", "联通", "移动", "其他"}, c.Name) {
			return errors.New("运营商名称无效")
		}
		_, err := e.tx.ExecContext(ctx, `INSERT INTO v2_address_probe_carrier(probe_id,carrier,actor,updated_at) VALUES($1,$2,$3,$4)
   ON CONFLICT(probe_id) DO UPDATE SET carrier=excluded.carrier,actor=excluded.actor,updated_at=excluded.updated_at`, c.Target, c.Name, e.actor, e.pre.state.At)
		return err
	case "automatic":
		_, err := e.tx.ExecContext(ctx, `UPDATE v2_entry_routing SET auto_enabled=$1 WHERE id=1`, c.Enabled)
		return err
	case "settings":
		if c.Address == 0 {
			return errors.New("请选择节点范围")
		}
		if c.Target > 0 && (c.Enabled || c.Target != e.pre.scopes[c.Address].ReceiveGroup) {
			g, err := e.group(c.Target, false)
			if err != nil {
				return err
			}
			if g.Role != "ordinary" || g.Kind == "confirmed" || g.Policy != "smart" || g.ManualOnly {
				return errors.New("自动接收组须为本范围的普通自动处理组")
			}
		}
		_, err := e.tx.ExecContext(ctx, `INSERT INTO v2_entry_scope_policy(address_id,enabled,receive_group,armed_at) VALUES($1,$2,$3,$4)
  ON CONFLICT(address_id) DO UPDATE SET enabled=EXCLUDED.enabled,receive_group=EXCLUDED.receive_group,
  armed_at=CASE WHEN v2_entry_scope_policy.enabled IS DISTINCT FROM EXCLUDED.enabled OR v2_entry_scope_policy.receive_group<>EXCLUDED.receive_group THEN EXCLUDED.armed_at ELSE v2_entry_scope_policy.armed_at END`, c.Address, c.Enabled, c.Target, e.pre.state.At)
		return err
	case "create", "split", "promote", "move", "stageMove", "merge", "release", "restore", "mark", "dismiss":
		return e.memberAction(ctx)
	case "deleteEmpty":
		return e.deleteEmpty(ctx)
	case "host", "temporary", "return", "keep", "hold", "extend", "resume", "archive", "rename", "policy":
		return e.groupAction(ctx)
	}
	return errors.New("未知分组操作")
}

func (e *routeEdit) group(id int64, allowHeld bool) (*RouteGroup, error) {
	g := e.pre.groups[id]
	if g == nil || g.Address != e.command.Address || !g.Active {
		return nil, fmt.Errorf("分组 #%d 已停用或不属于此节点范围", id)
	}
	if !allowHeld && (g.ReviewAt != 0 || g.TemporaryHost != "") {
		return nil, fmt.Errorf("分组 #%d 正在维护，请先处理维护或临时切换", id)
	}
	return g, nil
}

func (e *routeEdit) record(ctx context.Context, request, fingerprint string, next *routeSnapshot) error {
	c, p := e.command, e.pre
	change := RouteChange{Address: e.result.Address, Group: e.result.Group, Action: c.Action, At: p.state.At, Note: c.Note, Actor: e.actor, Users: e.result.Total, Changed: e.result.Changed, From: e.from, To: e.to, Event: c.Event, Recoverable: c.Address > 0 && len(e.moves) > 0 && c.Action != "restore" && c.Action != "merge"}
	sources := map[int64]bool{}
	for uid := range e.moves {
		if id := p.links[routeKey{c.Address, uid}].group; id != 0 {
			sources[id] = true
		}
	}
	change.Moved = len(e.moves)
	change.Sources = sortedRouteKeys(sources)
	if c.Action == "deleteEmpty" {
		change.Sources = slices.Clone(c.Groups)
	}
	if len(change.Sources) == 1 {
		change.From = p.groups[change.Sources[0]].Host
	}
	if c.Action == "split" {
		change.To = next.groups[change.Group].Host
		change.Reserved = c.ReserveHost
		if parent := next.groups[c.Group]; parent != nil {
			change.Remaining = parent.Total
		}
	}
	if err := e.tx.QueryRowContext(ctx, `UPDATE v2_entry_routing SET revision=revision+1 WHERE id=1 AND enabled AND revision=$1 RETURNING revision`, p.state.Revision).Scan(new(int64)); err != nil {
		return err
	}
	err := e.tx.QueryRowContext(ctx, `INSERT INTO v2_entry_change(actor,request_id,request_hash,command,group_id,source_event,created_at,summary,detail,address_id,routing_epoch)
 VALUES($1,$2,$3,$4,$5,$6,$7,'{}','{}',$8,$9) RETURNING id`, e.actor, request, fingerprint, c.Action, change.Group, c.Event, p.state.At, change.Address, p.state.Epoch).Scan(&change.ID)
	if err != nil {
		return err
	}
	e.result.ID = change.ID
	e.result.Committed = true
	if e.actor == 0 {
		if err = recordAutomaticRouteEvidence(ctx, e.tx, change.ID, c); err != nil {
			return err
		}
	}
	if _, err = e.tx.ExecContext(ctx, `UPDATE v2_entry_change SET summary=$2,detail=$3 WHERE id=$1`, change.ID, entryJSON(change), entryJSON(e.result)); err != nil {
		return err
	}
	if len(e.moves) > 0 {
		type record struct {
			UID       int64  `json:"uid"`
			Old       int64  `json:"old_group"`
			New       int64  `json:"new_group"`
			Prev      int64  `json:"prev"`
			Ver       int64  `json:"ver"`
			PriorHost string `json:"prior_host"`
		}
		data := make([]record, 0, len(e.moves))
		for id := range e.moves {
			key := routeKey{c.Address, id}
			before, after := p.links[key], next.links[key]
			oldHost := ""
			if g := p.groups[before.group]; g != nil {
				oldHost = g.Host
			}
			data = append(data, record{id, before.group, after.group, before.version, after.version, oldHost})
		}
		_, err = e.tx.ExecContext(ctx, `WITH input AS (SELECT * FROM jsonb_to_recordset($3) AS x(uid bigint,old_group bigint,new_group bigint,prev bigint,ver bigint,prior_host text)), details AS (INSERT INTO v2_entry_change_member(change_id,address_id,user_id,previous_group,following_group,previous_version,following_version)
    SELECT $1,$2,uid,old_group,new_group,prev,ver FROM input
    RETURNING *) INSERT INTO v2_entry_timeline(address_id,user_id,root_id,origin_host,prior_group,next_group,prior_host,next_host,kind)
    SELECT m.address_id,m.user_id,coalesce(t.root_id,f.root_id,0),'',m.previous_group,m.following_group,
     x.prior_host,coalesce(nullif(t.temporary_host,''),t.host,''),$4
    FROM details m JOIN input x ON x.uid=m.user_id LEFT JOIN v2_dispatch_investigation_group f ON f.id=m.previous_group LEFT JOIN v2_dispatch_investigation_group t ON t.id=m.following_group`, change.ID, c.Address, entryJSON(data), c.Action)
		if err != nil {
			return err
		}
	}
	for event, ids := range e.restored {
		if _, err = e.tx.ExecContext(ctx, `UPDATE v2_entry_change_member SET restored_by=$1 WHERE change_id=$2 AND restored_by=0 AND user_id=ANY($3::bigint[])`, change.ID, event, ids); err != nil {
			return err
		}
		if _, err = e.tx.ExecContext(ctx, `UPDATE v2_entry_change SET closed_at=$2 WHERE id=$1 AND NOT EXISTS(SELECT FROM v2_entry_change_member WHERE change_id=$1 AND restored_by=0)`, event, p.state.At); err != nil {
			return err
		}
	}
	return nil
}
