package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	u "forest/go-api/internal/user"
)

func routeNodes(ctx context.Context, tx *sql.Tx) (map[string]*RouteNode, error) {
	result := map[string]*RouteNode{}
	for _, protocol := range sortedRouteKeys(managedServerDefinitions) {
		def := managedServerDefinitions[protocol]
		var has bool
		if err := tx.QueryRowContext(ctx, "SELECT to_regclass($1) is not null", def.table).Scan(&has); err != nil {
			return nil, err
		}
		if !has {
			continue
		}
		independent := "FALSE"
		if protocol == "v2node" {
			independent = "COALESCE(n.independent_entry,false)"
		}
		// Hash only fields controlled by the editor. Probe state, updated_at and
		// routing metadata are not part of the rendered node profile. No private
		// protocol configuration is ever sent to the preview or history.
		columns := make([]string, 0, len(def.columns))
		for _, col := range def.columns {
			switch col {
			case "host", "port", "show", "group_id", "created_at", "updated_at", "sort":
				continue
			}
			columns = append(columns, "to_jsonb(n)->'"+col+"'")
		}
		content := "encode(sha256(convert_to(jsonb_build_array(" + strings.Join(columns, ",") + ")::text,'UTF8')),'hex')"
		err := scanRouteRows(ctx, tx, `SELECT n.id,n.name,COALESCE(n.host,''),COALESCE(n.port::text,''),n."show"=1,`+independent+`,coalesce(b.address_group_id,0),coalesce(b.version,0),`+content+`,COALESCE(to_jsonb(n)->>'server_name','')='',COALESCE(n.group_id::text,''),COALESCE(to_jsonb(n)->>'rate','') FROM `+quoteIdentifier(def.table)+` n LEFT JOIN v2_node_address_binding b ON b.server_type=$1 AND b.server_id=n.id`, func(row *sql.Rows) error {
			var id int64
			var permissions string
			n := new(RouteNode)
			if err := row.Scan(&id, &n.Name, &n.Host, &n.Port, &n.Visible, &n.Independent, &n.Address, &n.Version, &n.profile, &n.implicitName, &permissions, &n.Rate); err != nil {
				return err
			}
			n.permissions = u.ParseRouteNodePermissions(permissions)
			n.implicitName = n.implicitName && (protocol == "tuic" || protocol == "hysteria" || protocol == "anytls" || protocol == "trojan")
			n.Key = fmt.Sprintf("%s-%d", protocol, id)
			result[n.Key] = n
			return nil
		}, protocol)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// Reports count valid plans. Command previews also include accounts that can
// still retrieve a profile even if the reporting quota check excludes them.
func loadRouteSnapshot(ctx context.Context, tx *sql.Tx, st RouteState, ua *string, includeDownloads bool, userID int64) (*routeSnapshot, error) {
	p := &routeSnapshot{state: st, scopes: map[int64]*RouteScope{}, groups: map[int64]*RouteGroup{}, links: map[routeKey]routeAssignment{}, users: map[int64]routeAccount{}, results: map[int64][]u.RouteDecision{}}
	err := scanRouteRows(ctx, tx, `SELECT g.id,g.name,coalesce(p.receive_group,0),coalesce(p.enabled,false),coalesce(p.promotion_paused,false)
 FROM v2_node_address_group g LEFT JOIN v2_entry_scope_policy p ON p.address_id=g.id WHERE g.enabled=1`, func(rows *sql.Rows) error {
		v := new(RouteScope)
		if e := rows.Scan(&v.ID, &v.Name, &v.ReceiveGroup, &v.Enabled, &v.PromotionPaused); e != nil {
			return e
		}
		p.scopes[v.ID] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	p.nodes, err = routeNodes(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, n := range p.nodes {
		if sc := p.scopes[n.Address]; sc != nil && !n.Independent {
			sc.Nodes++
		}
	}
	err = scanRouteRows(ctx, tx, `SELECT g.id,g.address_id,g.root_id,g.parent_id,g.name,g.host,g.temporary_host,g.kind,g.lifecycle_role,g.policy,g.active,g.revision,g.generation,
 COALESCE(m.review_at,0),COALESCE(m.note,''),g.monitor_id,g.epoch_at,coalesce(cp.reason,''),coalesce(cp.from_at,0),coalesce(cp.checked_at,0),g.roster_frozen,g.manual_only
 FROM v2_dispatch_investigation_group g LEFT JOIN v2_entry_maintenance m ON m.group_id=g.id LEFT JOIN v2_entry_auto_checkpoint cp ON cp.group_id=g.id AND cp.generation=g.generation AND cp.address_id=g.address_id WHERE g.address_id>0 OR (g.active AND `+routeFeedbackSQL+`)`, func(rows *sql.Rows) error {
		g := &RouteGroup{Health: "unknown", Origins: []int64{}}
		if e := rows.Scan(&g.ID, &g.Address, &g.Root, &g.Parent, &g.Name, &g.NormalHost, &g.TemporaryHost, &g.Kind, &g.Role, &g.Policy, &g.Active, &g.Revision, &g.Generation, &g.ReviewAt, &g.Note, &g.Monitor, &g.FirstAt, &g.AutoReason, &g.HealthySince, &g.CheckedAt, &g.RosterFrozen, &g.ManualOnly); e != nil {
			return e
		}
		if g.Address == 0 {
			g.Role = "feedback"
		}
		g.Host = g.NormalHost
		if g.TemporaryHost != "" {
			g.Host = g.TemporaryHost
		}
		p.groups[g.ID] = g
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = scanRouteRows(ctx, tx, `SELECT u.id,COALESCE(u.email,''),CASE WHEN u.banned<>0 THEN '账号已停用' WHEN coalesce(u.plan_id,0)<=0 THEN '无有效套餐'
 WHEN u.expired_at>0 AND u.expired_at<=$1 THEN '订阅已到期' WHEN COALESCE(u.transfer_enable,0)<=0 OR u.u::numeric+u.d>=u.transfer_enable THEN '流量不足' ELSE '' END, coalesce(u.plan_id,0), coalesce(u.created_at,0), coalesce(u.group_id,0), EXISTS(SELECT FROM v2_entry_restriction rr WHERE rr.user_id=u.id AND rr.released_at=0),
 COALESCE(`+u.AddressValidSQL()+`,false),COALESCE(`+u.RouteDownloadableSQL()+`,false) FROM v2_user u
 WHERE $2::bigint=0 OR u.id=$2`, func(rows *sql.Rows) error {
		var a routeAccount
		if e := rows.Scan(&a.id, &a.email, &a.reason, &a.planID, &a.createdAt, &a.groupID, &a.restricted, &a.valid, &a.downloadable); e != nil {
			return e
		}
		if !a.valid && a.reason == "" {
			a.reason = "订阅信息不完整"
		}
		p.users[a.id] = a
		return nil
	}, st.At, userID)
	if err != nil {
		return nil, err
	}
	err = scanRouteRows(ctx, tx, `SELECT address_id,user_id,coalesce(group_id,0),version,default_hosts FROM v2_entry_assignment
 WHERE $1::bigint=0 OR user_id=$1
 UNION ALL SELECT 0,user_id,group_id,version,'' FROM v2_entry_feedback_member WHERE $1::bigint=0 OR user_id=$1`, func(rows *sql.Rows) error {
		var k routeKey
		var r routeAssignment
		if e := rows.Scan(&k.scope, &k.user, &r.group, &r.version, &r.defaults); e != nil {
			return e
		}
		p.links[k] = r
		if r.group != 0 {
			if p.groups[r.group] == nil || p.groups[r.group].Address != k.scope || !p.groups[r.group].Active || k.scope != 0 && p.scopes[k.scope] == nil {
				return fmt.Errorf("范围 #%d 的分组 #%d 不可用", k.scope, r.group)
			}
			if k.scope > 0 {
				p.scopes[k.scope].Assigned++
			}
			p.groups[r.group].Total++
		}
		return nil
	}, userID)
	if err != nil {
		return nil, err
	}
	if userID > 0 {
		// Personal lookups must not materialise a site-wide index. Keep the
		// validity filter identical to the roster; individual download-only
		// outcomes are attached separately after the caller's filters.
		if p.users[userID].valid {
			p.results[userID], err = u.RouteDecisions(ctx, tx, st.At, []int64{userID}, ua)
		}
		return p, err
	}
	read := u.RouteBoardDecisions
	if includeDownloads {
		read = u.RouteRequestBoardDecisions
	}
	p.results, err = read(ctx, tx, st.At, ua)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (p *routeSnapshot) ports(scope int64) []int64 {
	set := map[int64]bool{}
	for _, n := range p.nodes {
		if !n.Visible || scope > 0 && n.Address != scope || n.Independent {
			continue
		}
		for _, port := range routeServingPorts(n.Port) {
			set[port] = true
		}
	}
	return sortedRouteKeys(set)
}

// Keep the combined filter for older clients. The two detailed filters
// describe the winning action on this scope, never membership alone.
func routeStatusBucket(outcome string) string {
	if outcome == "feedback" || outcome == "insider" {
		return "covered"
	}
	return outcome
}

func (p *routeSnapshot) status(scope, uid int64) (string, string) {
	outcome, reason := p.memberOutcome(scope, uid)
	return routeStatusBucket(outcome), reason
}

func (p *routeSnapshot) memberOutcome(scope, uid int64) (string, string) {
	a, ok := p.users[uid]
	if !ok {
		return "inactive", "用户已不存在"
	}
	if !a.valid {
		return "inactive", a.reason
	}
	group := p.links[routeKey{scope, uid}].group
	var unknown, covered, ordinary, assigned, feedback bool
	for _, d := range p.results[uid] {
		if d.Replacement {
			if d.Unknown {
				unknown = true
			} else {
				covered = true
			}
		}
		if scope != 0 && d.Address != scope {
			continue
		}
		if scope == 0 && group > 0 {
			if n := p.nodes[d.Node]; n != nil && n.Independent {
				continue
			}
		}
		if d.Unknown {
			unknown = true
			continue
		}
		switch d.Source {
		case "group":
			if scope == 0 || group > 0 && d.Group == group {
				assigned = true
			}
		case "feedback":
			if scope == 0 && group > 0 && d.Group == group {
				assigned = true
			} else {
				feedback = true
			}
		case "insider":
			covered = true
		case "default":
			ordinary = true
		}
	}
	switch {
	case assigned:
		return "expected", "由当前分组下发"
	case feedback:
		return "feedback", "由手动反馈组临时覆盖，保留原归属"
	case covered:
		return "insider", "内鬼管理指定地址或整份替换"
	case ordinary && group > 0 && p.links[routeKey{scope, uid}].defaults != "":
		return "default", "当前节点条件未命中，保留分组并沿用默认地址"
	case ordinary && group == 0:
		return "default", "走节点默认"
	case unknown:
		return "unknown", "缺少客户端条件，无法确定"
	default:
		return "hidden", "本范围没有可见节点"
	}
}

func routeAsLine(d u.RouteDecision) RouteLine {
	return RouteLine{Node: d.Node, Name: d.Name, Address: d.Address, Group: d.Group, Host: d.Host, Source: d.Source, Rule: d.Rule, Unknown: d.Unknown, Port: d.Port, Reason: d.Reason}
}

func (s *DBService) RoutePlanRead(ctx context.Context, kind string, q RouteQuery) (any, error) {
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return nil, err
	}
	if kind == "board" {
		if err := s.ensureDispatchMonitorSchema(ctx); err != nil {
			return nil, err
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	st, err := routeState(ctx, tx)
	if err != nil {
		return nil, err
	}
	if kind == "state" {
		return st, nil
	}
	if !st.Enabled {
		return nil, errors.New(routeDisabled)
	}
	if kind == "migration" {
		var report []byte
		if err = tx.QueryRowContext(ctx, "SELECT report FROM v2_entry_routing WHERE id=1 AND enabled").Scan(&report); err != nil {
			return nil, err
		}
		return json.RawMessage(report), nil
	}
	if kind == "change" {
		return readRouteChange(ctx, tx, st, q.Change)
	}
	if kind == "selection" {
		return readRouteSelection(ctx, tx, st, q)
	}
	if kind != "board" && kind != "members" {
		return nil, errors.New("查询类型无效")
	}
	if q.Hours <= 0 {
		q.Hours = 24
	}
	if q.Hours > 24*30 {
		return nil, errors.New("查看时间最长为 30 天")
	}
	var userID int64
	if kind == "members" {
		userID = q.User
	}
	p, err := loadRouteSnapshot(ctx, tx, st, q.UA, false, userID)
	if err != nil {
		return nil, err
	}
	if q.Group != 0 {
		if g := p.groups[q.Group]; g != nil {
			if q.Address == 0 {
				q.Address = g.Address
			} else if q.Address != g.Address && !(g.Role == "feedback" && (q.Source == "feedback" || q.Filter == "actual")) {
				return nil, errors.New("分组不属于该节点范围")
			}
		} else if kind == "members" && q.Filter == "actual" {
			// A previous delivery remains attributable even after its empty
			// group has been deleted. Never treat that ID as a live roster.
			var address int64
			err = tx.QueryRowContext(ctx, `SELECT address_id FROM v2_entry_group_identity
 WHERE id=$1 AND epoch=$2 AND deleted_at>0`, q.Group, st.Epoch).Scan(&address)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errors.New("分组不存在")
			}
			if err != nil {
				return nil, err
			}
			if q.Address != 0 && q.Address != address && !(address == 0 && q.Source == "feedback") {
				return nil, errors.New("分组不属于该节点范围")
			}
			q.Address = address
		} else if kind == "members" {
			return nil, errors.New("分组不存在")
		}
	}
	if q.Address != 0 && p.scopes[q.Address] == nil {
		return nil, errors.New("节点范围不存在或已归档")
	}
	if kind == "members" {
		return readRouteMembers(ctx, tx, p, q)
	}
	return s.readRouteBoard(ctx, tx, p, q)
}

func (p *routeSnapshot) memberIDs(q RouteQuery) []int64 {
	found := map[int64]bool{}
	var words []string
	for _, word := range strings.FieldsFunc(strings.ToLower(strings.TrimSpace(q.Search)), func(r rune) bool { return strings.ContainsRune(" ,，、;；\r\n\t", r) }) {
		if word != "" {
			words = append(words, word)
		}
	}
	if len(words) > 1 {
		match := map[string]bool{}
		for _, word := range words {
			match[strings.TrimPrefix(word, "#")] = true
		}
		for id, a := range p.users {
			if q.User != 0 && q.User != id {
				continue
			}
			if match[strconv.FormatInt(id, 10)] || match[strings.ToLower(a.email)] {
				found[id] = true
			}
		}
	} else {
		for id, a := range p.users {
			if q.User != 0 && q.User != id {
				continue
			}
			if len(words) == 1 {
				v := strings.TrimPrefix(words[0], "#")
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					if n != id {
						continue
					}
				} else if !strings.Contains(strings.ToLower(a.email), v) {
					continue
				}
			}
			found[id] = true
		}
	}
	ids := sortedRouteKeys(found)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
