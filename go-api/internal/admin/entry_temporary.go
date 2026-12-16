package admin

import (
	"context"
	"database/sql"
	"fmt"
	usersvc "forest/go-api/internal/user"
)

func activateTemporary(ctx context.Context, tx *sql.Tx, id int64, host string, monitor, at int64) error {
	r, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET temporary_host=$2,temporary_monitor_id=$3,
 generation=generation+1,revision=revision+1,epoch_at=$4,ready_at=0,config_key='',normal_since=0,normal_checkpoints='{}',
 reason='临时切换中，保留常用入口和成员归属' WHERE id=$1 AND active AND temporary_host='' AND ordinary_host=''
 AND EXISTS(SELECT 1 FROM v2_entry_maintenance h WHERE h.group_id=$1 AND h.source_event=0)`, id, host, monitor, at)
	if err != nil {
		return err
	}
	if n, e := r.RowsAffected(); e != nil || n != 1 {
		return splitEditInvalid("常用入口或维护状态变化，未切换")
	}
	return nil
}

// Automatic whole-group failover uses the same hold and return path as a
// planned operation. Preserve dormant memberships in the original snapshot.
func startTemporaryFailover(ctx context.Context, tx *sql.Tx, trace entryTrace, monitor int64, host string, now int64, note string) error {
	g := trace.Group
	all, err := entryRelations(ctx, tx, []int64{g.ID})
	if err != nil {
		return err
	}
	trace.Relations = all
	if _, err = tx.ExecContext(ctx, `INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,note)
 VALUES($1,0,$2,$3,$4,$5,$5::bigint+86400,$6)`, g.ID, g.Host, g.Monitor, entryJSON(trace), now, note); err != nil {
		return err
	}
	if err = activateTemporary(ctx, tx, g.ID, host, monitor, now); err != nil {
		return err
	}
	return resetEntryClocks(ctx, tx, all)
}

func storeEntryChange(ctx context.Context, tx *sql.Tx, actor int64, request, fingerprint string, result *EntryResult, detail entryDetail) error {
	tracked := map[int64]bool{}
	for _, r := range detail.Expected {
		tracked[r.User] = true
	}
	result.Tracked = len(tracked)
	result.Committed = true
	if err := tx.QueryRowContext(ctx, `INSERT INTO v2_entry_change(actor,request_id,request_hash,command,group_id,source_event,created_at,summary,detail)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`, actor, request, fingerprint, result.Action, result.Group, result.Event, result.At, entryJSON(result), entryJSON(detail)).Scan(&result.ID); err != nil {
		return err
	}
	if len(detail.Expected) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_expected(user_id,node,change_id,route)
 SELECT (r->>'User')::bigint,r->>'Node',$1,r FROM jsonb_array_elements($2::jsonb) r
 ON CONFLICT(user_id,node) DO UPDATE SET change_id=excluded.change_id,route=excluded.route`, result.ID, entryJSON(detail.Expected))
	return err
}
func auditTemporaryFailover(ctx context.Context, tx *sql.Tx, t entryTrace, to string, at int64) error {
	var event int64
	if err := tx.QueryRowContext(ctx, `UPDATE v2_entry_incident SET automatic_hold=true WHERE event_id=currval(pg_get_serial_sequence('v2_dispatch_investigation_event','id')) AND group_id=$1 RETURNING event_id`, t.Group.ID).Scan(&event); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE v2_entry_maintenance SET automatic_event=$2 WHERE group_id=$1`, t.Group.ID, event); err != nil {
		return err
	}
	now, _ := addressClock()
	routes, err := usersvc.EntryRoutes(ctx, tx, now)
	if err != nil {
		return err
	}
	detail := entryDetail{Before: t.Relations, After: t.Relations, Prior: []entryGroup{t.Group}}
	count := map[int64]bool{}
	for _, r := range routes {
		if r.Group == t.Group.ID {
			if r.Host != to || r.Round != t.Group.Round+1 {
				return splitEditInvalid("临时入口与实际下发不符")
			}
			detail.Expected = append(detail.Expected, r)
			count[r.User] = true
		}
	}
	result := EntryResult{Group: t.Group.ID, Destination: t.Group.ID, Event: event, From: t.Group.Host, To: to, Action: "temporary", At: at, ReviewAt: at + 86400, Selected: len(count), Nodes: len(detail.Expected)}
	return storeEntryChange(ctx, tx, 0, fmt.Sprintf("automatic-entry-%d", event), entryDigest(t), &result, detail)
}
