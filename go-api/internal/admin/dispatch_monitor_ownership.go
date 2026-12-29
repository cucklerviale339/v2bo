package admin

import (
	"context"
	"encoding/json"

	usersvc "forest/go-api/internal/user"
)

// Monitoring uses current recipients, while the configured-ID catalog must keep
// absent IDs for subscription rules, ownership validation and future accounts.
// Resolve the final address precedence first, then check account existence in
// one query. Active scoped groups also reserve their monitors when everybody is
// covered or expired, and while the first new recipient is still pending.
func (s *DBService) dispatchMonitorEntries(ctx context.Context) ([]usersvc.DispatchEntry, error) {
	entries, err := s.dispatchEntries(ctx)
	if err != nil {
		return entries, err
	}
	return dispatchEntriesWithRecipients(ctx, s.db, entries)
}

func dispatchTaskHosts(ctx context.Context, q dispatchQueryer, entries []usersvc.DispatchEntry) (map[string]bool, error) {
	monitored, err := dispatchEntriesWithRecipients(ctx, q, entries)
	if err != nil {
		return nil, err
	}
	hosts := make(map[string]bool, len(monitored))
	for _, entry := range monitored {
		hosts[entry.Host] = true
	}
	if err = addReservedEntryHosts(ctx, q, hosts); err != nil {
		return nil, err
	}
	return hosts, nil
}

func dispatchEntriesWithRecipients(ctx context.Context, q dispatchQueryer, entries []usersvc.DispatchEntry) ([]usersvc.DispatchEntry, error) {
	if len(entries) == 0 {
		return entries, nil
	}
	type span struct {
		A int64 `json:"a"`
		B int64 `json:"b"`
	}
	type scope struct {
		Host  string `json:"host"`
		Spans []span `json:"spans"`
	}
	// One recipient is enough to monitor a host. Keep its spans together
	// so PostgreSQL can stop after the first occupied one.
	scopes := make([]scope, 0, len(entries))
	for _, entry := range entries {
		ranges := splitEntrySpans(entry)
		item := scope{Host: entry.Host, Spans: make([]span, len(ranges))}
		for i, r := range ranges {
			item.Spans[i] = span{A: r.a, B: r.b}
		}
		scopes = append(scopes, item)
	}
	raw, err := json.Marshal(scopes)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT scope.host FROM jsonb_to_recordset($1::jsonb) scope(host text,spans jsonb)
WHERE EXISTS(SELECT 1 FROM jsonb_to_recordset(scope.spans) s(a bigint,b bigint)
 JOIN v2_user u ON u.id BETWEEN s.a AND s.b)
UNION SELECT h.host FROM v2_dispatch_investigation_group g
CROSS JOIN LATERAL unnest(ARRAY[g.host,g.temporary_host]) h(host)
WHERE g.active AND g.address_id>0 AND g.route_scope='business' AND h.host<>''
 AND EXISTS(SELECT FROM v2_entry_routing WHERE id=1 AND enabled)`, string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	active := map[string]bool{}
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		active[host] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]usersvc.DispatchEntry, 0, len(active))
	for _, entry := range entries {
		if active[entry.Host] {
			result = append(result, entry)
		}
	}
	return result, nil
}
