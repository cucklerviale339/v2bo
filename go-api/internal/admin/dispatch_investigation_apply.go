package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	usersvc "forest/go-api/internal/user"
)

type investigationPartition struct {
	IDs     []int64 `json:"user_ids"`
	Kind    string  `json:"kind"`
	Host    string  `json:"host"`
	GroupID int64   `json:"group_id"`
	MergeID int64   `json:"merged_into,omitempty"`
	Name    string  `json:"name,omitempty"`
}

func lockInvestigationAddresses(ctx context.Context, tx *sql.Tx) error {
	tables := []string{"v2_insider_rule", "v2_node_address_rule", "v2_node_address_group", "v2_node_address_binding"}
	for _, kind := range []string{"shadowsocks", "vmess", "trojan", "tuic", "hysteria", "vless", "anytls", "v2node"} {
		tables = append(tables, "v2_server_"+kind)
	}
	_, err := tx.ExecContext(ctx, "LOCK TABLE "+strings.Join(tables, ",")+" IN SHARE ROW EXCLUSIVE MODE")
	return err
}

func (s *DBService) healthyObservation(ctx context.Context, tx *sql.Tx, g InvestigationGroup, groups []InvestigationGroup) (*InvestigationGroup, error) {
	held, err := investigationPromotionHeld(ctx, tx, g.ID)
	if err != nil || held {
		return nil, err
	}
	var port int64
	if err := tx.QueryRowContext(ctx, `SELECT check_port FROM v2_dispatch_monitor WHERE id=$1`, g.MonitorID).Scan(&port); err != nil {
		return nil, err
	}
	for _, v := range groups {
		if v.ID == g.ID || v.RootID != g.RootID || v.RouteScope != g.RouteScope || v.LifecycleRole != g.LifecycleRole || v.Policy != "smart" || v.Kind != "observation" || v.ManualOnly || len(v.UserIDs) == 0 || v.ReadyAt == 0 || v.ObservationRepairPending {
			continue
		}
		if v.RosterFrozen || (v.NormalSince > 0 && time.Now().Unix()-v.NormalSince >= stableObserveSeconds) {
			continue
		}
		held, err := investigationPromotionHeld(ctx, tx, v.ID)
		if err != nil {
			return nil, err
		}
		if held {
			continue
		}
		var otherPort int64
		if err := tx.QueryRowContext(ctx, `SELECT check_port FROM v2_dispatch_monitor WHERE id=$1`, v.MonitorID).Scan(&otherPort); err != nil {
			return nil, err
		}
		if port != otherPort {
			continue
		}
		key, states, fresh, err := investigationProbeConfig(ctx, tx, v.MonitorID)
		if err != nil {
			return nil, err
		}
		if !fresh || key != v.ConfigKey {
			continue
		}
		healthy := true
		for _, p := range states {
			if !p.Success || s.dispatchProbeResetBlocked(p.ProbeID) {
				healthy = false
				break
			}
			samples, e := investigationSamples(ctx, tx, p.dispatchSplitCandidate, v.EpochAt)
			if e != nil {
				return nil, e
			}
			if len(samples) < 2 || !samples[0].Success || !samples[1].Success || !dispatchPoolStateFresh(sql.NullInt64{Int64: samples[1].ReportedAt, Valid: true}, samples[0].ReportedAt, p.Interval, p.Timeout) {
				healthy = false
				break
			}
		}
		if healthy {
			return &v, nil
		}
	}
	return nil, nil
}

func (s *DBService) applyInvestigation(ctx context.Context, tx *sql.Tx, g InvestigationGroup, groups []InvestigationGroup, evidence investigationEvidence, before []usersvc.DispatchEntry, duration int64, finish func(string) error) error {
	// Address changes, pool consumption and the two automatic systems serialize
	// on the same advisory lock. Existing address writers are also table-locked.
	if err := lockInvestigationAddresses(ctx, tx); err != nil {
		return err
	}
	actual, members, err := usersvc.DispatchEntriesWithInvestigationMembersFrom(ctx, tx)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(before, actual) {
		return finish("下发规则发生变化，等待重新确认")
	}
	stored := g
	stored.UserIDs = append(append([]string{}, g.UserIDs...), g.ExcludedUserIDs...)
	current := currentInvestigationGroups([]InvestigationGroup{stored}, members)
	if len(current) != 1 || !reflect.DeepEqual(g.UserIDs, current[0].UserIDs) {
		return finish("分组实际成员发生变化，等待重新确认")
	}
	settings, err := readInvestigationSettings(ctx, tx, false)
	if err != nil {
		return err
	}
	inScope, err := investigationGroupInScope(ctx, tx, settings.Scope, g.RootID)
	if g.RouteScope == "global" {
		inScope = true
	}
	if err != nil {
		return err
	}
	if !inScope {
		return finish("不在当前生效范围，保留分组和地址，暂停自动处理")
	}
	feedback := editableFeedbackRoster(g)
	all := investigationGroupIDs(g)
	catalog := all
	accounts := newInvestigationDispatchAccounts(tx)
	direct := registrationRoot(g, members[g.ID])
	if direct {
		active, err := accounts.directUsers(ctx, g.Host, g.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(active, all) {
			return finish("节点直发名单已变化，等待同步后重新确认")
		}
	}
	if feedback {
		all, err = feedbackRecipients(ctx, tx, g)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			return finish("没有有效下发的反馈成员，未使用备用入口")
		}
	}
	pulled, recent, err := investigationPullsBefore(ctx, tx, g, all, evidence.First)
	if err != nil {
		return err
	}
	auditGroup := g
	if feedback {
		auditGroup = feedbackAuditGroup(g, all, pulled)
	}
	yes, no := investigationPullPartition(all, pulled)
	recentIDs, olderIDs := investigationPullPartition(yes, recent)
	if direct && !evidence.ReceiptsIncomplete {
		gap, err := registrationReceiptGap(ctx, tx, g, no, evidence.First)
		if err != nil {
			return err
		}
		if gap {
			evidence.ReceiptsIncomplete = true
			evidence.Warnings = append(evidence.Warnings, "直发回执早于名单同步，本轮仅整组切换")
		}
	}
	proof, err := s.investigationConfirmation(ctx, tx, g, evidence, before, pulled, accounts)
	if err != nil {
		return err
	}
	kind, parts := investigationPartitions(g, all, yes, no, recentIDs, olderIDs)
	role := g.LifecycleRole
	if role == "stable" {
		role = "ordinary"
	}
	whole := false
	failoverReason := ""
	switch {
	case g.Policy == "failover":
		whole = true
		kind = "recovered"
		failoverReason = "分组设置为仅故障转移，已整组切换备用入口"
	case evidence.ReceiptsIncomplete:
		whole = true
		kind = "recovered"
		failoverReason = "本轮拉取证据不完整，已整组切换备用入口"
	}
	if settings.LifecycleEnabled || g.RouteScope == "global" {
		// Split by the current dispatch roster. Historical IP exposure is
		// relevant to sole-recipient proof, not to transferring this group.
		if !whole && g.LifecycleRole != "whitelist" && evidence.Mode != "manual" {
			shared, err := hasOutsideDispatch(ctx, tx, g, before, accounts)
			if err != nil {
				return err
			}
			if shared {
				whole = true
				kind = "recovered"
				failoverReason = "当前入口实际仍下发给组外用户，已整组切换备用入口"
			}
		}
		if g.LifecycleRole == "whitelist" && g.Policy == "smart" {
			var count int64
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_dispatch_whitelist_fault w WHERE root_id=$1 AND confirmed_at>$2 AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_event e WHERE e.kind='server_restored' AND e.group_id=w.group_id AND (e.payload->>'generation')::bigint=w.generation AND e.first_failure_at=w.first_failure_at)`, g.RootID, time.Now().Unix()-86400).Scan(&count); err != nil {
				return err
			}
			if evidence.Mode != "manual" && count >= 1 && len(all) > 1 {
				kind = "whitelist_bisected"
				whole = false
				role = "review"
				mid := (len(all) + 1) / 2
				parts = []investigationPartition{{IDs: all[:mid], Kind: "candidate"}, {IDs: all[mid:], Kind: "candidate"}}
			} else {
				whole = true
				kind = "whitelist_failed_over"
			}
		} else if g.LifecycleRole == "review" && g.Policy == "smart" && !whole {
			role = "ordinary"
		}
	}
	if evidence.Mode == "observation_repair" {
		whole = true
		kind = "observation_repaired"
	}
	// Incomplete receipts cannot identify individual members, including
	// repeated incidents on a whitelist. Never partition on that basis.
	if evidence.Mode == "automatic" && evidence.ReceiptsIncomplete {
		whole = true
		kind = "recovered"
		failoverReason = "本轮拉取证据不完整，已整组切换备用入口"
		proof = nil
	}
	if whole {
		parts = []investigationPartition{{IDs: all, Kind: g.Kind}}
	}
	if proof != nil {
		// Sole recipient is established for the entire source round, not for
		// each recent/older partition. Non-recipients always get a healthy route.
		whole = false
		kind = "filtered"
		role = "ordinary"
		parts = []investigationPartition{{IDs: []int64{proof.UserID}, Kind: "confirmed", Host: g.Host}}
		if len(no) > 0 {
			parts = append(parts, investigationPartition{IDs: no, Kind: "observation"})
		}
	}
	temporary := entryOperationsAllowed() && evidence.Mode == "automatic" && kind == "recovered" && whole
	if temporary {
		failoverReason = strings.TrimSuffix(failoverReason, "已整组切换备用入口") + "整组临时切换，保留常用入口"
		role = g.LifecycleRole
	}
	primary := -1
	if feedback {
		primary = feedbackPrimary(parts)
	}
	for i := range parts {
		p := &parts[i]
		p.Name = investigationGroupName(p.Kind)
		if feedback {
			p.Name = "手动反馈 · " + p.Name
			if i == primary {
				p.Name = g.Name
			}
		}
		if role == "review" {
			p.Name = "老实人·复核"
		}
		if p.Kind == "confirmed" && proof != nil {
			p.Name = investigationGroupName(p.Kind)
			p.Host = g.Host
			continue
		}
		if !temporary && p.Kind == "observation" && (kind == "filtered" || kind == "recovered" || kind == "observation_repaired" || (kind == "no_pulls" && len(all) == 1)) && g.RouteScope == "business" && role == "ordinary" && g.Policy == "smart" {
			target, e := s.healthyObservation(ctx, tx, g, groups)
			if e != nil {
				return e
			}
			if target != nil {
				p.MergeID = target.ID
				p.Host = target.Host
				p.GroupID = target.ID
				p.Name = target.Name
			}
		}
	}
	narrowing, err := s.investigationRiskNarrowing(ctx, tx, g, groups, before, evidence, accounts)
	if err != nil {
		return err
	}
	needed := 0
	for _, p := range parts {
		if p.Host == "" {
			needed++
		}
	}
	refs, err := dispatchPoolReferences(ctx, tx)
	if err != nil {
		return err
	}
	candidate := dispatchSplitCandidate{ID: g.MonitorID, RequireGlobal: feedback}
	pool := []DispatchPoolSave{}
	if needed > 0 {
		pool, err = s.dispatchSplitPoolLimit(ctx, tx, refs, candidate, false, nil, needed)
		if err != nil {
			return err
		}
		if len(pool) < needed {
			// Confirmation is independent of spare capacity. Healthy siblings
			// start their clock now even while this branch waits for new IPs.
			if narrowing.Confirmed && len(yes) > 0 {
				var recorded bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM v2_dispatch_investigation_event WHERE group_id=$1 AND kind='branch_fault' AND payload->>'generation'=$2::bigint::text AND first_failure_at=$3)`, g.ID, g.Generation, evidence.First).Scan(&recorded); err != nil {
					return err
				}
				if !recorded {
					if err := investigationAudit(ctx, tx, g.RootID, g.ID, "branch_fault", evidence.First, map[string]any{"before": auditGroup, "generation": g.Generation, "pulled_ids": yes, "unpulled_ids": no, "evidence": evidence, "risk_narrowing": narrowing}); err != nil {
						return err
					}
				}
			}
			if feedback {
				return finish(fmt.Sprintf("手动反馈需要 %d 个同检测端口的健康空闲全站兼容 IP，当前可用 %d 个，未变更名单", needed, len(pool)))
			}
			return finish(fmt.Sprintf("等待 %d 个同检测端口的健康未占用备用 IP", needed))
		}
		pool = pool[:needed]
	}
	if feedback && evidence.Mode == "manual" {
		if evidence.feedbackPreview == "" {
			return finish("请先打开手动反馈详情，核对本轮分组预览")
		}
		if evidence.feedbackPreview != feedbackPreview(g, g.ConfigKey, all, pulled, recent, evidence) {
			return finish("反馈名单、拉取记录或探针已变化，请重新核对后触发")
		}
	}
	// Create FK bindings before taking pool row locks (probe reports use that
	// same order). Savepoint makes a waiting state an all-or-nothing operation.
	if _, err = tx.ExecContext(ctx, `SAVEPOINT investigation_apply`); err != nil {
		return err
	}
	now := time.Now().Unix()
	moves := map[int64]string{}
	attempt := func() error {
		if feedback {
			if e := confirmFeedbackRecipients(ctx, tx, g, all, evidence, pulled, recent); e != nil {
				return e
			}
		}
		trace, traceErr := captureEntryIncident(ctx, tx, g, all, evidence.First)
		if traceErr != nil {
			return traceErr
		}
		index := 0
		for i := range parts {
			p := &parts[i]
			monitor := g.MonitorID
			if p.Host == "" {
				p.Host = pool[index].IP
				index++
				var e error
				monitor, e = investigationCloneMonitor(ctx, tx, g.MonitorID, p.Host)
				if e != nil {
					return e
				}
			}
			if p.MergeID > 0 {
				if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET generation=generation+1,epoch_at=$2,ready_at=0,revision=revision+1,reason='新成员加入，按个人记录观察' WHERE id=$1`, p.MergeID, now); e != nil {
					return e
				}
			} else if temporary {
				p.GroupID, p.Name = g.ID, g.Name
				if e := startTemporaryFailover(ctx, tx, trace, monitor, p.Host, now, failoverReason); e != nil {
					return e
				}
			} else if i == primary {
				// Leave dormant/protected rows on the same group and keep the
				// editor URL valid. A new round prevents old receipts crossing IPs.
				p.GroupID = g.ID
				reason := "手动反馈已细分，等待新入口确认正常"
				if kind == "no_pulls" {
					reason = "本轮无人拉取，反馈名单不变，已更换入口"
				} else if whole {
					reason = "手动反馈整组切换，等待新入口确认正常"
				}
				if e := changeEntryHost(ctx, tx, g.ID, p.Host, monitor, now, reason); e != nil {
					return e
				}
				if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET kind=$2,observation_repair_pending=false,
 no_pull_count=no_pull_count+CASE WHEN $3::bool THEN 1 ELSE 0 END WHERE id=$1`, g.ID, p.Kind, kind == "no_pulls"); e != nil {
					return e
				}
			} else if kind == "no_pulls" || whole {
				p.GroupID = g.ID
				name := g.Name
				if g.LifecycleRole == "stable" && role != "stable" {
					name = investigationGroupName(g.Kind)
				}
				if kind == "no_pulls" && !strings.Contains(name, "无人拉取") {
					name += " · 无人拉取"
				}
				p.Name = name
				if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET name=$2,host=$3,monitor_id=$4,generation=generation+1,epoch_at=$5,ready_at=0,config_key='',normal_since=0,normal_checkpoints='{}',lifecycle_role=$6,revision=revision+1,observation_repair_pending=FALSE,no_pull_count=no_pull_count+CASE WHEN $7='no_pulls' THEN 1 ELSE 0 END,reason=CASE WHEN $7='no_pulls' THEN '本轮无人拉取，成员不变，已更换入口' ELSE '整组已切换健康备用入口' END WHERE id=$1`, g.ID, name, p.Host, monitor, now, role, kind); e != nil {
					return e
				}
			} else {
				name := investigationGroupName(p.Kind)
				if feedback {
					name = p.Name
				}
				if role == "review" && len(p.IDs) > 1 {
					name = "老实人·复核"
				}
				confirmed := p.Kind == "confirmed" && proof != nil
				if e := tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group(root_id,parent_id,legacy_root_id,name,kind,host,monitor_id,manual_only,epoch_at,created_at,reason,route_scope,lifecycle_role,policy,roster_frozen) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$9,$10,$11,$12,$13,$14) RETURNING id`, g.RootID, g.ID, g.LegacyRootID, name, p.Kind, p.Host, monitor, confirmed || feedback, now, map[bool]string{true: "入口健康后仅此用户在首次失败前成功拉取，已确认故障；仅人工操作", false: "等待新入口确认正常"}[confirmed], g.RouteScope, role, g.Policy, feedback).Scan(&p.GroupID); e != nil {
					return e
				}
				if confirmed {
					raw, _ := json.Marshal(proof)
					if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET confirmation_proof=$2 WHERE id=$1`, p.GroupID, string(raw)); e != nil {
						return e
					}
				}
			}
			if feedback {
				if p.GroupID != g.ID {
					selected := make(map[int64]bool, len(p.IDs))
					for _, id := range p.IDs {
						selected[id] = true
					}
					var rows []entryRelation
					for _, rel := range trace.Relations {
						if selected[rel.User] && rel.Origin == "*" {
							rows = append(rows, rel)
						}
					}
					if len(rows) != len(p.IDs) {
						return splitEditInvalid("反馈名单发生变化，未提交细分")
					}
					if e := transferEntryRows(ctx, tx, rows, p.GroupID, true); e != nil {
						return e
					}
				}
				for _, id := range p.IDs {
					moves[id] = p.Host
				}
				continue
			}
			raw, _ := json.Marshal(p.IDs)
			table := "v2_dispatch_investigation_member"
			if g.RouteScope == "global" {
				table = "v2_dispatch_global_member"
			}
			if _, e := tx.ExecContext(ctx, `UPDATE `+table+` SET group_id=$2 WHERE group_id=$1 AND user_id IN(SELECT value::bigint FROM jsonb_array_elements_text($3::jsonb))`, g.ID, p.GroupID, string(raw)); e != nil {
				return e
			}
			for _, id := range p.IDs {
				moves[id] = p.Host
			}
		}
		if feedback {
			for _, id := range catalog {
				if _, screened := moves[id]; !screened {
					moves[id] = parts[primary].Host
				}
			}
		}
		if needed > 0 {
			selected, e := s.dispatchSplitPoolLimit(ctx, tx, refs, candidate, true, pool, needed)
			if e != nil {
				return e
			}
			if len(selected) != needed {
				return fmt.Errorf("备用 IP 健康或占用状态发生变化")
			}
		}
		if !feedback && ((kind != "no_pulls" && !whole) || parts[0].MergeID > 0) {
			if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET active=FALSE,observation_repair_pending=FALSE,revision=revision+1,reason='本轮已完成筛选' WHERE id=$1`, g.ID); e != nil {
				return e
			}
		}
		if settings.LifecycleEnabled && g.LifecycleRole == "whitelist" && evidence.Mode != "manual" {
			if _, e := tx.ExecContext(ctx, `INSERT INTO v2_dispatch_whitelist_fault(root_id,group_id,generation,first_failure_at,confirmed_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, g.RootID, g.ID, g.Generation, evidence.First, now); e != nil {
				return e
			}
		}
		after, e := usersvc.DispatchEntriesFrom(ctx, tx)
		if e != nil {
			return e
		}
		if e = verifyInvestigationMove(before, after, g.Host, moves); e != nil {
			return e
		}
		if direct {
			if e = verifyRegistrationMove(ctx, tx, g.Host, all, moves); e != nil {
				return e
			}
		}
		if e = checkDispatchCapacity(ctx, tx); e != nil {
			return e
		}
		// Late results must not commit an action after the evidence changed.
		key, states, fresh, e := investigationProbeConfig(ctx, tx, g.MonitorID)
		if e != nil {
			return e
		}
		if key != g.ConfigKey || (evidence.Mode != "manual" && !fresh) {
			return fmt.Errorf("监控配置或新鲜证据发生变化")
		}
		for _, p := range parts {
			if p.MergeID > 0 {
				target, e := s.healthyObservation(ctx, tx, g, groups)
				if e != nil {
					return e
				}
				if target == nil || target.ID != p.MergeID {
					return fmt.Errorf("目标观察入口健康状态发生变化")
				}
			}
		}
		if evidence.Mode != "manual" && evidence.Mode != "observation_repair" {
			shared, e := s.relatedEntryFailure(ctx, tx, g.MonitorID, states)
			if e != nil {
				return e
			}
			if shared {
				return fmt.Errorf("疑似共同故障，监控证据已变化，暂停细分")
			}
			latestEvidence, reason, e := s.investigationEvidenceWithDuration(ctx, tx, g, states, before, duration)
			if e != nil {
				return e
			}
			if reason != "" {
				return fmt.Errorf("%s", reason)
			}
			if latestEvidence.First != evidence.First {
				return fmt.Errorf("故障起点发生变化，已取消本次处理")
			}
			if latestEvidence.ReceiptsIncomplete && !whole && kind != "whitelist_bisected" {
				return fmt.Errorf("拉取证据发生变化，已取消本次筛选")
			}
		}
		if g.LegacyRootID > 0 {
			if _, e = tx.ExecContext(ctx, `INSERT INTO v2_dispatch_auto_split_cooldown(root_group_id,last_success_at) VALUES($1,$2) ON CONFLICT(root_group_id) DO UPDATE SET last_success_at=GREATEST(EXCLUDED.last_success_at,v2_dispatch_auto_split_cooldown.last_success_at)`, g.LegacyRootID, now); e != nil {
				return e
			}
		}
		// Never reuse the planning phase's account snapshot for final checks.
		latestAccounts := newInvestigationDispatchAccounts(tx)
		if proof != nil {
			latest, e := s.investigationConfirmation(ctx, tx, g, evidence, before, pulled, latestAccounts)
			if e != nil {
				return e
			}
			if latest == nil {
				return fmt.Errorf("实锤证据发生变化，本轮未修改")
			}
		}
		if narrowing.Confirmed {
			latest, err := s.investigationRiskNarrowing(ctx, tx, g, groups, before, evidence, latestAccounts)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(latest, narrowing) {
				if evidence.Mode != "manual" {
					return fmt.Errorf("分支故障或正常对照发生变化，本轮未修改")
				}
				// Keep the administrator's fixed receipt cutoff. Changed probe
				// evidence cancels sibling release, not the manual partition.
				narrowing.Confirmed = false
				narrowing.HealthyGroups = []int64{}
			}
		}
		reason := map[string]string{
			"filtered":              "按首次失败前120分钟及本轮实际拉取记录筛选；实锤另核验入口本轮唯一拉取证据",
			"bisected":              "全部拉取过且属于同一时间类别，按实际人数二分",
			"no_pulls":              "无人拉取，成员不变",
			"recovered":             failoverReason,
			"observation_repaired":  "补完历史误标单人组的健康观察入口分配",
			"whitelist_failed_over": "按老实人组故障转移策略保留成员并切换备用入口",
			"whitelist_bisected":    "老实人组24小时内再次确认故障，按成员二分",
		}[kind]
		if feedback && kind == "filtered" {
			reason = "手动反馈按本轮实际拉取记录细分，名单仍由人工维护"
			if len(parts) == 1 {
				reason = "手动反馈仅一名有效成员，换址后继续观察，名单仍由人工维护"
			}
		}
		if e = investigationAudit(ctx, tx, g.RootID, g.ID, kind, evidence.First, map[string]any{"before": auditGroup, "pulled_ids": yes, "recent_ids": recentIDs, "older_ids": olderIDs, "recent_window_minutes": 120, "unpulled_ids": no, "partitions": parts, "evidence": evidence, "risk_narrowing": narrowing, "confirmation": proof, "reason": reason}); e != nil {
			return e
		}
		if e = recordEntryIncident(ctx, tx, trace, parts, now); e != nil {
			return e
		}
		if temporary {
			return auditTemporaryFailover(ctx, tx, trace, parts[0].Host, now)
		}
		return nil
	}
	if err = attempt(); err != nil {
		if _, e := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT investigation_apply`); e != nil {
			return e
		}
		return finish("本轮未修改：" + err.Error())
	}
	if _, err = tx.ExecContext(ctx, `RELEASE SAVEPOINT investigation_apply`); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		s.invalidateDispatchCatalog()
	}
	return err
}

// Project the expected ownership of every host, including unaffected IDs and
// unrelated nodes, rather than merely asserting the new group's own members.
func verifyInvestigationMove(before, after []usersvc.DispatchEntry, old string, moves map[int64]string) error {
	expected := map[string][]splitEditSpan{}
	for _, e := range before {
		expected[e.Host] = splitEntrySpans(e)
	}
	for id, host := range moves {
		if host == old {
			continue
		}
		left := []splitEditSpan{}
		for _, sp := range expected[old] {
			if id < sp.a || id > sp.b {
				left = append(left, sp)
				continue
			}
			if sp.a < id {
				left = append(left, splitEditSpan{sp.a, id - 1})
			}
			if id < sp.b {
				left = append(left, splitEditSpan{id + 1, sp.b})
			}
		}
		expected[old] = left
		expected[host] = append(expected[host], splitEditSpan{id, id})
	}
	canonical := func(m map[string][]splitEditSpan) map[string][]splitEditSpan {
		out := map[string][]splitEditSpan{}
		for host, spans := range m {
			sort.Slice(spans, func(i, j int) bool { return spans[i].a < spans[j].a })
			merged := []splitEditSpan{}
			for _, sp := range spans {
				if len(merged) > 0 && (sp.a <= merged[len(merged)-1].b || sp.a-1 == merged[len(merged)-1].b) {
					merged[len(merged)-1].b = max(merged[len(merged)-1].b, sp.b)
				} else {
					merged = append(merged, sp)
				}
			}
			if len(merged) > 0 {
				out[host] = merged
			}
		}
		return out
	}
	got := map[string][]splitEditSpan{}
	for _, e := range after {
		got[e.Host] = splitEntrySpans(e)
	}
	if !reflect.DeepEqual(canonical(expected), canonical(got)) {
		return fmt.Errorf("实际下发与预期分组不一致，已回滚全部改动")
	}
	return nil
}

// All screening paths share the same boundary and partition rules. A manual
// preview must not create an incident or consume a standby address.
func investigationPartitions(g InvestigationGroup, all, yes, no, recentIDs, olderIDs []int64) (string, []investigationPartition) {
	kind := "filtered"
	parts := []investigationPartition{}
	switch {
	case len(yes) == 0:
		kind = "no_pulls"
		parts = append(parts, investigationPartition{IDs: all, Kind: g.Kind})
	case len(all) == 1:
		// A previous non-recipient is eligible for screening in a later round.
		// There is one recipient to isolate, not two halves (one empty).
		groupKind := "candidate"
		if len(recentIDs) > 0 {
			groupKind = "recent"
		}
		parts = append(parts, investigationPartition{IDs: all, Kind: groupKind})
	case len(no) == 0 && (len(recentIDs) == 0 || len(olderIDs) == 0):
		kind = "bisected"
		mid := (len(all) + 1) / 2
		groupKind := "candidate"
		if len(recentIDs) > 0 {
			groupKind = "recent"
		}
		parts = append(parts, investigationPartition{IDs: all[:mid], Kind: groupKind}, investigationPartition{IDs: all[mid:], Kind: groupKind})
	default:
		for _, p := range []investigationPartition{{IDs: recentIDs, Kind: "recent"}, {IDs: olderIDs, Kind: "candidate"}, {IDs: no, Kind: "observation"}} {
			if len(p.IDs) > 0 {
				parts = append(parts, p)
			}
		}
	}
	return kind, parts
}

func investigationPullsBefore(ctx context.Context, tx *sql.Tx, g InvestigationGroup, ids []int64, cutoff int64) (map[int64]bool, map[int64]bool, error) {
	pulled, recent := map[int64]bool{}, map[int64]bool{}
	query := `SELECT d.user_id,bool_or(d.delivered_at >= $4::bigint-7200) FROM (
SELECT user_id,delivered_at FROM v2_dispatch_investigation_delivery WHERE group_id=$1 AND generation=$2
UNION ALL
SELECT user_id,delivered_at FROM v2_dispatch_investigation_delivery_recent WHERE group_id=$1 AND generation=$2
) d WHERE d.delivered_at>=$3 AND d.delivered_at<$4`
	args := []any{g.ID, g.Generation, g.EpochAt, cutoff}
	if editableFeedbackRoster(g) {
		// A user can rejoin the same feedback group within a single round.
		// Do not use receipts from their previous admission or another branch.
		query += ` AND d.user_id=ANY($5::bigint[]) AND EXISTS(SELECT 1 FROM v2_dispatch_global_member w
 WHERE w.group_id=$1 AND w.user_id=d.user_id AND d.delivered_at>=w.joined_at)`
		args = append(args, ids)
	}
	rows, err := tx.QueryContext(ctx, query+" GROUP BY d.user_id", args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var isRecent bool
		if err = rows.Scan(&id, &isRecent); err != nil {
			return nil, nil, err
		}
		pulled[id], recent[id] = true, isRecent
	}
	return pulled, recent, rows.Err()
}
