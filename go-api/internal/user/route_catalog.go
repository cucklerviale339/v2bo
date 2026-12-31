package user

import (
	"context"
	"database/sql"
	"fmt"

	"forest/go-api/internal/platform/addrutil"
)

func withRouteRead(ctx context.Context, q DispatchQueryer, read func(DispatchQueryer) error) error {
	db, ok := q.(*sql.DB)
	if !ok {
		return read(q)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// VisitRouteDecisions streams eligible users on an active site in ascending
// order. Decisions retain all private evidence and are valid only during
// the callback. Do not retain the slice or persist results on any error.
// nil IDs selects all users, an explicit empty list selects none.
func VisitRouteDecisions(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string, visit func(int64, []RouteDecision)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ids != nil && len(ids) == 0 {
		return nil
	}
	if visit == nil {
		return fmt.Errorf("未提供下发结果处理方法")
	}
	return withRouteRead(ctx, q, func(q DispatchQueryer) error {
		return streamRouteDecisions(ctx, q, at, ids, ua, visit)
	})
}

func visitRoutes(ctx context.Context, q DispatchQueryer, at int64, visit func(int64, []RouteDecision)) error {
	return streamRouteDecisions(ctx, q, at, nil, nil, visit)
}

func streamRouteDecisions(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string, visit func(int64, []RouteDecision)) error {
	active, versions, err := readRoutingVersions(ctx, q)
	if err != nil {
		return err
	}
	if !active {
		return fmt.Errorf("下发模式已更改，请重新读取")
	}
	nodes, err := routeNodeList(ctx, q)
	if err != nil {
		return err
	}
	d := &routeDataset{now: at, nodes: nodes, versions: versions}
	if err := d.load(ctx, q, ids, ua, routeReport, false); err != nil {
		return err
	}
	buf := make([]RouteDecision, 0, len(nodes))
	for _, account := range d.accounts {
		if err := ctx.Err(); err != nil {
			return err
		}
		buf, err = d.decide(account, buf[:0])
		if err != nil {
			return err
		}
		visit(account.ID, buf)
	}
	return ctx.Err()
}

// IsPrivateRouteSource identifies global overrides and their additional links
// in scoped routing. They remain visible in individual delivery records.
func IsPrivateRouteSource(source string) bool {
	return source == "insider" || source == "extra"
}

type routeInventory struct {
	entries    map[string]*dispatchOwnership
	members    map[int64]InvestigationMembers
	groupNames map[int64]string
	nodeNames  map[string]string
}

func newRouteInventory() *routeInventory {
	return &routeInventory{entries: map[string]*dispatchOwnership{}, members: map[int64]InvestigationMembers{},
		groupNames: map[int64]string{}, nodeNames: map[string]string{}}
}

func (c *routeInventory) add(host, source string, id int64) {
	if host == "" {
		return
	}
	v := c.entries[host]
	if v == nil {
		v = &dispatchOwnership{sources: map[string]struct{}{}}
		c.entries[host] = v
	}
	v.sources[source] = struct{}{}
	// Decisions are visited in ascending account order. Several nodes with
	// the same endpoint count only once, even across address groups.
	if id <= 0 {
		return
	}
	if len(v.spans) > 0 {
		last := &v.spans[len(v.spans)-1]
		if last.end == id {
			return
		}
		if last.end == id-1 {
			last.end = id
			return
		}
	}
	v.spans = append(v.spans, dispatchSpan{id, id})
}

func (c *routeInventory) observe(id int64, routes []RouteDecision) {
	for _, r := range routes {
		if r.Unknown || r.Host == "" {
			continue
		}
		// Insider overrides and their extra links are not monitor targets.
		switch r.Source {
		case "group", "feedback":
			m := c.members[r.Group]
			if m.IDs == nil {
				m = InvestigationMembers{Host: r.Host, IDs: map[int64]bool{}}
				c.members[r.Group] = m
			}
			m.IDs[id] = true
			if c.groupNames[r.Group] == "" {
				c.groupNames[r.Group] = routeMonitorGroupName(r.Group, r.Source == "feedback")
			}
			c.add(r.Host, c.groupNames[r.Group], id)
		case "default":
			if c.nodeNames[r.Node] == "" {
				c.nodeNames[r.Node] = "节点管理 " + r.Node
			}
			c.add(r.Host, c.nodeNames[r.Node], id)
		}
	}
}

func routeMonitorGroupName(id int64, feedback bool) string {
	if feedback {
		return fmt.Sprintf("反馈组 #%d", id)
	}
	return fmt.Sprintf("谁是卧底 #%d", id)
}

// Preserve monitored destinations during maintenance and while a group has
// no current eligible recipient. Never infer members from a shared address.
func routeCatalog(ctx context.Context, q DispatchQueryer) ([]DispatchEntry, map[int64]InvestigationMembers, error) {
	c := newRouteInventory()
	err := withRouteRead(ctx, q, func(q DispatchQueryer) error {
		rows, err := q.QueryContext(ctx, `SELECT id,host,temporary_host,route_scope='global' FROM v2_dispatch_investigation_group g
WHERE (active AND route_scope='business' AND address_id>0) OR (`+feedbackTargetSQL+`) ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var regular, temporary string
			var feedback bool
			if err := rows.Scan(&id, &regular, &temporary, &feedback); err != nil {
				return err
			}
			regular, temporary = NormalizeDispatchHost(regular), NormalizeDispatchHost(temporary)
			if !addrutil.IsIPOrHostname(regular) || (temporary != "" && !addrutil.IsIPOrHostname(temporary)) {
				return fmt.Errorf("分组 #%d 的监控地址无效", id)
			}
			current := regular
			if temporary != "" {
				current = temporary
				c.add(regular, fmt.Sprintf("谁是卧底 #%d 原地址", id), 0)
			}
			c.groupNames[id] = routeMonitorGroupName(id, feedback)
			c.add(current, c.groupNames[id], 0)
			c.members[id] = InvestigationMembers{Host: current, IDs: map[int64]bool{}}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return visitRoutes(ctx, q, routeTime(), c.observe)
	})
	if err != nil {
		return nil, nil, err
	}
	return dispatchOwnershipEntries(c.entries), c.members, nil
}

func routeSubscriptionCounts(ctx context.Context, q DispatchQueryer, at int64, capture *[]EntryRoute, omitted map[int64]string, selected map[int64]bool) (int, map[int64]map[int64]bool, error) {
	total := 0
	byGroup := map[int64]map[int64]bool{}
	err := withRouteRead(ctx, q, func(q DispatchQueryer) error {
		return visitRoutes(ctx, q, at, func(id int64, routes []RouteDecision) {
			total++
			if selected != nil && !selected[id] {
				return
			}
			count := 0
			reason := "当前没有可见节点"
			for _, r := range routes {
				if r.Unknown {
					reason = r.Reason
					continue
				}
				count++
				if r.Source == "group" || r.Source == "feedback" {
					if byGroup[r.Group] == nil {
						byGroup[r.Group] = map[int64]bool{}
					}
					byGroup[r.Group][id] = true
				}
				if capture != nil {
					*capture = append(*capture, EntryRoute{User: id, Address: r.Address, Group: r.Group, Round: r.Generation, Node: r.Node, Host: r.Host, Version: r.RelationVersion, Reason: r.Reason, Private: IsPrivateRouteSource(r.Source)})
				}
			}
			if count == 0 && omitted != nil {
				omitted[id] = reason
			}
		})
	})
	if err != nil {
		return 0, nil, err
	}
	return total, byGroup, nil
}
