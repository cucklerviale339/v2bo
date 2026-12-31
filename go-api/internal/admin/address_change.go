package admin

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"forest/go-api/internal/subscribelink"
)

type expectedAddressKey struct{}

func WithAddressRevision(ctx context.Context, r string) context.Context {
	return context.WithValue(ctx, expectedAddressKey{}, r)
}
func addressExpected(ctx context.Context) string {
	v, _ := ctx.Value(expectedAddressKey{}).(string)
	return v
}

type AddressCommand struct {
	Probe        int64                        `json:"probe"`
	Carrier      string                       `json:"carrier"`
	Group        int64                        `json:"group"`
	Operation    string                       `json:"operation"`
	Mode         string                       `json:"mode"`
	Revision     string                       `json:"revision"`
	Version      int64                        `json:"version"`
	Rule         int64                        `json:"rule"`
	Enabled      int64                        `json:"enabled"`
	Value        *NodeAddressRuleRecord       `json:"value"`
	Config       *NodeAddressGroupRecord      `json:"config"`
	GroupRequest *NodeAddressGroupSaveRequest `json:"-"`
	Page         int                          `json:"page"`
}
type AddressPlan struct {
	CanPreview          bool
	Revision            string
	Operation           string
	Group, Rule         int64
	Blocked             []string
	Warnings            []string
	References          []AddressReference
	Changes, Historical []AddressVersionField
	Conflicts           []AddressConflict
	Impact              *AddressImpact
}

var addressActions = map[string]string{
	"group": "编辑地址组", "toggleGroup": "启停地址组", "deleteGroup": "删除地址组",
	"save": "编辑规则", "disable": "停用规则", "enable": "启用规则", "delete": "删除规则",
	"archive": "归档规则", "unarchive": "取消归档", "restore": "恢复地址组", "restoreRule": "恢复规则",
}

func (s *DBService) ManageAddress(ctx context.Context, c AddressCommand) (AddressPlan, error) {
	if c.Operation == "carrier" {
		return s.setCarrier(ctx, c)
	}
	switch c.Mode {
	case "inspect", "preview", "apply":
	default:
		return AddressPlan{}, splitEditInvalid("请选择检查、预览或保存")
	}
	// Group writes still use the existing save/drop handlers. Inspection
	// shares their exact preconditions, including dormant recovery references.
	if c.Operation == "deleteGroup" || c.Operation == "toggleGroup" {
		if c.Mode != "inspect" || c.Rule != 0 || c.Revision == "" {
			return AddressPlan{}, splitEditInvalid("请刷新后核对地址组")
		}
	}
	if c.Group <= 0 || c.Rule < 0 || c.Operation == "group" {
		return AddressPlan{}, splitEditInvalid("无效的规则操作")
	}
	if c.Mode == "apply" && c.Revision == "" {
		return AddressPlan{}, splitEditInvalid("请刷新后确认版本")
	}
	if c.Operation == "batch" || c.Operation == "restore" {
		c.Rule = 0
	}
	if c.Operation == "batch" {
		if c.Config == nil || c.Group != c.Config.ID || c.Mode == "apply" {
			return AddressPlan{}, splitEditInvalid("请检查地址组版本")
		}
		v := c.Config
		c.Operation = "group"
		req := &NodeAddressGroupSaveRequest{ID: &c.Group, Name: v.Name, Description: v.Description, FixedHost: &v.FixedHost, Enabled: &v.Enabled}
		for _, r := range v.Rules {
			input := ruleToRequest(r)
			if r.ID == 0 {
				input.ID = nil
			}
			req.Rules = append(req.Rules, input)
		}
		c.GroupRequest = req
	}
	return s.changeAddress(ctx, c)
}

func (s *DBService) changeAddress(ctx context.Context, c AddressCommand) (AddressPlan, error) {
	plan := AddressPlan{Group: c.Group, Rule: c.Rule, Operation: addressActions[c.Operation]}
	if s.db == nil {
		return plan, ErrUnavailable
	}
	if plan.Operation == "" {
		return plan, splitEditInvalid("未知规则操作")
	}
	if c.Mode == "preview" && !addressPreviewAllowed() {
		return plan, splitEditInvalid("当前未开放此预览")
	}
	readOnly := c.Mode == "inspect" || c.Mode == "preview"
	// Schema setup is handled by fetch/startup, never by a preview.
	if !readOnly {
		if err := s.ensureNodeAddressSchema(ctx); err != nil {
			return plan, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	opts := &sql.TxOptions{ReadOnly: readOnly}
	if readOnly {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return plan, err
	}
	defer tx.Rollback()
	if !readOnly {
		if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(7642309023)"); err != nil {
			return plan, err
		}
		if c.Group > 0 {
			var locked int64
			err = tx.QueryRowContext(ctx, "SELECT id FROM v2_node_address_group WHERE id=$1 FOR UPDATE", c.Group).Scan(&locked)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return plan, err
			}
		}
	}
	var old NodeAddressGroupRecord
	if c.Group > 0 {
		gs, err := listAddressConfig(ctx, tx, &c.Group)
		if err != nil {
			return plan, err
		}
		if len(gs) == 0 {
			if c.Operation != "restore" {
				return plan, splitEditInvalid("地址组不存在，请刷新")
			}
			old.Revision = "deleted"
		} else {
			old = gs[0]
		}
		if c.Revision != "" && c.Revision != old.Revision {
			return plan, splitEditInvalid("配置已变化，请刷新后重新核对")
		}
		if _, browser := ctx.Value(addressActor{}).(int64); browser && c.Revision == "" && !readOnly && c.Mode == "" {
			if _, web := ctx.Value(expectedAddressKey{}).(string); web {
				return plan, splitEditInvalid("版本缺失，请刷新页面")
			}
		}
	}
	plan.Revision = old.Revision
	next, err := proposeAddress(ctx, tx, old, c, &plan)
	if err != nil {
		return plan, err
	}
	plan.Changes = diffAddress(old, next)
	if next.ID > 0 && old.ID > 0 && !slices.Equal(old.Bindings, next.Bindings) {
		plan.Blocked = append(plan.Blocked, "节点绑定已变化，不能通过版本恢复覆盖现有绑定")
	}
	if old.ID == 0 && len(next.Bindings) > 0 {
		plan.Blocked = append(plan.Blocked, "该版本存在历史节点绑定，请选择无绑定的删除前版本")
	}
	if c.Operation == "deleteGroup" && len(old.Bindings) > 0 {
		plan.Blocked = append(plan.Blocked, "地址组仍有绑定节点，无法删除")
	}
	if old.ID > 0 {
		if err := checkAddressReferences(ctx, tx, old, next, &plan); err != nil {
			return plan, err
		}
	}
	if readOnly {
		plan.CanPreview = addressPreviewAllowed() && old.ID > 0 && old.Enabled == 1 && next.Enabled == 1
		plan.Conflicts, err = addressConflicts(ctx, tx, next)
		if err != nil {
			return plan, err
		}
		if c.Mode == "preview" {
			if old.ID == 0 || old.Enabled != 1 || next.Enabled != 1 {
				return plan, splitEditInvalid("规则预览需要启用中的地址组")
			}
			plan.Impact, err = s.previewAddressChange(ctx, tx, old, next, c.Page)
			if err != nil {
				return plan, err
			}
		}
		return plan, nil
	}
	if len(plan.Blocked) > 0 {
		return plan, splitEditInvalid(strings.Join(plan.Blocked, "；"))
	}
	if len(plan.Changes) == 0 && old.ID > 0 {
		return plan, nil
	}
	if c.Operation == "deleteGroup" {
		if _, err = tx.ExecContext(ctx, "DELETE FROM v2_node_address_rule WHERE group_id=$1", old.ID); err != nil {
			return plan, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM v2_node_address_group WHERE id=$1", old.ID); err != nil {
			return plan, err
		}
	} else {
		if err := writeAddressGroup(ctx, tx, old, &next, &plan); err != nil {
			return plan, err
		}
		saved, err := listAddressConfig(ctx, tx, &next.ID)
		if err != nil {
			return plan, err
		}
		if len(saved) != 1 {
			return plan, errors.New("保存后读取地址组失败")
		}
		next = saved[0]
		plan.Group = next.ID
		plan.Revision = next.Revision
	}
	if err = writeVersion(ctx, tx, old, next, plan.Operation, plan.Rule); err != nil {
		return plan, err
	}
	if err = tx.Commit(); err != nil {
		return plan, err
	}
	s.addressCache.clear()
	return plan, nil
}

func sortedAddressRules(rules []NodeAddressRuleRecord) {
	slices.SortStableFunc(rules, func(a, b NodeAddressRuleRecord) int {
		if a.Sort == nil && b.Sort != nil {
			return 1
		}
		if a.Sort != nil && b.Sort == nil {
			return -1
		}
		if a.Sort != nil && *a.Sort != *b.Sort {
			return cmp.Compare(*a.Sort, *b.Sort)
		}
		if a.ID < 0 && b.ID > 0 {
			return 1
		}
		if b.ID < 0 && a.ID > 0 {
			return -1
		}
		if a.ID < 0 && b.ID < 0 {
			return cmp.Compare(b.ID, a.ID)
		}
		return cmp.Compare(a.ID, b.ID)
	})
}
func ruleToRequest(r NodeAddressRuleRecord) NodeAddressRuleSaveRequest {
	return NodeAddressRuleSaveRequest{ID: &r.ID, Name: r.Name, Host: r.Host, MatchUserIDs: r.MatchUserIDs, MatchUserIDRanges: r.MatchUserIDRanges, ExtraNodes: r.ExtraNodes, ExtraNodesPosition: r.ExtraNodesPosition, Enabled: &r.Enabled, Sort: r.Sort}
}
func requestToRule(r NodeAddressRuleSaveRequest, id, group int64) NodeAddressRuleRecord {
	enabled := int64(1)
	if r.Enabled != nil {
		enabled = *r.Enabled
	}
	return NodeAddressRuleRecord{ID: id, GroupID: group, Name: r.Name, Host: r.Host, MatchUserIDs: r.MatchUserIDs, MatchUserIDRanges: r.MatchUserIDRanges, ExtraNodes: r.ExtraNodes, ExtraNodesPosition: r.ExtraNodesPosition, Enabled: enabled, Sort: r.Sort}
}
func proposeAddress(ctx context.Context, tx *sql.Tx, old NodeAddressGroupRecord, c AddressCommand, p *AddressPlan) (NodeAddressGroupRecord, error) {
	next := old
	next.Rules = slices.Clone(old.Rules)
	prior := ruleMap(old)
	r, exists := prior[c.Rule]
	idx := slices.IndexFunc(next.Rules, func(t NodeAddressRuleRecord) bool { return t.ID == c.Rule })
	replace := func(v NodeAddressRuleRecord) {
		if idx < 0 {
			next.Rules = append(next.Rules, v)
		} else {
			next.Rules[idx] = v
		}
	}
	remove := func() {
		if idx >= 0 {
			next.Rules = slices.Delete(next.Rules, idx, idx+1)
		}
	}
	switch c.Operation {
	case "group":
		if c.GroupRequest == nil || c.GroupRequest.ID != nil && *c.GroupRequest.ID <= 0 {
			return old, splitEditInvalid("地址组编号无效")
		}
		req, err := normalizeNodeAddressGroupSaveRequest(*c.GroupRequest)
		if err != nil {
			return old, err
		}
		next.Name = req.Name
		next.Description = req.Description
		if req.Enabled != nil {
			next.Enabled = *req.Enabled
		} else if old.ID == 0 {
			next.Enabled = 1
		}
		if req.FixedHost != nil {
			next.FixedHost = *req.FixedHost
		}
		if old.ID == 0 {
			p.Operation = "创建"
		}
		next.Rules = nil
		seen := map[int64]bool{}
		for i, input := range req.Rules {
			id := -int64(i + 1)
			if input.ID != nil {
				id = *input.ID
				v, found := prior[id]
				if !found || seen[id] {
					return old, splitEditInvalid("规则已变更、编号重复或属于其他地址组")
				}
				seen[id] = true
				if v.ArchivedAt != 0 {
					return old, splitEditInvalid("请先取消归档再编辑规则")
				}
			} else if input.Sort == nil {
				n := int64(i)
				input.Sort = &n
			}
			next.Rules = append(next.Rules, requestToRule(input, id, c.Group))
		}
		for _, v := range old.Rules {
			if v.ArchivedAt > 0 {
				next.Rules = append(next.Rules, v)
			}
		}
	case "deleteGroup":
		return NodeAddressGroupRecord{}, nil
	case "toggleGroup":
		if c.Enabled != 0 && c.Enabled != 1 {
			return old, splitEditInvalid("启用状态无效")
		}
		next.Enabled = c.Enabled
		p.Operation = "停用"
		if c.Enabled == 1 {
			p.Operation = "启用"
		}
	case "restore", "restoreRule":
		if c.Version <= 0 {
			return old, splitEditInvalid("请选择备份版本")
		}
		snap, err := addressVersion(ctx, tx, c.Group, c.Version)
		if err != nil {
			return old, err
		}
		var actual []byte
		if err = tx.QueryRowContext(ctx, "SELECT result FROM v2_address_audit WHERE group_id=$1 AND id=$2", c.Group, c.Version).Scan(&actual); err != nil {
			return old, err
		}
		if len(actual) > 0 {
			post, err := readVersion(actual)
			if err != nil {
				return old, err
			}
			p.Historical = diffAddress(snap, post)
		}
		if c.Operation == "restore" {
			next = snap
		} else {
			if c.Rule <= 0 {
				return old, splitEditInvalid("请选择规则")
			}
			v, ok := ruleMap(snap)[c.Rule]
			if ok {
				replace(v)
			} else if exists {
				remove()
			} else {
				return old, splitEditInvalid("该版本没有此规则")
			}
		}
		p.Operation += fmt.Sprintf(" · 版本 #%d", c.Version)
	case "save":
		if c.Value == nil || c.Rule > 0 && !exists || c.Value.ID != 0 && c.Value.ID != c.Rule {
			return old, splitEditInvalid("找不到目标规则")
		}
		if exists && r.ArchivedAt != 0 {
			return old, splitEditInvalid("请先取消归档")
		}
		req, err := normalizeNodeAddressGroupSaveRequest(NodeAddressGroupSaveRequest{Name: old.Name, Rules: []NodeAddressRuleSaveRequest{ruleToRequest(*c.Value)}})
		if err != nil {
			return old, err
		}
		id := c.Rule
		if id == 0 {
			id = -1
			p.Operation = "添加规则"
		}
		replace(requestToRule(req.Rules[0], id, c.Group))
	case "disable", "enable", "delete", "archive", "unarchive":
		if !exists {
			return old, splitEditInvalid("规则不存在")
		}
		if c.Operation == "delete" {
			remove()
			break
		}
		if r.ArchivedAt > 0 && c.Operation != "unarchive" {
			return old, splitEditInvalid("规则已归档")
		}
		switch c.Operation {
		case "enable":
			r.Enabled = 1
		case "disable":
			r.Enabled = 0
		case "archive":
			r.Enabled = 0
			r.ArchivedAt = time.Now().Unix()
		case "unarchive":
			if r.ArchivedAt == 0 {
				return old, splitEditInvalid("规则未归档")
			}
			r.ArchivedAt = 0
			r.Enabled = 0
		}
		replace(r)
	default:
		return old, splitEditInvalid("未知操作")
	}
	seen := map[int64]bool{}
	for i := range next.Rules {
		n := &next.Rules[i]
		if n.ID == 0 || seen[n.ID] || n.GroupID != next.ID || n.ArchivedAt > 0 && n.Enabled != 0 {
			return old, splitEditInvalid("规则归属或状态不正确")
		}
		if n.Sort != nil && (*n.Sort < 0 || *n.Sort > 2147483647) {
			return old, splitEditInvalid("排序必须介于 0 和 2147483647 之间")
		}
		seen[n.ID] = true
		if original, ok := prior[n.ID]; ok {
			n.CreatedAt = original.CreatedAt
			n.UpdatedAt = original.UpdatedAt
		}
		if n.ID > 0 && prior[n.ID].ID == 0 {
			var used bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM v2_node_address_rule WHERE id=$1)", n.ID).Scan(&used); err != nil {
				return old, err
			}
			if used {
				p.Blocked = append(p.Blocked, fmt.Sprintf("规则 #%d 已被其他地址组使用", n.ID))
			}
		}
	}
	sortedAddressRules(next.Rules)
	return next, nil
}
func sameAddressRule(a, b NodeAddressRuleRecord) bool {
	return a.Name == b.Name && a.Host == b.Host && a.Enabled == b.Enabled && a.ArchivedAt == b.ArchivedAt &&
		(a.Sort == nil && b.Sort == nil || a.Sort != nil && b.Sort != nil && *a.Sort == *b.Sort) &&
		a.ExtraNodesPosition == b.ExtraNodesPosition && slices.Equal(a.ExtraNodes, b.ExtraNodes) &&
		slices.Equal(a.MatchUserIDs, b.MatchUserIDs) && slices.Equal(a.MatchUserIDRanges, b.MatchUserIDRanges)
}
func writeAddressGroup(ctx context.Context, tx *sql.Tx, old NodeAddressGroupRecord, g *NodeAddressGroupRecord, p *AddressPlan) error {
	now := time.Now().Unix()
	if old.ID == 0 {
		if g.ID > 0 {
			_, err := tx.ExecContext(ctx, `INSERT INTO v2_node_address_group(id,name,description,fixed_host,enabled,created_at,updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, g.ID, g.Name, g.Description, g.FixedHost, g.Enabled, g.CreatedAt, now)
			if err != nil {
				return err
			}
		} else {
			if err := tx.QueryRowContext(ctx, `INSERT INTO v2_node_address_group(name,description,fixed_host,enabled,created_at,updated_at)
 VALUES($1,$2,$3,$4,$5,$5) RETURNING id`, g.Name, g.Description, g.FixedHost, g.Enabled, now).Scan(&g.ID); err != nil {
				return err
			}
		}
	} else {
		if _, err := tx.ExecContext(ctx, "UPDATE v2_node_address_group SET name=$2,description=$3,fixed_host=$4,enabled=$5,updated_at=$6 WHERE id=$1", g.ID, g.Name, g.Description, g.FixedHost, g.Enabled, now); err != nil {
			return err
		}
	}
	before, after := ruleMap(old), ruleMap(*g)
	for _, r := range old.Rules {
		if _, ok := after[r.ID]; !ok {
			if _, err := tx.ExecContext(ctx, "DELETE FROM v2_node_address_rule WHERE id=$1 AND group_id=$2", r.ID, g.ID); err != nil {
				return err
			}
		}
	}
	for _, r := range g.Rules {
		original, exists := before[r.ID]
		if exists && sameAddressRule(original, r) {
			continue
		}
		extra, err := subscribelink.EncodeList(r.ExtraNodes)
		if err != nil {
			return err
		}
		args := []any{g.ID, r.Name, r.Host, encodeNodeAddressStringList(r.MatchUserIDs), encodeNodeAddressStringList(r.MatchUserIDRanges), extra, r.ExtraNodesPosition, r.Enabled, nullableInt64(r.Sort), now, r.ArchivedAt}
		if exists {
			res, err := tx.ExecContext(ctx, `UPDATE v2_node_address_rule SET name=$2,host=$3,match_user_ids=$4,match_user_id_ranges=$5,extra_nodes=$6,
 extra_nodes_position=$7,enabled=$8,sort=$9,updated_at=$10,archived_at=$11 WHERE group_id=$1 AND id=$12`, append(args, r.ID)...)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return splitEditInvalid("规则已变更")
			}
			continue
		}
		stmt := `INSERT INTO v2_node_address_rule(group_id,name,host,match_user_ids,match_user_id_ranges,extra_nodes,extra_nodes_position,enabled,sort,updated_at,archived_at,created_at,id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,`
		if r.ID > 0 {
			stmt += "$12,$13)"
			args = append(args, r.CreatedAt, r.ID)
		} else {
			stmt += "$10,DEFAULT)"
		}
		var newID int64
		if err := tx.QueryRowContext(ctx, stmt+" RETURNING id", args...).Scan(&newID); err != nil {
			return err
		}
		if p.Operation == "添加规则" {
			p.Rule = newID
		}
	}
	return nil
}
