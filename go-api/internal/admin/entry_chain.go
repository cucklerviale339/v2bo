package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
)

// A chain is explicitly requested by the operator. A sibling, a shared
// receiver or a matching headcount is never proof of a continuous move.
type entryChainLink struct {
	Event, Group, Root, Round, Failure int64
}

func continuousEntryBranch(t entryTrace, child entryTrace) bool {
	g := child.Group
	if g.ID <= 0 || len(child.Relations) == 0 || len(child.After) != len(child.Relations) || len(child.Destinations) == 0 {
		return false
	}
	matched := false
	for _, d := range t.Destinations {
		if d.ID == g.ID {
			// Version, monitor, policy, scope and round must match the saved destination.
			if d != g {
				return false
			}
			matched = true
		}
	}
	if !matched {
		return false
	}
	expected := map[entryKey]entryRelation{}
	for _, m := range t.After {
		if m.Group == g.ID {
			expected[m.entryKey] = m
		}
	}
	if len(expected) != len(child.Relations) {
		return false
	}
	destinations := map[int64]bool{}
	for _, d := range child.Destinations {
		if d.ID <= 0 || destinations[d.ID] {
			return false
		}
		destinations[d.ID] = true
	}
	for i, m := range child.Relations {
		k := entryDigest(m.entryKey)
		if r, ok := expected[m.entryKey]; !ok || r != m || child.After[i].entryKey != m.entryKey || !destinations[child.After[i].Group] ||
			len(t.RouteKeys[k]) == 0 || entryDigest(t.RouteKeys[k]) != entryDigest(child.RouteKeys[k]) {
			return false
		}
		delete(expected, m.entryKey)
	}
	return len(expected) == 0
}

func extendEntryTrace(t entryTrace, child entryTrace) entryTrace {
	next := map[entryKey]entryRelation{}
	for _, m := range child.After {
		next[m.entryKey] = m
	}
	out := t
	out.After = append([]entryRelation(nil), t.After...)
	for i, m := range out.After {
		if r, ok := next[m.entryKey]; ok {
			out.After[i] = r
		}
	}
	byID := map[int64]entryGroup{}
	for _, d := range t.Destinations {
		if d.ID != child.Group.ID {
			byID[d.ID] = d
		}
	}
	for _, d := range child.Destinations {
		byID[d.ID] = d
	}
	out.Destinations = nil
	for _, d := range byID {
		out.Destinations = append(out.Destinations, d)
	}
	sort.Slice(out.Destinations, func(i, j int) bool { return out.Destinations[i].ID < out.Destinations[j].ID })
	return out
}

// Lock the list at marking time by persisting parent_event in the same
// transaction. Later events cannot silently enlarge the reviewed selection.
func followEntryChain(ctx context.Context, tx *sql.Tx, inc entryIncident, discover bool) (entryTrace, []entryChainLink, error) {
	t := inc.Trace
	if !discover && inc.Marked == 0 {
		return t, nil, nil
	}
	var links []entryChainLink
	since := inc.ID
	for {
		ids := make([]int64, 0, len(t.Destinations))
		for _, v := range t.Destinations {
			ids = append(ids, v.ID)
		}
		var event, group, root, marked, closed, parent int64
		var mode string
		var raw []byte
		var automatic bool
		e := tx.QueryRowContext(ctx, `SELECT i.event_id,i.group_id,e.root_id,i.snapshot,i.marked_at,i.closed_at,i.parent_event,i.automatic_hold,
  COALESCE(e.payload->'evidence'->>'mode','')
  FROM v2_entry_incident i JOIN v2_dispatch_investigation_event e ON e.id=i.event_id AND e.group_id=i.group_id
  WHERE i.event_id>$1 AND (($2::bool AND i.group_id=ANY($3::bigint[])) OR (NOT $2 AND i.parent_event=$4))
  ORDER BY i.event_id LIMIT 1`, since, discover, ids, inc.ID).Scan(&event, &group, &root, &raw, &marked, &closed, &parent, &automatic, &mode)
		if e == sql.ErrNoRows {
			break
		}
		if e != nil {
			return t, nil, e
		}
		if len(links) >= 256 {
			return t, nil, splitEditInvalid("后续事件过多，请从较新的事件逐段复核")
		}
		if closed > 0 || automatic || mode != "automatic" || discover && (marked != 0 || parent != 0) || !discover && parent != inc.ID {
			return t, nil, splitEditInvalid("后续存在已处理、人工或其他故障事件，不能跨越恢复")
		}
		var child entryTrace
		if e = json.Unmarshal(raw, &child); e != nil {
			return t, nil, e
		}
		if group != child.Group.ID || root != child.Group.Root || !continuousEntryBranch(t, child) {
			return t, nil, splitEditInvalid("后续事件的成员版本、节点或分配不连续，请逐次核对")
		}
		for _, d := range child.Destinations {
			for _, old := range t.Destinations {
				if d.ID == old.ID && d.ID != group {
					// A merge may advance the receiving group's round, but cannot
					// replace its address, monitor, policy or permission scope.
					a, b := old, d
					a.Round = b.Round
					a.Revision = b.Revision
					if a != b || d.Round != old.Round+1 {
						return t, nil, splitEditInvalid("共享接收分配发生额外变化，不能跨轮次恢复")
					}
				}
			}
		}
		t = extendEntryTrace(t, child)
		links = append(links, entryChainLink{event, group, root, child.Group.Round, child.Failure})
		since = event
	}
	if discover && len(links) == 0 {
		return t, nil, splitEditInvalid("没有可连续核对的后续细分，请取消合并后续事件")
	}
	return t, links, nil
}

func updateEntryChain(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	for _, link := range p.chain {
		var result sql.Result
		var err error
		switch p.cmd.Action {
		case "mark":
			result, err = tx.ExecContext(ctx, `UPDATE v2_entry_incident SET parent_event=$1,marked_at=$2
   WHERE event_id=$3 AND marked_at=0 AND parent_event=0 AND closed_at=0`, p.incident.ID, p.At, link.Event)
		case "restore", "dismiss":
			result, err = tx.ExecContext(ctx, `UPDATE v2_entry_incident SET closed_at=$2
   WHERE parent_event=$1 AND event_id=$3 AND closed_at=0`, p.incident.ID, p.At, link.Event)
		default:
			return splitEditInvalid("事件操作无效")
		}
		if err != nil {
			return err
		}
		if n, e := result.RowsAffected(); e != nil || n != 1 {
			return splitEditInvalid("后续事件状态变化，已回滚")
		}
		if p.cmd.Action == "restore" {
			if err = investigationAudit(ctx, tx, link.Root, link.Group, "server_restored", link.Failure, map[string]any{"event_id": link.Event, "generation": link.Round, "actor": p.actor, "parent_event": p.incident.ID}); err != nil {
				return err
			}
		}
	}
	return nil
}
