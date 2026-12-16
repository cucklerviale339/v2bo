package user

import (
	"context"
	"encoding/json"
	"fmt"

	"forest/go-api/internal/platform/addrutil"
)

// RouteReceipt is constructed from a completed response, not a prediction.
// No username, credentials, raw subscription or client address is stored.
type RouteReceipt struct {
	Node            string `json:"node"`
	Address         int64  `json:"address_id"`
	Group           int64  `json:"group_id"`
	Rule            int64  `json:"rule_id"`
	RelationVersion int64  `json:"relation_version"`
	Generation      int64  `json:"generation"`
	BindingVersion  int64  `json:"binding_version"`
	Epoch           int64  `json:"epoch"`
	InsiderVersion  int64  `json:"insider_version"`
	NodeVersion     int64  `json:"node_version"`
	Source          string `json:"source"`
	Host            string `json:"host"`
	Port            int64  `json:"port"`
	Precise         bool   `json:"precise"`
}

// Ambiguous responses still prove a physical address was returned. Keep those
// facts separate from the evidence used for a group's automatic decisions.
func (r RouteDecision) Receipt(precise bool) RouteReceipt {
	e := RouteReceipt{Epoch: r.Epoch, InsiderVersion: r.InsiderVersion, NodeVersion: r.NodeVersion,
		Host: NormalizeDispatchHost(r.Host), Port: r.Port, Source: "unknown"}
	if precise && !r.Unknown && r.Node != "" {
		e.Precise = true
		e.Node, e.Address, e.Group = r.Node, r.Address, r.Group
		e.Rule = r.Rule
		e.RelationVersion, e.Generation, e.BindingVersion = r.RelationVersion, r.Generation, r.BindingVersion
		e.Source = r.Source
	}
	return e
}

func (s *DBService) RecordRouteDelivery(ctx context.Context, userID int64, entries []RouteReceipt) error {
	if s == nil || s.db == nil {
		return ErrUnavailable
	}
	if len(entries) == 0 {
		return nil
	}
	if userID <= 0 {
		return fmt.Errorf("下发回执缺少账号")
	}
	deliveredAt := routeTime()
	selectedAt := deliveredAt
	t, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if t != nil {
		if t.owner != s || t.account != userID || t.routes == nil || t.selectedAt <= 0 {
			return fmt.Errorf("下发回执与请求快照不一致")
		}
		selectedAt = t.selectedAt
	}
	sample, _ := ctx.Value(clientDeliveryKey{}).(clientDelivery)
	var hint routeClientHint
	if sample.hint != nil {
		if t == nil || t.client != sample.hint {
			return fmt.Errorf("客户端样本与请求快照不一致")
		}
		hint = *sample.hint
		deliveredAt = sample.deliveredAt
	}
	for _, e := range entries {
		if !addrutil.IsIPOrHostname(e.Host) || e.Port <= 0 || e.Port > 65535 || e.Epoch <= 0 {
			return fmt.Errorf("下发回执地址、端口或版本无效")
		}
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	pending := s.pendingRouteIssue.Load()
	// Retain stale responses for history, but never credit them as current
	// proof. In particular, a delayed write must not cross an entitlement
	// reset between selection and delivery, even on a subsequent renewal.
	// A manual feedback assignment supersedes a prior ordinary receipt,
	// including unbound nodes, but never claims an independent endpoint.
	// The receipt, current client sample and exposure update are atomic.
	// A delayed response can never replace a newer completion in the same
	// second. Ambiguous nodes can still prove the client received a body.
	_, err = s.db.ExecContext(ctx, `WITH actual AS (
 SELECT * FROM jsonb_to_recordset($1::jsonb) AS x(
 node text,address_id int,group_id bigint,rule_id bigint,relation_version bigint,generation bigint,
 binding_version bigint,epoch bigint,insider_version bigint,node_version bigint,
 source text,host text,port integer,precise boolean)
), deferred_issue AS (
 UPDATE v2_entry_receipt_issue SET failure_at=GREATEST(failure_at,$4::bigint)
 WHERE id=1 AND $4::bigint>0
), recorded AS (
 INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,rule_id,relation_version,generation,
 binding_version,epoch,insider_version,node_version,source,host,port,delivered_at,precise)
 SELECT $2::bigint,x.node,x.address_id,x.group_id,x.rule_id,x.relation_version,x.generation,
 x.binding_version,x.epoch,x.insider_version,x.node_version,x.source,x.host,x.port,$3::bigint,
 x.precise AND EXISTS (SELECT 1 FROM v2_entry_routing state WHERE state.id=1 AND state.enabled
  AND state.epoch=x.epoch AND state.insider_version=x.insider_version AND state.node_version=x.node_version)
 AND $5::bigint<=$3::bigint AND NOT EXISTS(SELECT 1 FROM v2_entry_eligibility_cutoff c
   WHERE c.user_id=$2 AND c.changed_at>=$5)
 AND (x.source NOT IN ('default','group','feedback') OR
   (x.source='feedback') = (EXISTS(SELECT FROM v2_entry_feedback_member WHERE user_id=$2)
     AND NOT EXISTS(SELECT FROM v2_server_v2node v WHERE v.independent_entry AND 'v2node-'||v.id=x.node)))
 AND (x.source<>'feedback' OR (
   EXISTS(SELECT FROM v2_entry_feedback_member f
    JOIN v2_dispatch_investigation_group g ON g.id=f.group_id AND `+feedbackTargetSQL+`
    WHERE f.user_id=$2 AND f.group_id=x.group_id AND f.version=x.relation_version
     AND g.generation=x.generation AND lower(rtrim(g.host,'.'))=x.host
     AND $3>=f.updated_at AND $3>=g.epoch_at)
   AND ((x.address_id=0 AND x.binding_version=0 AND NOT EXISTS(
     SELECT FROM v2_node_address_binding b JOIN v2_node_address_group a ON a.id=b.address_group_id AND a.enabled=1
     WHERE b.server_type||'-'||b.server_id=x.node))
    OR (x.address_id>0 AND EXISTS(
     SELECT FROM v2_node_address_binding b JOIN v2_node_address_group a ON a.id=b.address_group_id AND a.enabled=1
     WHERE b.address_group_id=x.address_id AND b.version=x.binding_version AND b.server_type||'-'||b.server_id=x.node)))))
 AND (x.source<>'default' OR x.address_id=0 OR EXISTS(
   SELECT 1 FROM v2_node_address_binding b
   LEFT JOIN v2_entry_assignment a ON a.user_id=$2 AND a.address_id=b.address_group_id
   WHERE b.address_group_id=x.address_id AND b.version=x.binding_version
     AND b.server_type||'-'||b.server_id=x.node AND (a.group_id IS NULL
      OR a.default_hosts<>'' AND NOT (x.host=ANY(string_to_array(a.default_hosts,','))))
     AND COALESCE(a.version,0)=x.relation_version))
 AND (x.source<>'group' OR EXISTS(
   SELECT 1 FROM v2_entry_assignment a
   JOIN v2_dispatch_investigation_group g ON g.id=a.group_id AND g.active AND g.address_id=a.address_id
     AND g.route_scope='business' AND lower(rtrim(COALESCE(NULLIF(g.temporary_host,''),g.host),'.'))=x.host
   JOIN v2_node_address_binding b ON b.address_group_id=a.address_id AND b.version=x.binding_version
     AND b.server_type||'-'||b.server_id=x.node
   WHERE a.user_id=$2 AND a.group_id=x.group_id AND a.address_id=x.address_id
     AND a.version=x.relation_version AND g.generation=x.generation
     AND $3>=a.updated_at AND $3>=g.epoch_at))
 FROM actual x WHERE EXISTS(SELECT 1 FROM v2_user u WHERE u.id=$2
  AND ($6::text='' OR COALESCE(u.created_at,0)=$9::bigint))
 RETURNING id,host,epoch
), sampled AS (
 INSERT INTO v2_entry_client_sample AS prior
  (user_id,epoch,delivered_at,completed_ns,receipt_id,channel,user_agent)
 SELECT $2::bigint,r.epoch,$3::bigint,$7::bigint,r.id,$6::text,$8::text
 FROM recorded r JOIN v2_entry_routing state ON state.id=1 AND state.enabled AND state.epoch=r.epoch
 WHERE $6::text<>'' AND r.epoch=$10::bigint AND state.switched_at<=$5 AND $5<=$3
  AND NOT EXISTS(SELECT FROM v2_entry_eligibility_cutoff c WHERE c.user_id=$2 AND c.changed_at>=$5)
 ORDER BY r.id DESC LIMIT 1
 ON CONFLICT(user_id) DO UPDATE SET epoch=EXCLUDED.epoch,delivered_at=EXCLUDED.delivered_at,
  completed_ns=EXCLUDED.completed_ns,receipt_id=EXCLUDED.receipt_id,
  channel=EXCLUDED.channel,user_agent=EXCLUDED.user_agent
 WHERE (prior.epoch,prior.delivered_at,prior.completed_ns,prior.receipt_id)
     < (EXCLUDED.epoch,EXCLUDED.delivered_at,EXCLUDED.completed_ns,EXCLUDED.receipt_id)
)
INSERT INTO v2_dispatch_host_exposure(host,user_id,first_at,last_at)
SELECT DISTINCT host,$2::bigint,$3::bigint,$3::bigint FROM recorded ORDER BY host
ON CONFLICT(host,user_id) DO UPDATE SET first_at=LEAST(v2_dispatch_host_exposure.first_at,EXCLUDED.first_at),
 last_at=GREATEST(v2_dispatch_host_exposure.last_at,EXCLUDED.last_at)`, string(raw), userID, deliveredAt, pending, selectedAt,
		sample.channel, sample.completedNS, hint.ua, hint.created, hint.epoch)
	if err == nil && pending > 0 {
		s.pendingRouteIssue.CompareAndSwap(pending, 0)
	}
	return err
}

func (s *DBService) MarkRouteDeliveryFailure(ctx context.Context) error {
	if s == nil || s.db == nil {
		return ErrUnavailable
	}
	at := routeTime()
	// A failed receipt and its gap marker may hit the same short database
	// outage. Preserve the newest gap for the next successful receipt write.
	for pending := s.pendingRouteIssue.Load(); pending < at; pending = s.pendingRouteIssue.Load() {
		if s.pendingRouteIssue.CompareAndSwap(pending, at) {
			break
		}
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO v2_entry_receipt_issue(id,failure_at) VALUES (1,$1)
 ON CONFLICT (id) DO UPDATE SET failure_at=GREATEST(v2_entry_receipt_issue.failure_at,EXCLUDED.failure_at)`, at)
	if err == nil {
		s.pendingRouteIssue.CompareAndSwap(at, 0)
	}
	return err
}
