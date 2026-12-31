package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"

	usersvc "forest/go-api/internal/user"
)

// The history drawer needs two counters and one page, never the site's
// editable rosters, per-node assignments or complete audit snapshots.
func entryHistorySummary(ctx context.Context, tx *sql.Tx, out *InvestigationView) (func(int64) bool, error) {
	excluded, err := usersvc.AddressExclusions(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_dispatch_investigation_group WHERE active`).Scan(&out.ActiveGroupCount); err != nil {
		return nil, err
	}
	now, _ := addressClock()
	rows, err := tx.QueryContext(ctx, `SELECT u.id FROM v2_user u JOIN v2_plan p ON u.plan_id=p.id WHERE `+usersvc.AddressValidSQL(), now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		if !excluded(id) {
			out.SiteValidSubscriptionCount++
		}
	}
	return excluded, rows.Err()
}

// Limit the response to the fields actually rendered. Original audit payloads
// stay intact for diagnosis and incident recovery. Old records sometimes store
// numeric IDs as strings, or entire snapshots in "before" and "after".
func entryHistoryPayload(raw json.RawMessage, excluded func(int64) bool) json.RawMessage {
	var input map[string]json.RawMessage
	if json.Unmarshal(raw, &input) != nil {
		return json.RawMessage(`{"unavailable":true}`)
	}
	out := map[string]any{}
	readText := func(value json.RawMessage) string {
		var s string
		_ = json.Unmarshal(value, &s)
		return s
	}
	masked := false
	ids := func(value json.RawMessage) []int64 {
		var list []json.RawMessage
		if json.Unmarshal(value, &list) != nil {
			masked = true
			return []int64{}
		}
		visible := make([]int64, 0, len(list))
		for _, item := range list {
			text := string(item)
			if len(item) > 0 && item[0] == '"' {
				text = readText(item)
			}
			id, e := strconv.ParseInt(text, 10, 64)
			if e != nil || id < 1 || excluded(id) {
				masked = true
				continue
			}
			visible = append(visible, id)
		}
		return visible
	}
	for _, key := range []string{"pulled_ids", "unpulled_ids", "recent_ids", "older_ids", "user_ids"} {
		if field, ok := input[key]; ok && string(field) != "null" {
			out[key] = ids(field)
		}
	}
	var before struct {
		Host string `json:"host"`
	}
	if json.Unmarshal(input["before"], &before) == nil && before.Host != "" {
		out["before"] = map[string]string{"host": before.Host}
	}
	if host := readText(input["host"]); host != "" {
		out["host"] = host
	}
	var parts []struct {
		Group  int64           `json:"group_id"`
		Name   string          `json:"name"`
		Kind   string          `json:"kind"`
		Host   string          `json:"host"`
		Merged int64           `json:"merged_into"`
		IDs    json.RawMessage `json:"user_ids"`
	}
	if json.Unmarshal(input["partitions"], &parts) == nil && len(parts) > 0 {
		var visible []map[string]any
		for _, p := range parts {
			members := ids(p.IDs)
			if len(members) == 0 {
				continue
			}
			visible = append(visible, map[string]any{"group_id": p.Group, "name": p.Name, "kind": p.Kind, "host": p.Host, "merged_into": p.Merged, "user_ids": members})
		}
		if len(visible) > 0 {
			out["partitions"] = visible
		}
	}
	var confirmation struct {
		Version int   `json:"version"`
		User    int64 `json:"user_id"`
	}
	if json.Unmarshal(input["confirmation"], &confirmation) == nil && confirmation.User > 0 {
		if excluded(confirmation.User) {
			masked = true
		} else {
			out["confirmation"] = confirmation
		}
	}
	var evidence struct {
		Mode     string              `json:"mode"`
		Cutoff   string              `json:"cutoff_source"`
		Warnings []string            `json:"warnings,omitempty"`
		Controls map[string][]string `json:"controls,omitempty"`
	}
	if json.Unmarshal(input["evidence"], &evidence) == nil && evidence.Mode != "" {
		if masked {
			evidence.Warnings = nil
		}
		out["evidence"] = evidence
	}
	if masked {
		out["limited"] = true
	} else if reason := readText(input["reason"]); reason != "" {
		out["reason"] = reason
	}
	data, err := json.Marshal(out)
	if err != nil {
		return json.RawMessage(`{"unavailable":true}`)
	}
	return data
}
