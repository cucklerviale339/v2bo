package admin

import (
	"context"
	"database/sql"
	"fmt"

	"forest/go-api/internal/platform/postgres"
	u "forest/go-api/internal/user"
)

// Confirmation and unresolved historical evidence are independent of current
// subscription eligibility. They never become a route to automatic promotion.
const autoUnrestricted = ` NOT EXISTS(SELECT FROM v2_entry_restriction b WHERE b.user_id=m.user_id AND b.released_at=0)
 AND NOT EXISTS(SELECT FROM v2_entry_feedback_member f WHERE f.user_id=m.user_id)
 AND NOT EXISTS(SELECT FROM v2_dispatch_risk_member rm JOIN v2_dispatch_risk_case rc ON rc.event_id=rm.event_id
 WHERE rm.user_id=m.user_id AND rc.resolved_event_id=0 AND rm.cleared_event_id=0) `

type autoReceipt struct {
	User, Version, Binding, Port, First int64
	Node                                string
}

// Only the lookup key uses a common port for a randomized node. The evidence
// and its digest always retain the actual delivered port, including on retry.
func (g *autoGroup) receiptKey(r autoReceipt) autoReceipt {
	r.First = 0
	if bounds, ok := g.randomPorts[r.Node]; ok && r.Port >= bounds[0] && r.Port <= bounds[1] {
		r.Port = bounds[0]
	}
	return r
}

type autoReceiptSample struct {
	at, port int64
}

// A visible lower-layer assignment is insufficient. Match a concrete node the
// user can receive now, with the same binding, membership and routing versions.
func autoCurrentUser(g autoGroup, decisions []u.RouteDecision, r autoReceipt, reception bool) bool {
	_, ok := currentAutoWitness(g, decisions, r, nil, reception)
	return ok
}

// Most accounts need only the first indexed receipt. For a changed client or
// node permission, the first proof may no longer be visible. The alternate
// index uses the same full account, relation, binding, node and port identity.
func currentAutoWitness(g autoGroup, decisions []u.RouteDecision, first autoReceipt, alternates map[autoReceipt]autoReceiptSample, reception bool) (autoReceipt, bool) {
	selected := false
	var best autoReceipt
	for _, d := range decisions {
		if d.Replacement || d.Source == "feedback" {
			return autoReceipt{}, false
		}
		if d.Address != g.Address || d.Source == "extra" {
			continue
		}
		if d.User <= 0 || d.Unknown || d.Host == "" || d.BindingVersion <= 0 || d.Epoch != g.Epoch ||
			d.NodeVersion != g.NodeVersion || d.InsiderVersion != g.GlobalVersion || d.Source == "insider" {
			return autoReceipt{}, false
		}
		if reception {
			if d.Source == "default" && d.Group == 0 && d.RelationVersion == 0 {
				selected = true
			}
			continue
		}
		if d.Source != "group" || d.Group != g.ID || d.Host != g.Host || d.Generation != g.Generation {
			continue
		}
		if d.RelationVersion <= 0 || d.Port <= 0 || d.Port > 65535 || d.Node == "" {
			continue
		}
		r := autoReceipt{User: d.User, Node: d.Node, Version: d.RelationVersion, Binding: d.BindingVersion, Port: d.Port}
		if alternates == nil {
			if g.receiptKey(r) != g.receiptKey(first) {
				continue
			}
			r = first
		} else {
			sample, ok := alternates[g.receiptKey(r)]
			if !ok {
				continue
			}
			r.First, r.Port = sample.at, sample.port
		}
		if !selected || r.First < best.First || r.First == best.First && r.Node < best.Node {
			best = r
		}
		selected = true
	}
	return best, selected
}

func (s *DBService) autoReception(ctx context.Context, tx *sql.Tx, g autoGroup, at int64) (*RouteCommand, error) {
	// No assignment row is materially different from an explicit release. A
	// renewal, unban, pre-cutover account, or re-arm cannot manufacture a first.
	type qualification struct{ User, Created, At int64 }
	qualifications := map[int64]qualification{}
	var ids []int64
	err := scanRouteRows(ctx, tx, `SELECT m.user_id,m.registered_at,m.qualified_at FROM v2_entry_first_qualification m
   JOIN v2_user u ON u.id=m.user_id AND u.created_at=m.registered_at
   WHERE m.epoch=$1 AND NOT m.cancelled AND m.registered_at>$2 AND m.qualified_at>=m.registered_at AND m.qualified_at<=$3
   AND m.plan_id>0 AND m.plan_id=u.plan_id AND (m.expires_at<=0 OR m.expires_at>$3)
   AND m.expires_at=COALESCE(u.expired_at,0)
   AND NOT EXISTS(SELECT FROM v2_entry_eligibility_cutoff x WHERE x.user_id=m.user_id AND x.changed_at>m.qualified_at)
   AND NOT EXISTS(SELECT FROM v2_entry_assignment a WHERE a.address_id=$4 AND a.user_id=m.user_id)
   AND `+autoUnrestricted+` ORDER BY m.qualified_at,m.user_id`, func(row *sql.Rows) error {
		var q qualification
		if e := row.Scan(&q.User, &q.Created, &q.At); e != nil {
			return e
		}
		ids = append(ids, q.User)
		qualifications[q.User] = q
		return nil
	}, g.Epoch, max(g.Armed, g.Since, g.ReceiverSince), at, g.Address)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	var selected []int64
	var proof []qualification
	err = u.VisitRouteDecisions(ctx, tx, at, ids, nil, func(uid int64, ds []u.RouteDecision) {
		if len(selected) < 1000 && autoCurrentUser(g, ds, autoReceipt{}, true) {
			selected = append(selected, uid)
			proof = append(proof, qualifications[uid])
		}
	})
	if err != nil || len(selected) == 0 {
		return nil, err
	}
	return &RouteCommand{Action: "move", Target: g.ID, Users: selected,
		Note: "新账号首次开通有效套餐，按本范围接收设置分配", Evidence: entryDigest(proof)}, nil
}

func scanAutoWitnesses(ctx context.Context, tx *sql.Tx, g autoGroup, from, until int64, retry []int64, visit func(autoReceipt)) error {
	args := []any{g.Address, g.ID, g.Generation, g.Epoch, g.GlobalVersion, g.NodeVersion, g.Host, from, until}
	restrict := ""
	when := "r.delivered_at"
	pick := " ORDER BY r.delivered_at,r.id LIMIT 1"
	if retry != nil {
		if len(retry) == 0 {
			return nil
		}
		restrict = " AND m.user_id=ANY($10::bigint[])"
		args = append(args, retry)
		when = "min(r.delivered_at) AS delivered_at"
		pick = " GROUP BY r.binding_version,r.port,r.node"
	}
	// Resolve restrictions once per current member, never once per historical
	// response. Both passes use exactly the same eligibility and version checks.
	return scanRouteRows(ctx, tx, `WITH members AS MATERIALIZED (
   SELECT m.user_id,m.version,greatest(m.updated_at,$8::bigint,
    (SELECT failure_at+1 FROM v2_entry_receipt_issue WHERE id=1),
    COALESCE(x.changed_at,0)+1,`+investigationRiskReleasedAt+`+1,
    COALESCE((SELECT max(released_at) FROM v2_entry_restriction WHERE user_id=m.user_id),0)+1) AS starts
   FROM v2_entry_assignment m LEFT JOIN v2_entry_eligibility_cutoff x ON x.user_id=m.user_id
   WHERE m.address_id=$1 AND m.group_id=$2 AND m.updated_at<=$9 AND `+autoUnrestricted+restrict+`
  ) SELECT m.user_id,m.version,proof.binding_version,proof.port,proof.delivered_at,proof.node
  FROM members m CROSS JOIN LATERAL (
    SELECT r.binding_version,r.port,`+when+`,r.node
    FROM v2_entry_receipt r JOIN v2_node_address_binding b
     ON b.address_group_id=r.address_id AND b.version=r.binding_version AND r.node=b.server_type||'-'||b.server_id::text
    WHERE r.precise AND r.source='group' AND r.address_id=$1 AND r.group_id=$2 AND r.generation=$3
     AND r.user_id=m.user_id AND r.relation_version=m.version AND r.port BETWEEN 1 AND 65535
     AND r.epoch=$4 AND r.insider_version=$5 AND r.node_version=$6 AND r.host=$7
     AND r.delivered_at BETWEEN m.starts AND $9
    `+pick+`
  ) proof
  WHERE m.starts<=$9 AND EXISTS(SELECT FROM v2_entry_receipt_issue WHERE id=1)`, func(row *sql.Rows) error {
		var r autoReceipt
		if err := row.Scan(&r.User, &r.Version, &r.Binding, &r.Port, &r.First, &r.Node); err != nil {
			return err
		}
		visit(r)
		return nil
	}, args...)
}

func autoReceiptUsers(ctx context.Context, tx *sql.Tx, g autoGroup, at, from, until int64) ([]int64, string, error) {
	if from <= 0 || until < from || until > at {
		return nil, "", nil
	}
	receipts := map[int64]autoReceipt{}
	err := scanAutoWitnesses(ctx, tx, g, from, until, nil, func(r autoReceipt) { receipts[r.User] = r })
	if err != nil || len(receipts) == 0 {
		return nil, "", err
	}
	validated := map[int64]autoReceipt{}
	var retry []int64
	err = u.VisitRouteDecisions(ctx, tx, at, sortedRouteKeys(receipts), nil, func(uid int64, ds []u.RouteDecision) {
		if r := receipts[uid]; autoCurrentUser(g, ds, r, false) {
			validated[uid] = r
			return
		}
		for _, d := range ds {
			if d.Source == "group" && d.Group == g.ID && d.Address == g.Address && !d.Unknown {
				retry = append(retry, uid)
				break
			}
		}
	})
	if err != nil {
		return nil, "", err
	}
	// Only ambiguous accounts pay for a per-node lookup. Keep at most one
	// batch of endpoint proofs in memory, independent of receipt retention.
	for len(retry) > 0 {
		batch := retry[:min(256, len(retry))]
		retry = retry[len(batch):]
		alternates := map[autoReceipt]autoReceiptSample{}
		err = scanAutoWitnesses(ctx, tx, g, from, until, batch, func(r autoReceipt) {
			key := g.receiptKey(r)
			if prev, ok := alternates[key]; !ok || r.First < prev.at || r.First == prev.at && r.Port < prev.port {
				alternates[key] = autoReceiptSample{at: r.First, port: r.Port}
			}
		})
		if err != nil {
			return nil, "", err
		}
		err = u.VisitRouteDecisions(ctx, tx, at, batch, nil, func(uid int64, ds []u.RouteDecision) {
			if r, ok := currentAutoWitness(g, ds, autoReceipt{}, alternates, false); ok && r.User == uid {
				validated[uid] = r
			}
		})
		if err != nil {
			return nil, "", err
		}
	}
	selected := sortedRouteKeys(validated)
	proof := make([]autoReceipt, 0, len(selected))
	for _, uid := range selected {
		proof = append(proof, validated[uid])
	}
	return selected, entryDigest(proof), nil
}

func promotionWindow(role string) (string, int64) {
	switch role {
	case "ordinary":
		return "stable", stableObserveSeconds
	case "stable":
		return "whitelist", whitelistObserveSeconds
	default:
		return "", 0
	}
}

func (s *DBService) autoPromotion(ctx context.Context, tx *sql.Tx, g autoGroup, cp routeCheckpoint, at int64) (*RouteCommand, string, error) {
	role, duration := promotionWindow(g.Role)
	if role == "" {
		return nil, "", nil
	}
	if g.promotion.reason(g.Role) != "" {
		// The board reads the live policy separately. Storing a pause in the
		// last health checkpoint would keep reporting it after a resume.
		return nil, "", nil
	}
	if cp.From <= 0 || cp.Checked-cp.From < duration {
		return nil, "持续观察中，等待稳定时间达标", nil
	}
	issue, err := postgres.ReadDispatchRiskHistoryIssue(ctx, tx)
	if err != nil {
		return nil, "", err
	}
	if issue != nil {
		return nil, fmt.Sprintf("筛选历史事件 #%d 待修复，暂缓自动晋级", issue.EventID), nil
	}
	// A first successful response starts the individual's timer. Joining a group
	// that was already healthy for days cannot promote a new member immediately.
	ids, proof, err := autoReceiptUsers(ctx, tx, g, at, cp.From, cp.Checked-duration)
	if err != nil {
		return nil, "", err
	}
	if len(ids) > 0 {
		// Evidence-based confirmations survive later manual moves. The legacy
		// review hold belongs to the person, not to a particular source group.
		var allowed []int64
		err = scanRouteRows(ctx, tx, `SELECT m.user_id FROM unnest($1::bigint[]) AS m(user_id)
 WHERE NOT `+investigationRiskBlocked+` ORDER BY m.user_id`, func(row *sql.Rows) error {
			var id int64
			if err := row.Scan(&id); err != nil {
				return err
			}
			allowed = append(allowed, id)
			return nil
		}, ids)
		if err != nil {
			return nil, "", err
		}
		if len(allowed) == 0 {
			return nil, "已达到时长的成员仍有历史确认或复核限制，不自动晋级", nil
		}
		ids = allowed
	}
	if len(ids) == 0 {
		days := "三天"
		if role == "whitelist" {
			days = "七天"
		}
		return nil, "入口已稳定，等待成员在当前配置和归属下的实际下发记录满" + days, nil
	}
	var targets []autoGroup
	err = scanRouteRows(ctx, tx, `SELECT g.id,g.host,g.revision,g.generation,g.epoch_at`+eligibleAutoGroups+`
  AND g.address_id=$1 AND g.lifecycle_role=$2 AND g.policy='smart' AND g.id<>$3 ORDER BY g.id`, func(row *sql.Rows) error {
		var target autoGroup
		if err := row.Scan(&target.ID, &target.Host, &target.Revision, &target.Generation, &target.Since); err != nil {
			return err
		}
		targets = append(targets, target)
		return nil
	}, g.Address, role, g.ID)
	if err != nil {
		return nil, "", err
	}
	c := &RouteCommand{Group: g.ID, Users: ids, Note: "本轮连续稳定满三天，按个人实际下发记录转入稳定组"}
	if role == "whitelist" {
		c.Note = "稳定组入口连续正常满七天，按个人实际下发记录转入老实人组"
	}
	var inventory map[string][]routeEndpoint
	if len(targets) > 0 {
		inventory, err = s.routeEndpointIndex(ctx, tx, at, false)
		if err != nil {
			return nil, "", err
		}
	}
nextTarget:
	for _, target := range targets {
		checks := inventory[routeHealthHost(target.Host)]
		if primaryHealth(checks).Status != "healthy" {
			continue
		}
		for _, d := range checks {
			if d.Reported <= max(target.Since, g.Armed) {
				continue nextTarget
			}
		}
		c.Action = "move"
		c.Target = target.ID
		c.Evidence = entryDigest([]any{cp.Key, cp.From, proof, target, autoCheckIdentity(checks)})
		return c, "", nil
	}
	pool, err := s.autoAvailable(ctx, tx, 0, at, 1)
	if err != nil {
		return nil, "", err
	}
	if len(pool) == 0 {
		return nil, "暂无同范围健康接收组或检测正常的空闲备用地址", nil
	}
	c.Action = "promote"
	c.Host = pool[0].Host
	c.autoPoolPort = pool[0].Pool[0].Port
	c.Policy = role
	c.Evidence = entryDigest([]any{cp.Key, cp.From, proof, autoPoolIdentity(pool)})
	return c, "", nil
}
