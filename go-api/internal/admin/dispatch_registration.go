package admin

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"time"

	usersvc "forest/go-api/internal/user"
)

func registrationRoot(g InvestigationGroup, members usersvc.InvestigationMembers) bool {
	return members.DirectUntilFailure && g.ID == g.RootID && g.RouteScope == "business" && g.LifecycleRole == "ordinary" &&
		g.Kind == "candidate" && !g.ManualOnly && !g.RosterFrozen
}

// A subscriber can renew and pull an original node before the next enrolment
// pass. Host-only evidence is not a verified group receipt. Such a gap allows
// failover, but cannot safely classify the user as a non-recipient.
func registrationReceiptGap(ctx context.Context, tx *sql.Tx, g InvestigationGroup, unpulled []int64, cutoff int64) (bool, error) {
	if len(unpulled) == 0 {
		return false, nil
	}
	var missing bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_dispatch_host_exposure
 WHERE host=$1 AND user_id=ANY($2::bigint[]) AND ((first_at>=$3 AND first_at<$4) OR (last_at>=$3 AND last_at<$4)))`,
		g.Host, unpulled, g.EpochAt, cutoff).Scan(&missing)
	return missing, err
}

// ID ranges in the configured catalog do not reflect a concurrent expiry or
// the transition to day 31. Verify the live branch again before committing.
func verifyRegistrationMove(ctx context.Context, tx *sql.Tx, origin string, ids []int64, moves map[int64]string) error {
	routes, err := usersvc.EntryRoutesForUsers(ctx, tx, time.Now().Unix(), nil, ids)
	if err != nil {
		return err
	}
	seen := map[int64]bool{}
	for _, r := range routes {
		if r.Origin == origin && r.Group > 0 && r.Host == moves[r.User] {
			seen[r.User] = true
		}
	}
	if len(seen) != len(ids) {
		return errors.New("节点直发条件或有效套餐已变化，等待重新核对")
	}
	return nil
}

// ID ranges in a D30 expression share the same all-accounts inventory. Use
// the winning subscription branch for enrolment, once per transaction.
type registrationAccounts struct {
	routes []usersvc.EntryRoute
	loaded bool
}

func (a *registrationAccounts) admissionIDs(ctx context.Context, tx *sql.Tx, entry usersvc.DispatchEntry, now int64) ([]int64, error) {
	if !entry.RegistrationBranch() {
		return usersvc.DispatchAccountIDs(ctx, tx, entry)
	}
	if !a.loaded {
		routes, err := usersvc.RegistrationRoutes(ctx, tx, now)
		if err != nil {
			return nil, err
		}
		a.routes, a.loaded = routes, true
	}
	return entry.RegistrationRecipients(a.routes, 0), nil
}

// The monitor needs a receipt generation even when the last investigation of
// this origin has finished. Track only users actually served by the original
// address. Never reopen a screened root or allocate an observation IP here.
func (s *DBService) syncRegistrationMonitors(ctx context.Context) error {
	tx, err := s.beginInvestigationBootstrap(ctx)
	if err != nil || tx == nil {
		return err
	}
	defer tx.Rollback()
	settings, err := readInvestigationSettings(ctx, tx, true)
	if err != nil || !settings.Enabled {
		return err
	}
	base, err := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, tx)
	if err != nil {
		return err
	}
	eligible := investigationMultiRangeHosts(base)
	direct := map[string]usersvc.DispatchEntry{}
	for _, e := range base {
		if e.DirectUntilFailure() && (settings.Scope != "multi_range" || eligible[e.Host]) {
			direct[e.Host] = e
		}
	}
	if len(direct) == 0 {
		return nil
	}
	origins := sortedRouteKeys(direct)
	legacy, err := registrationObservations(ctx, tx, origins)
	if err != nil {
		return err
	}
	monitors, err := registrationMonitors(ctx, tx, origins)
	if err != nil || len(monitors)+len(legacy) == 0 {
		return err
	}
	// Legacy assignments may be masking the original branch. Retire them in
	// this same transaction, then project the real routes before enrolling.
	if len(legacy) > 0 {
		if err = lockInvestigationAddresses(ctx, tx); err != nil {
			return err
		}
		for _, g := range legacy {
			if err = retireRegistrationObservation(ctx, tx, g); err != nil {
				return err
			}
		}
	}
	now := time.Now().Unix()
	routes, err := usersvc.RegistrationRoutes(ctx, tx, now)
	if err != nil {
		return err
	}
	changes := make([]registrationMonitor, 0, len(monitors))
	for _, m := range monitors {
		ids := direct[m.host].RegistrationRecipients(routes, m.group)
		if err := m.diff(ctx, tx, ids); err != nil {
			return err
		}
		if len(m.add)+len(m.remove) > 0 {
			changes = append(changes, m)
		}
	}
	if len(changes)+len(legacy) == 0 {
		return nil
	}
	if len(legacy) == 0 {
		if err = lockInvestigationAddresses(ctx, tx); err != nil {
			return err
		}
	}
	fresh, err := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, tx)
	if err != nil || !reflect.DeepEqual(base, fresh) {
		return err
	}
	for _, m := range changes {
		if err = m.apply(ctx, tx, now); err != nil {
			return err
		}
	}
	if err = checkDispatchCapacity(ctx, tx); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		s.invalidateDispatchCatalog()
	}
	return err
}

type registrationMonitor struct {
	host                       string
	monitor, group, legacyRoot int64
	add, remove                []int64
}

// An active, unmodified receiving root can keep its own monitor. A previous
// inactive root is historical evidence, not a destination for new subscribers.
func registrationMonitors(ctx context.Context, tx *sql.Tx, origins []string) ([]registrationMonitor, error) {
	var out []registrationMonitor
	err := scanRouteRows(ctx, tx, `SELECT m.host,m.id,COALESCE(g.id,0),COALESCE(l.root_group_id,0)
 FROM v2_dispatch_monitor m
 LEFT JOIN v2_dispatch_auto_split_group l ON l.monitor_id=m.id
 LEFT JOIN v2_dispatch_investigation_group g ON g.active AND g.monitor_id=m.id
 WHERE m.host=ANY($1::text[]) AND m.enabled AND NOT m.deleted
 AND EXISTS(SELECT FROM v2_dispatch_monitor_probe p WHERE p.monitor_id=m.id)
 AND NOT EXISTS(SELECT FROM v2_entry_maintenance h WHERE h.host=m.host OR h.group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_group x WHERE x.active AND
   (x.temporary_monitor_id=m.id OR x.ordinary_host=m.host OR (x.host=m.host AND x.id IS DISTINCT FROM g.id)))
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_event e WHERE e.kind='entry_deleteUnused'
   AND e.payload->>'monitor_id'=m.id::text AND e.payload->>'monitor_version'=m.version::text AND e.payload->>'host'=m.host)
 AND (g.id IS NULL OR (g.id=g.root_id AND g.host=m.host AND g.kind='candidate' AND g.parent_id=0
   AND g.route_scope='business' AND g.lifecycle_role='ordinary' AND g.policy='smart'
   AND NOT g.manual_only AND NOT g.roster_frozen AND g.ordinary_address_group_id=0 AND g.temporary_host=''
   AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_member a LEFT JOIN v2_entry_scope_member b USING(user_id,link_id)
     WHERE a.group_id=g.id AND (a.root_id<>g.id OR a.origin_host<>m.host OR b.link_id IS NOT NULL))))
 ORDER BY m.id`, func(row *sql.Rows) error {
		var m registrationMonitor
		if err := row.Scan(&m.host, &m.monitor, &m.group, &m.legacyRoot); err != nil {
			return err
		}
		out = append(out, m)
		return nil
	}, origins)
	return out, err
}

func (m *registrationMonitor) diff(ctx context.Context, tx *sql.Tx, ids []int64) error {
	return scanRouteRows(ctx, tx, `WITH wanted AS (
 SELECT uid FROM unnest($1::bigint[]) uid WHERE NOT EXISTS(SELECT FROM v2_entry_exit x WHERE x.origin_host=$2 AND x.user_id=uid)
 AND NOT EXISTS(SELECT FROM v2_dispatch_global_member w JOIN v2_dispatch_investigation_group g ON g.id=w.group_id AND g.active WHERE w.user_id=uid)
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_member a JOIN v2_dispatch_investigation_group g ON g.id=a.group_id AND g.active
   WHERE a.origin_host=$2 AND a.user_id=uid AND a.group_id<>$3)
 ), current_ids AS (SELECT user_id AS uid FROM v2_dispatch_investigation_member WHERE group_id=$3)
 SELECT uid,w.uid IS NOT NULL FROM wanted w FULL JOIN current_ids c USING(uid)
 WHERE w.uid IS NULL OR c.uid IS NULL ORDER BY uid`, func(row *sql.Rows) error {
		var id int64
		var add bool
		if err := row.Scan(&id, &add); err != nil {
			return err
		}
		if add {
			m.add = append(m.add, id)
		} else {
			m.remove = append(m.remove, id)
		}
		return nil
	}, ids, m.host, m.group)
}

func (m registrationMonitor) apply(ctx context.Context, tx *sql.Tx, now int64) error {
	if m.group == 0 {
		if err := tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group(name,kind,host,monitor_id,legacy_root_id,epoch_at,created_at,reason)
 VALUES('节点直发','candidate',$1,$2,$3,$4,$4,'按节点原址下发，等待探针确认正常') RETURNING id`, m.host, m.monitor, m.legacyRoot, now).Scan(&m.group); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET root_id=id WHERE id=$1`, m.group); err != nil {
			return err
		}
	} else {
		// Changes to the eligible roster never erase existing receipts, restart
		// the probe baseline, or abort a pending failure verification window.
		if _, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1`, m.group); err != nil {
			return err
		}
	}
	if len(m.remove) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM v2_dispatch_investigation_member WHERE group_id=$1 AND user_id=ANY($2::bigint[])`, m.group, m.remove); err != nil {
			return err
		}
	}
	if len(m.add) > 0 {
		if err := insertBusinessMembers(ctx, tx, m.group, m.group, m.host, m.add); err != nil {
			return err
		}
	}
	return investigationAudit(ctx, tx, m.group, m.group, "registration_sync", 0, map[string]any{
		"host": m.host, "added_ids": m.add, "removed_ids": m.remove, "reason": "按节点注册条件同步直发监控名单",
	})
}
