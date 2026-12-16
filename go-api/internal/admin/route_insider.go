package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"forest/go-api/internal/platform/addrutil"
	"forest/go-api/internal/platform/userselector"
	"forest/go-api/internal/subscribelink"
)

type globalMatch struct {
	excludeIndependent bool
	id                 int64
	exact              []string
	ranges             []string
	enabled            bool
	host               string
}

func loadGlobalMatches(ctx context.Context, tx *sql.Tx) ([]globalMatch, error) {
	var out []globalMatch
	err := scanRouteRows(ctx, tx, `SELECT id,match_user_ids,match_user_id_ranges,enabled=1,host,exclude_independent FROM v2_insider_rule ORDER BY id`, func(row *sql.Rows) error {
		var r globalMatch
		var ids, ranges string
		if err := row.Scan(&r.id, &ids, &ranges, &r.enabled, &r.host, &r.excludeIndependent); err != nil {
			return err
		}
		r.exact = parseAdminStringList(ids)
		r.ranges = parseAdminStringList(ranges)
		out = append(out, r)
		return nil
	})
	return out, err
}

func intersectGlobal(a, b globalMatch) string {
	exact := map[int64]bool{}
	for _, v := range a.exact {
		for _, id := range strings.Split(v, ",") {
			if n, err := strconv.ParseInt(strings.TrimSpace(strings.Trim(id, `"'`)), 10, 64); err == nil && n > 0 {
				exact[n] = true
			}
		}
	}
	for _, v := range b.exact {
		for _, id := range strings.Split(v, ",") {
			if n, err := strconv.ParseInt(strings.TrimSpace(strings.Trim(id, `"'`)), 10, 64); err == nil && exact[n] {
				return strconv.FormatInt(n, 10)
			}
		}
	}
	spans := func(input []string) []userselector.IDRange {
		var out []userselector.IDRange
		for _, v := range input {
			for _, raw := range strings.Split(v, ",") {
				lo, hi, ok := userselector.ParseRange(raw)
				if ok {
					out = append(out, userselector.IDRange{Start: lo, End: hi})
				}
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
		return out
	}
	left, right := spans(a.ranges), spans(b.ranges)
	for i, j := 0, 0; i < len(left) && j < len(right); {
		l, r := left[i], right[j]
		if l.End < r.Start {
			i++
			continue
		}
		if r.End < l.Start {
			j++
			continue
		}
		return fmt.Sprintf("%d–%d", max(l.Start, r.Start), min(l.End, r.End))
	}
	return ""
}

func (e *routeEdit) insiderAction(ctx context.Context) error {
	c := e.command
	current, err := loadGlobalMatches(ctx, e.tx)
	if err != nil {
		return err
	}
	id := c.Group
	r := c.Insider
	if c.Action == "insider" {
		if r == nil {
			return errors.New("请填写整份订阅的全局配置")
		}
		id = 0
		if r.ID != nil {
			id = *r.ID
		}
	}
	var old *globalMatch
	for i := range current {
		if current[i].id == id {
			old = &current[i]
			break
		}
	}
	if (id > 0 || c.Action == "insiderDelete") && old == nil {
		return errors.New("内鬼规则不存在")
	}
	addSelectors := func(m globalMatch) error {
		matcher, e2 := userselector.Compile(m.exact, m.ranges)
		if e2 != nil {
			return errors.New("内鬼名单含无效用户或编号范围")
		}
		for uid := range e.pre.users {
			if matcher.Matches(uid) {
				e.selected[uid] = true
			}
		}
		return nil
	}
	if old != nil {
		if err = addSelectors(*old); err != nil {
			return err
		}
		e.from = old.host
	}
	if c.Action == "insiderDelete" {
		e.warn("删除后该名单不再参与群发排除。若只停止全局下发，请改用停用")
		_, err = e.tx.ExecContext(ctx, `DELETE FROM v2_insider_rule WHERE id=$1`, id)
		return err
	}
	req, err := normalizeInsiderRuleSaveRequest(InsiderRuleSaveRequest{ID: r.ID, Name: r.Name, Host: r.Host, MatchUserIDs: r.IDs, MatchUserIDRanges: r.Ranges, ExtraNodes: r.Extras, ExtraNodesPosition: r.Position, Enabled: r.Enabled})
	if err != nil {
		return err
	}
	if req.Host != "" && !addrutil.IsIPOrHostname(req.Host) {
		return errors.New("全局地址格式无效")
	}
	if req.Host != "" && len(req.ExtraNodes) > 0 && req.ExtraNodesPosition == subscribelink.PositionReplace {
		return errors.New("整份替换与指定地址互斥，请选一种")
	}
	enabled := int64(1)
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	// Clients predating this flag must not unintentionally broaden access.
	exclude := old != nil && old.excludeIndependent
	if r.ExcludeIndependent != nil {
		exclude = *r.ExcludeIndependent
	}
	if old != nil && old.excludeIndependent != exclude {
		if exclude {
			e.warn("命中本规则时将隐藏独立节点")
		} else {
			e.warn("将取消此规则对独立节点的隐藏，请核对新增可见节点")
		}
	}
	next := globalMatch{id: id, exact: req.MatchUserIDs, ranges: req.MatchUserIDRanges, enabled: enabled == 1, host: req.Host}
	if err = addSelectors(next); err != nil {
		return err
	}
	if next.enabled {
		for _, r := range current {
			if !r.enabled || r.id == id {
				continue
			}
			if overlap := intersectGlobal(next, r); overlap != "" {
				return fmt.Errorf("与启用规则 #%d 同级重叠，冲突范围 %s", r.id, overlap)
			}
		}
		if req.Host != "" && (old == nil || !old.enabled || old.host != req.Host) {
			ports := map[int64]bool{}
			for uid := range e.selected {
				for _, d := range e.pre.results[uid] {
					if d.Source != "extra" {
						ports[d.Port] = true
					}
				}
			}
			if len(ports) == 0 {
				for _, v := range allScopedPorts(e.pre) {
					ports[v] = true
				}
			}
			if err = e.checkHost(ctx, req.Host, 0, 0, sortedRouteKeys(ports)); err != nil {
				return err
			}
		}
	}
	if !next.enabled {
		e.warn("停用只停止本规则下发，仍保留原群发排除语义")
	}
	if len(req.MatchUserIDRanges) > 0 {
		e.warn("编号范围也适用于将来新增的匹配账号")
	}
	if len(e.result.Blocked) > 0 {
		return nil
	}
	encoded, err := subscribelink.EncodeList(req.ExtraNodes)
	if err != nil {
		return err
	}
	if id > 0 {
		var raw, position string
		if err = e.tx.QueryRowContext(ctx, `SELECT extra_nodes,extra_nodes_position FROM v2_insider_rule WHERE id=$1`, id).Scan(&raw, &position); err != nil {
			return err
		}
		original, err := subscribelink.DecodeList(raw)
		if err != nil {
			return errors.New("无法读取已有额外节点")
		}
		if len(original)+len(req.ExtraNodes) > 0 {
			e.extraChanged = entryDigest(original) != entryDigest(req.ExtraNodes) || position != req.ExtraNodesPosition
		}
	}
	now := e.pre.state.At
	e.to = req.Host
	args := []any{req.Name, encodeNodeAddressStringList(req.MatchUserIDs), encodeNodeAddressStringList(req.MatchUserIDRanges), req.Host, encoded, req.ExtraNodesPosition, enabled, now, exclude}
	if id == 0 {
		return e.tx.QueryRowContext(ctx, `INSERT INTO v2_insider_rule(name,match_user_ids,match_user_id_ranges,host,extra_nodes,extra_nodes_position,enabled,created_at,updated_at,exclude_independent)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$8,$9) RETURNING id`, args...).Scan(&e.result.Group)
	}
	e.result.Group = id
	_, err = e.tx.ExecContext(ctx, `UPDATE v2_insider_rule SET name=$1,match_user_ids=$2,match_user_id_ranges=$3,host=$4,extra_nodes=$5,extra_nodes_position=$6,enabled=$7,updated_at=$8,members='[]',sort=NULL,exclude_independent=$9 WHERE id=$10`, append(args, id)...)
	return err
}
