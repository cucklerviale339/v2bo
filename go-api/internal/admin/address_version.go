package admin

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"forest/go-api/internal/subscribelink"
)

// Never return raw recovery documents. They contain private extra-node links.
type versionDocument struct {
	Format   int                        `json:"format"`
	Group    NodeAddressGroupRecord     `json:"group"`
	Rules    []NodeAddressRuleRecord    `json:"rules"`
	Bindings []NodeAddressBindingRecord `json:"bindings"`
}

func versionDoc(g NodeAddressGroupRecord) versionDocument {
	v := versionDocument{3, g, g.Rules, g.Bindings}
	v.Group.Revision = ""
	v.Group.Rules = nil
	v.Group.Bindings = nil
	if v.Rules == nil {
		v.Rules = []NodeAddressRuleRecord{}
	}
	return v
}
func addressRevision(g NodeAddressGroupRecord) string {
	b, _ := json.Marshal(versionDoc(g))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func readVersion(b []byte) (NodeAddressGroupRecord, error) {
	var v versionDocument
	var header struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(b, &header); err != nil {
		return v.Group, err
	}
	if header.Format == 3 {
		if err := json.Unmarshal(b, &v); err != nil {
			return v.Group, err
		}
	} else if header.Format == 0 {
		// v2 stored the underlying PostgreSQL rows, with JSON lists encoded as text.
		var legacy struct {
			Group NodeAddressGroupRecord `json:"group"`
			Rules []struct {
				NodeAddressRuleRecord
				IDs    string `json:"match_user_ids"`
				Ranges string `json:"match_user_id_ranges"`
				Extra  string `json:"extra_nodes"`
			} `json:"rules"`
			Bindings []NodeAddressBindingRecord `json:"bindings"`
		}
		if err := json.Unmarshal(b, &legacy); err != nil {
			return v.Group, err
		}
		v.Group = legacy.Group
		v.Bindings = legacy.Bindings
		for _, old := range legacy.Rules {
			rule := old.NodeAddressRuleRecord
			rule.MatchUserIDs = parseServerStringList(old.IDs)
			rule.MatchUserIDRanges = parseServerStringList(old.Ranges)
			var err error
			rule.ExtraNodes, err = subscribelink.DecodeList(old.Extra)
			if err != nil {
				return v.Group, err
			}
			rule.ExtraNodesPosition, err = subscribelink.NormalizePosition(rule.ExtraNodesPosition)
			if err != nil {
				return v.Group, err
			}
			v.Rules = append(v.Rules, rule)
		}
	} else {
		return v.Group, splitEditInvalid("无法识别的备份格式")
	}
	v.Group.Rules = v.Rules
	v.Group.Bindings = v.Bindings
	if v.Group.ID <= 0 {
		return v.Group, splitEditInvalid("备份缺少地址组编号")
	}
	return v.Group, nil
}
func addressVersion(ctx context.Context, tx *sql.Tx, group, id int64) (NodeAddressGroupRecord, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT snapshot FROM v2_address_audit WHERE group_id=$1 AND id=$2", group, id).Scan(&raw); err != nil {
		return NodeAddressGroupRecord{}, err
	}
	v, err := readVersion(raw)
	if err != nil {
		return v, err
	}
	if v.ID != group {
		return v, splitEditInvalid("备份与目标地址组不匹配")
	}
	return v, nil
}
func writeVersion(ctx context.Context, tx *sql.Tx, before, after NodeAddressGroupRecord, action string, rule int64) error {
	actor, _ := ctx.Value(addressActor{}).(int64)
	snapshot := before
	if before.ID == 0 {
		snapshot = after
	}
	data, err := json.Marshal(versionDoc(snapshot))
	if err != nil {
		return err
	}
	var result any
	if after.ID > 0 {
		b, err := json.Marshal(versionDoc(after))
		if err != nil {
			return err
		}
		result = string(b)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO v2_address_audit(group_id,actor,action,at,snapshot,result,rule_id)
 VALUES($1,$2,$3,$4,$5::jsonb,$6::jsonb,$7)`, snapshot.ID, actor, action, time.Now().Unix(), string(data), result, rule)
	return err
}

type AddressVersionField struct {
	Rule                 int64
	Field, Before, After string
}

func ruleMap(g NodeAddressGroupRecord) map[int64]NodeAddressRuleRecord {
	out := map[int64]NodeAddressRuleRecord{}
	for _, r := range g.Rules {
		out[r.ID] = r
	}
	return out
}
func describeRule(r NodeAddressRuleRecord) string {
	if r.ID == 0 {
		return "不存在"
	}
	state := "启用"
	if r.Enabled == 0 {
		state = "停用"
	}
	if r.ArchivedAt > 0 {
		state = "归档"
	}
	return fmt.Sprintf("%s · %s · %s · %s · 额外节点 %d 个", state, r.Name, r.Host, strings.Join(append(slices.Clone(r.MatchUserIDs), r.MatchUserIDRanges...), ", "), len(r.ExtraNodes))
}
func diffAddress(old, next NodeAddressGroupRecord) []AddressVersionField {
	out := []AddressVersionField{}
	compare := func(id int64, field string, a, b any) {
		if !reflect.DeepEqual(a, b) {
			out = append(out, AddressVersionField{id, field, fmt.Sprint(a), fmt.Sprint(b)})
		}
	}
	flag := func(v int64) string {
		if v == 1 {
			return "启用"
		}
		return "停用"
	}
	sortName := func(n *int64) string {
		if n == nil {
			return "末尾"
		}
		return strconv.FormatInt(*n, 10)
	}
	if old.ID == 0 || next.ID == 0 {
		compare(0, "地址组", old.ID, next.ID)
	}
	compare(0, "名称", old.Name, next.Name)
	compare(0, "说明", old.Description, next.Description)
	compare(0, "统一入口", old.FixedHost, next.FixedHost)
	compare(0, "状态", flag(old.Enabled), flag(next.Enabled))
	if !slices.Equal(old.Bindings, next.Bindings) {
		compare(0, "节点绑定", old.Bindings, next.Bindings)
	}
	prior, future := ruleMap(old), ruleMap(next)
	for _, r := range old.Rules {
		n, ok := future[r.ID]
		if !ok {
			compare(r.ID, "删除规则", describeRule(r), "不存在")
			continue
		}
		compare(r.ID, "规则名称", r.Name, n.Name)
		compare(r.ID, "入口", r.Host, n.Host)
		compare(r.ID, "明确用户", strings.Join(r.MatchUserIDs, ", "), strings.Join(n.MatchUserIDs, ", "))
		compare(r.ID, "用户范围", strings.Join(r.MatchUserIDRanges, ", "), strings.Join(n.MatchUserIDRanges, ", "))
		compare(r.ID, "排序", sortName(r.Sort), sortName(n.Sort))
		compare(r.ID, "规则状态", flag(r.Enabled), flag(n.Enabled))
		archive := func(at int64) string {
			if at > 0 {
				return "已归档"
			}
			return "未归档"
		}
		compare(r.ID, "归档状态", archive(r.ArchivedAt), archive(n.ArchivedAt))
		position := func(v string) string {
			if v == subscribelink.PositionBefore {
				return "置于原节点之前"
			}
			return "覆盖原节点"
		}
		compare(r.ID, "额外节点方式", position(r.ExtraNodesPosition), position(n.ExtraNodesPosition))
		if !slices.Equal(r.ExtraNodes, n.ExtraNodes) {
			out = append(out, AddressVersionField{r.ID, "额外节点已变更（链接隐藏）", fmt.Sprintf("%d 个", len(r.ExtraNodes)), fmt.Sprintf("%d 个", len(n.ExtraNodes))})
		}
	}
	for _, r := range next.Rules {
		if _, ok := prior[r.ID]; !ok {
			compare(r.ID, "新增规则", "不存在", describeRule(r))
		}
	}
	return out
}

type addressAuditRow struct {
	ID, Group, Rule, At, Actor int64
	Name, Action               string
	Count                      int
	Deleted                    bool
}

func (s *DBService) addressVersions(ctx context.Context, group, rule int64, page int) (any, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,group_id,rule_id,at,actor,action,snapshot->'group'->>'name',jsonb_array_length(snapshot->'rules'),NOT EXISTS(SELECT 1 FROM v2_node_address_group g WHERE g.id=a.group_id),count(*) OVER() FROM v2_address_audit a
 WHERE ($1::bigint=0 OR group_id=$1) AND ($2::bigint=0 OR rule_id=$2 OR (rule_id=0 AND (snapshot->'rules' @> jsonb_build_array(jsonb_build_object('id',$2::bigint)) OR result->'rules' @> jsonb_build_array(jsonb_build_object('id',$2::bigint))))) ORDER BY id DESC LIMIT 20 OFFSET $3`, group, rule, (max(1, min(1000000, page))-1)*20)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []addressAuditRow{}
	total := 0
	for rows.Next() {
		var v addressAuditRow
		if err := rows.Scan(&v.ID, &v.Group, &v.Rule, &v.At, &v.Actor, &v.Action, &v.Name, &v.Count, &v.Deleted, &total); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return map[string]any{"Rows": result, "Total": total}, rows.Err()
}
