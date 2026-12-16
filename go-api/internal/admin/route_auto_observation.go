package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type routeCheckpoint struct {
	Key           string
	From, Checked int64
	Samples       []routeEndpoint
	Reason        string
}

// A checkpoint only proves continuous health of the same serving endpoints.
// The stricter routing versions are still mandatory for every individual
// receipt, the outage exclusion query and the preview/apply command digest.
// Without a scope-specific binding identity, retain the conservative versions.
func autoObservationKey(g autoGroup, checks []routeEndpoint) string {
	var identities []any
	for _, d := range checks {
		identities = append(identities, []any{d.Source, d.ID, d.Port, d.Version, d.ProbeID, d.RunID, d.Interval, d.Timeout, d.IP, d.ProbeIP})
	}
	g.Revision = 0 // membership and label edits do not invalidate other members
	g.Receive = 0
	g.ReceiverSince = 0
	if g.BindingKey != "" {
		g.GlobalVersion = 0
		g.NodeVersion = 0
	}
	return entryDigest([]any{g, identities})
}

func writeRouteCheckpoint(ctx context.Context, tx *sql.Tx, g autoGroup, cp routeCheckpoint, at int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_auto_checkpoint(group_id,address_id,generation,scope_key,from_at,checked_at,samples,reason,evaluated_at)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
   ON CONFLICT(group_id) DO UPDATE SET address_id=excluded.address_id,generation=excluded.generation,
   scope_key=excluded.scope_key,from_at=excluded.from_at,checked_at=excluded.checked_at,samples=excluded.samples,reason=excluded.reason,
   evaluated_at=excluded.evaluated_at
   WHERE (v2_entry_auto_checkpoint.scope_key,v2_entry_auto_checkpoint.from_at,v2_entry_auto_checkpoint.checked_at,v2_entry_auto_checkpoint.samples,v2_entry_auto_checkpoint.reason,v2_entry_auto_checkpoint.evaluated_at)
   IS DISTINCT FROM (excluded.scope_key,excluded.from_at,excluded.checked_at,excluded.samples,excluded.reason,excluded.evaluated_at)`,
		g.ID, g.Address, g.Generation, cp.Key, cp.From, cp.Checked, string(routeJSON(cp.Samples)), cp.Reason, at)
	return err
}

func autoObservation(ctx context.Context, tx *sql.Tx, g autoGroup, checks []routeEndpoint, health string) (routeCheckpoint, error) {
	cp := routeCheckpoint{Key: autoObservationKey(g, checks), Samples: checks}
	for i, d := range checks {
		if i == 0 || d.Reported < cp.Checked {
			cp.Checked = d.Reported
		}
	}
	if len(checks) == 0 || health != "healthy" {
		cp.Reason = "探测不完整或不健康，暂停晋级"
		return cp, nil
	}
	if g.Policy != "smart" || (g.Role != "ordinary" && g.Role != "stable") {
		return cp, nil
	}
	for _, d := range checks {
		if d.Reported <= max(g.Since, g.Armed) {
			cp.Reason = "等待本轮最新探测"
			return cp, nil
		}
		cp.From = max(cp.From, d.Reported)
	}
	var raw []byte
	var from int64
	err := tx.QueryRowContext(ctx, `SELECT from_at,samples FROM v2_entry_auto_checkpoint
   WHERE group_id=$1 AND address_id=$2 AND generation=$3 AND scope_key=$4 AND from_at>0`,
		g.ID, g.Address, g.Generation, cp.Key).Scan(&from, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return cp, nil
	}
	if err != nil {
		return cp, err
	}
	var old []routeEndpoint
	if err = json.Unmarshal(raw, &old); err != nil {
		return cp, err
	}
	if len(old) != len(checks) || from > cp.From {
		return cp, nil
	}
	for i, d := range checks {
		prior := old[i]
		if prior == d {
			continue
		}
		if prior.Reported > d.Reported || d.Reported-prior.Reported >= int64(dispatchSampleRetention.Seconds()) {
			return cp, nil
		}
		// Examine every intervening sample. Two successes alone can conceal an outage.
		samples, e := autoHistory(ctx, tx, d, prior.Reported)
		if e != nil {
			return cp, e
		}
		if !autoSuccessSpan(samples, prior, d) {
			return cp, nil
		}
	}
	cp.From = from
	return cp, nil
}

func autoHistory(ctx context.Context, tx *sql.Tx, d routeEndpoint, from int64) ([]DispatchHistorySample, error) {
	var samples []DispatchHistorySample
	// History snapshots also contain administrative ownership summaries. Read
	// only the fields used by continuity checks and stop at the last baseline.
	if !d.Success {
		var baseline int64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(created_at),0) FROM v2_dispatch_history
   WHERE source=$1 AND target_id=$2 AND probe_id=$3 AND kind='sample' AND version=$4 AND run_id=$5
    AND success AND created_at>=$6`, d.Source, d.ID, d.ProbeID, d.Version, d.RunID, from).Scan(&baseline)
		if err != nil || baseline <= 0 {
			return nil, err
		}
		from = baseline
	}
	err := scanRouteRows(ctx, tx, `SELECT source,target_id,probe_id,version,run_id,sequence,success,COALESCE(payload->>'error',''),
    COALESCE(payload->>'resolved_ip',''),created_at,host,port FROM v2_dispatch_history
    WHERE source=$1 AND target_id=$2 AND probe_id=$3 AND kind='sample' AND version=$4 AND run_id=$5
    AND created_at>=$6 ORDER BY created_at DESC,id DESC LIMIT 15000`, func(row *sql.Rows) error {
		var x DispatchHistorySample
		if err := row.Scan(&x.Source, &x.TargetID, &x.ProbeID, &x.Version, &x.RunID, &x.Sequence, &x.Success, &x.Error, &x.ResolvedIP, &x.ReportedAt, &x.Host, &x.Port); err != nil {
			return err
		}
		samples = append(samples, x)
		return nil
	}, d.Source, d.ID, d.ProbeID, d.Version, d.RunID, from)
	return samples, err
}

func autoSuccessSpan(samples []DispatchHistorySample, prior, d routeEndpoint) bool {
	if len(samples) < 2 || !prior.Known || !prior.Success || !d.Known || !d.Success ||
		d.Source != prior.Source || d.ID != prior.ID || d.Port != prior.Port || d.ProbeID != prior.ProbeID ||
		d.Host != prior.Host || d.IP != prior.IP || d.Version != prior.Version || d.RunID != prior.RunID ||
		samples[0].Sequence != d.Sequence || samples[0].ReportedAt != d.Reported {
		return false
	}
	for i, x := range samples {
		if !x.Success || x.Version != d.Version || x.RunID != d.RunID || x.ResolvedIP != d.IP ||
			x.TargetID != d.ID || x.ProbeID != d.ProbeID || x.Source != d.Source || x.Port != d.Port || x.Host != d.Host {
			return false
		}
		if i > 0 && !investigationEvidenceFollows(samples[i-1], x, d.dispatchSplitCandidate) {
			return false
		}
		if x.Sequence == prior.Sequence {
			return x.ReportedAt == prior.Reported
		}
	}
	return false
}
