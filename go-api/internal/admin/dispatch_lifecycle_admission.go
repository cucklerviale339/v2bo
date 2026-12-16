package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	usersvc "forest/go-api/internal/user"
)

const investigationAdmissionBatchSize = 8

// Numeric business rules may admit new accounts; stable rosters must not.
// New accounts continue in the original receiving group while its endpoint
// remains unchanged; stage groups receive only individually qualified users.
// A lone new account never causes an automatic IP allocation.
func (s *DBService) admitInvestigationMembers(ctx context.Context) error {
	tx, err := s.beginInvestigationBootstrap(ctx)
	if err != nil || tx == nil {
		return err
	}
	defer tx.Rollback()
	settings, err := readInvestigationSettings(ctx, tx, true)
	if err != nil || !settings.Enabled || !settings.LifecycleEnabled {
		return err
	}
	s.dispatchAutoSplitMu.Lock()
	cursor := s.investigationAdmissionCursor
	s.dispatchAutoSplitMu.Unlock()
	rows, err := tx.QueryContext(ctx, `
SELECT g.id,g.root_id,g.legacy_root_id,g.host,g.monitor_id,g.active,g.roster_frozen,g.route_scope,g.lifecycle_role,g.policy,o.origin_host
FROM v2_dispatch_investigation_group g
JOIN v2_dispatch_monitor m ON m.id=g.monitor_id AND m.enabled AND NOT m.deleted
JOIN LATERAL (SELECT origin_host FROM v2_dispatch_investigation_member WHERE root_id=g.id ORDER BY user_id LIMIT 1) o ON true
WHERE g.id=g.root_id AND g.route_scope='business' AND NOT g.manual_only AND g.policy='smart' AND NOT EXISTS(SELECT 1 FROM v2_entry_maintenance h WHERE h.group_id=g.id)
ORDER BY (g.id <= $1),g.id LIMIT $2`, cursor, investigationAdmissionBatchSize)
	if err != nil {
		return err
	}
	type admissionRoot struct {
		InvestigationGroup
		origin string
	}
	var roots []admissionRoot
	for rows.Next() {
		var root admissionRoot
		err = rows.Scan(&root.ID, &root.RootID, &root.LegacyRootID, &root.Host, &root.MonitorID, &root.Active, &root.RosterFrozen, &root.RouteScope, &root.LifecycleRole, &root.Policy, &root.origin)
		if err != nil {
			rows.Close()
			return err
		}
		roots = append(roots, root)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(roots) == 0 {
		return err
	}
	base, err := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, tx)
	if err != nil {
		return err
	}
	byHost := map[string]usersvc.DispatchEntry{}
	for _, e := range base {
		byHost[e.Host] = e
	}
	eligibleHosts := investigationMultiRangeHosts(base)
	now := time.Now().Unix()
	defer func() {
		s.dispatchAutoSplitMu.Lock()
		s.investigationAdmissionCursor = cursor
		s.dispatchAutoSplitMu.Unlock()
	}()
	for _, candidate := range roots {
		if err := ctx.Err(); err != nil {
			return err
		}
		root, origin := candidate.InvestigationGroup, candidate.origin
		cursor = root.ID
		entry, ok := byHost[origin]
		if !ok {
			continue
		}
		if settings.Scope == "multi_range" {
			inScope, err := investigationRootInHosts(ctx, tx, root.ID, eligibleHosts)
			if err != nil {
				return err
			}
			if !inScope {
				continue
			}
		}
		all, e := usersvc.DispatchAccountIDs(ctx, tx, entry)
		if e != nil {
			return e
		}
		known := map[int64]bool{}
		rows, e := tx.QueryContext(ctx, `SELECT user_id FROM v2_dispatch_investigation_member WHERE origin_host=$1 UNION SELECT user_id FROM v2_entry_exit WHERE origin_host=$1 AND root_id=$2 UNION SELECT w.user_id FROM v2_dispatch_global_member w JOIN v2_dispatch_investigation_group g ON g.id=w.group_id AND g.active`, origin, root.ID)
		if e != nil {
			return e
		}
		for rows.Next() {
			var id int64
			if e = rows.Scan(&id); e != nil {
				break
			}
			known[id] = true
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return e
		}
		_, incoming := investigationPullPartition(all, known)
		if len(incoming) == 0 {
			continue
		}
		if err = lockInvestigationAddresses(ctx, tx); err != nil {
			return err
		}
		freshBase, e := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, tx)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(base, freshBase) {
			return nil
		}
		var target InvestigationGroup
		if root.Active && !root.RosterFrozen && root.Host == origin {
			target = root
		}
		if target.ID == 0 {
			groups, err := readInvestigationGroupsWhere(ctx, tx, `g.root_id=$1 AND g.active AND g.kind='observation' AND g.ready_at>0 AND NOT g.manual_only`, root.ID)
			if err != nil {
				return err
			}
			if len(groups) > 0 {
				_, effective, err := usersvc.DispatchEntriesWithInvestigationMembersFrom(ctx, tx)
				if err != nil {
					return err
				}
				other, err := s.healthyObservation(ctx, tx, root, currentInvestigationGroups(groups, effective))
				if err != nil {
					return err
				}
				if other != nil {
					target = *other
				}
			}
		}
		if target.ID == 0 && len(incoming) < 2 {
			continue
		}
		if _, err = tx.ExecContext(ctx, `SAVEPOINT lifecycle_admission`); err != nil {
			return err
		}
		attempt := func() error {
			if target.ID == 0 {
				refs, e := dispatchPoolReferences(ctx, tx)
				if e != nil {
					return e
				}
				candidate := dispatchSplitCandidate{ID: root.MonitorID}
				pool, e := s.dispatchSplitPoolLimit(ctx, tx, refs, candidate, false, nil, 1)
				if e != nil {
					return e
				}
				if len(pool) == 0 {
					return sql.ErrNoRows
				}
				monitor, e := investigationCloneMonitor(ctx, tx, root.MonitorID, pool[0].IP)
				if e != nil {
					return e
				}
				if e = tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group(root_id,parent_id,legacy_root_id,name,kind,host,monitor_id,epoch_at,created_at,reason) VALUES($1,$1,$2,'观察','observation',$3,$4,$5,$5,'新增用户独立观察') RETURNING id`, root.ID, root.LegacyRootID, pool[0].IP, monitor, now).Scan(&target.ID); e != nil {
					return e
				}
				target.Host = pool[0].IP
				selected, e := s.dispatchSplitPoolLimit(ctx, tx, refs, candidate, true, pool, 1)
				if e != nil {
					return e
				}
				if len(selected) != 1 {
					return sql.ErrNoRows
				}
			} else {
				if _, e := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET epoch_at=$2,generation=generation+1,ready_at=0,revision=revision+1,reason='新成员加入，按个人记录观察' WHERE id=$1`, target.ID, now); e != nil {
					return e
				}
			}
			raw, _ := json.Marshal(incoming)
			if _, e := tx.ExecContext(ctx, `INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id) SELECT $1,$2,value::bigint,$3 FROM jsonb_array_elements_text($4::jsonb)`, root.ID, origin, target.ID, string(raw)); e != nil {
				return e
			}
			if e := bindAdmittedMembers(ctx, tx, root.ID, origin, incoming); e != nil {
				return e
			}
			if e := checkDispatchCapacity(ctx, tx); e != nil {
				return e
			}
			return investigationAudit(ctx, tx, root.ID, target.ID, "members_admitted", 0, map[string]any{"user_ids": incoming, "host": target.Host, "reason": "按具体用户接收新增成员，稳定组不接收新人"})
		}
		if err = attempt(); err != nil {
			if err != sql.ErrNoRows {
				return fmt.Errorf("分组 #%d: %w", root.ID, err)
			}
			if _, e = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT lifecycle_admission`); e != nil {
				return e
			}
			if _, err = tx.ExecContext(ctx, `RELEASE SAVEPOINT lifecycle_admission`); err != nil {
				return err
			}
			continue
		}
		// Each pass commits at most one admission and replays risk history once.
		if err = tx.Commit(); err == nil {
			s.invalidateDispatchCatalog()
		}
		return err
	}
	return nil
}
