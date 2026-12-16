package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"forest/go-api/internal/platform/addrutil"
	u "forest/go-api/internal/user"
	"slices"
	"strconv"
	"strings"
)

func (e *routeEdit) bindNode(ctx context.Context, key string, address int64, created bool) error {
	protocol, id, err := routeNodeKey(key)
	if err != nil {
		return err
	}
	n := e.pre.nodes[key]
	if !created && n == nil {
		return fmt.Errorf("找不到节点 %s", key)
	}
	if !created && n.Independent && address > 0 {
		return errors.New("独立节点不能加入普通分组")
	}
	if address != 0 && e.pre.scopes[address] == nil {
		return errors.New("目标节点范围不可用")
	}
	if n != nil && n.Address == address {
		return nil
	}
	e.affectedNodes[key] = true
	if address == 0 {
		_, err = e.tx.ExecContext(ctx, `DELETE FROM v2_node_address_binding WHERE server_type=$1 AND server_id=$2`, protocol, id)
	} else {
		_, err = e.tx.ExecContext(ctx, `INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
   VALUES($1,$2,$3,$4,$4) ON CONFLICT(server_type,server_id) DO UPDATE SET address_group_id=excluded.address_group_id,updated_at=excluded.updated_at`, address, protocol, id, e.pre.state.At)
	}
	return err
}
func (e *routeEdit) nodeAction(ctx context.Context) error {
	c := e.command
	switch c.Action {
	case "scope":
		if c.Name == "" {
			return errors.New("请填写节点范围名称")
		}
		for _, v := range e.pre.scopes {
			if v.ID != c.Address && strings.EqualFold(c.Name, v.Name) {
				return errors.New("节点范围名称重复")
			}
		}
		if c.Address == 0 {
			return e.tx.QueryRowContext(ctx, `INSERT INTO v2_node_address_group(name,created_at,updated_at) VALUES($1,$2,$2) RETURNING id`, c.Name, e.pre.state.At).Scan(&e.result.Address)
		}
		_, err := e.tx.ExecContext(ctx, `UPDATE v2_node_address_group SET name=$1,updated_at=$2 WHERE id=$3`, c.Name, e.pre.state.At, c.Address)
		return err
	case "scopeArchive":
		scope := e.pre.scopes[c.Address]
		if scope == nil || scope.Nodes > 0 || scope.Assigned > 0 || scope.Enabled || scope.ReceiveGroup != 0 {
			return errors.New("请先解除节点绑定、处理在册关系并关闭接收设置")
		}
		for _, g := range e.pre.groups {
			if g.Address == c.Address && g.Active {
				return errors.New("请先归档此范围内所有空分组")
			}
		}
		_, err := e.tx.ExecContext(ctx, `UPDATE v2_node_address_group SET enabled=0,updated_at=$2 WHERE id=$1`, c.Address, e.pre.state.At)
		return err
	case "bind", "nodeHost":
		if len(c.Nodes) == 0 {
			return errors.New("请选择要调整的节点")
		}
		removed := map[int64]int{}
		for _, key := range c.Nodes {
			node := e.pre.nodes[key]
			if node == nil {
				return fmt.Errorf("找不到节点 %s", key)
			}
			if c.Action == "bind" {
				if err := e.bindNode(ctx, key, c.Address, false); err != nil {
					return err
				}
				if node.Address != c.Address {
					removed[node.Address]++
				}
			} else {
				if !addrutil.IsIPOrHostname(c.Host) || strings.ContainsAny(node.Host, ",()") {
					return errors.New("批量改址只适用于单一默认地址，条件表达式请单独编辑")
				}
				protocol, id, err := routeNodeKey(key)
				if err != nil {
					return err
				}
				if node.Host == c.Host {
					continue
				}
				if _, err = e.tx.ExecContext(ctx, `UPDATE `+quoteIdentifier(managedServerDefinitions[protocol].table)+` SET host=$2,updated_at=$3 WHERE id=$1`, id, c.Host, e.pre.state.At); err != nil {
					return err
				}
				e.affectedNodes[key] = true
			}
		}
		for scope, n := range removed {
			if v := e.pre.scopes[scope]; v != nil && v.Nodes == n {
				e.warn(fmt.Sprintf("范围 %s 将没有绑定节点，保留在册和事件，暂停自动处理", v.Name))
			}
		}
		if len(e.affectedNodes) == 0 {
			return errors.New("所选节点没有配置变化")
		}
		if c.Action == "nodeHost" {
			_, err := e.tx.ExecContext(ctx, `UPDATE v2_entry_routing SET node_version=node_version+1 WHERE id=1`)
			return err
		}
		return nil
	}
	return e.serverAction(ctx)
}

func (e *routeEdit) serverAction(ctx context.Context) error {
	c := e.command
	r := c.Server
	if r == nil || r.ID < 0 {
		return errors.New("节点资料缺失")
	}
	def, ok := managedServerDefinitions[r.Type]
	if !ok {
		return errors.New("节点类型无效")
	}
	key := r.Type + "-" + strconv.FormatInt(r.ID, 10)
	current := e.pre.nodes[key]
	if current == nil && (c.Action != "serverSave" || r.ID > 0) {
		return errors.New("节点不存在")
	}
	values := make(map[string]any, len(r.Values))
	for k, v := range r.Values {
		values[k] = v
	}
	if v, err := managedServerPayloadID(values); err != nil || v != nil && *v != r.ID {
		return errors.New("节点编号不一致")
	}
	if r.ID > 0 {
		values["id"] = r.ID
	}
	now := e.pre.state.At
	if c.Action == "serverCopy" {
		expr := make([]string, 0, len(def.columns))
		for _, column := range def.columns {
			switch column {
			case "show":
				expr = append(expr, "0")
			case "created_at", "updated_at":
				expr = append(expr, "$2")
			default:
				expr = append(expr, quoteIdentifier(column))
			}
		}
		var id int64
		err := e.tx.QueryRowContext(ctx, `INSERT INTO `+quoteIdentifier(def.table)+` (`+joinQuotedIdentifiers(def.columns)+`) SELECT `+strings.Join(expr, ",")+` FROM `+quoteIdentifier(def.table)+` WHERE id=$1 RETURNING id`, r.ID, now).Scan(&id)
		if err != nil {
			return err
		}
		e.warn("复制的节点默认隐藏，不继承节点范围或客户端组")
		return nil
	}
	e.affectedNodes[key] = true
	if c.Action == "serverDelete" {
		if err := e.bindNode(ctx, key, 0, false); err != nil {
			return err
		}
		result, err := e.tx.ExecContext(ctx, `DELETE FROM v2_client_entry_group_member WHERE server_type=$1 AND server_id=$2`, r.Type, r.ID)
		if err != nil {
			return err
		}
		if count, _ := result.RowsAffected(); count > 0 {
			e.warn(fmt.Sprintf("删除节点将解除 %d 个客户端组关联", count))
		}
		if _, err = e.tx.ExecContext(ctx, "DELETE FROM "+quoteIdentifier(def.table)+" WHERE id=$1", r.ID); err != nil {
			return err
		}
	} else {
		// Client groups are many to many. Never replace them from the node editor's
		// historical single-value projection, even if the client echoed that field.
		delete(values, "entry_group_id")
		var normalized map[string]any
		var err error
		switch c.Action {
		case "serverSave":
			_, normalized, err = normalizeManagedServerSavePayload(r.Type, values)
		case "serverUpdate":
			normalized, err = normalizeManagedServerUpdatePayload(values)
		default:
			return errors.New("节点操作无效")
		}
		if err != nil {
			return err
		}
		if raw, changed := normalized["port"]; changed && !u.ValidRoutePorts(fmt.Sprint(raw)) {
			return errors.New("连接端口必须在 1 到 65535 之间，请逐项检查端口和范围")
		}
		if show, ok := normalized["show"]; ok && fmt.Sprint(show) == "1" && current != nil && normalized["port"] == nil && !u.ValidRoutePorts(current.Port) {
			return errors.New("该节点当前端口无效，请先编辑连接端口再显示")
		}
		address, present, err := optionalManagedServerEntryGroupField(values, "address_group_id", "地址组格式不正确")
		if err != nil {
			return err
		}
		delete(normalized, "address_group_id")
		normalized["updated_at"] = now
		id := r.ID
		if id == 0 {
			normalized["created_at"] = now
			id, err = insertManagedServerTx(ctx, e.tx, def, normalized)
			if err != nil {
				return err
			}
			key = fmt.Sprintf("%s-%d", r.Type, id)
			e.affectedNodes[key] = true
		} else if len(normalized) > 1 {
			if err = updateManagedServerTx(ctx, e.tx, def, id, normalized); err != nil {
				return err
			}
		}
		if present {
			target, _ := address.(int64)
			if err = e.bindNode(ctx, key, target, r.ID == 0); err != nil {
				return err
			}
		}
	}
	_, err := e.tx.ExecContext(ctx, `UPDATE v2_entry_routing SET node_version=node_version+1 WHERE id=1`)
	return err
}

func allScopedPorts(p *routeSnapshot) []int64 {
	ports := map[int64]bool{}
	for _, n := range p.nodes {
		if !n.Visible {
			continue
		}
		for _, value := range routeServingPorts(n.Port) {
			ports[value] = true
		}
	}
	return sortedRouteKeys(ports)
}

func ensureNoDuplicateBinding(ctx context.Context, tx *sql.Tx) error {
	var bad int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_node_address_binding b LEFT JOIN v2_node_address_group g ON g.id=b.address_group_id WHERE g.id IS NULL`).Scan(&bad)
	if err != nil {
		return err
	}
	if bad > 0 {
		return errors.New("存在指向已删除范围的节点绑定")
	}
	nodes, err := routeNodes(ctx, tx)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		if node.Independent && node.Address > 0 {
			return fmt.Errorf("独立节点 %s 仍有旧地址绑定", node.Key)
		}
	}
	return nil
}

func (e *routeEdit) selectionConsistent() bool {
	if e.command.Action == "bind" || e.command.Action == "nodeHost" {
		for k := range e.affectedNodes {
			if !slices.Contains(e.command.Nodes, k) {
				return false
			}
		}
	}
	return true
}
