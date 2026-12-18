package admin

import (
	"context"
	"time"
)

// Only acknowledgements from the agent populate the counts. A zero timestamp
// means no receipt, including when an older agent is still sending heartbeats.
// These diagnostics never participate in route or health decisions.
type ProbeActivity struct {
	DNSAt        int64 `json:"dns_at"`
	MonitorAt    int64 `json:"monitor_at"`
	DNS          int   `json:"dns_count"`
	Entries      int   `json:"entry_count"`
	Ports        int   `json:"port_count"`
	Pool         int   `json:"pool_count"`
	Runs         int   `json:"run_count"`
	LastResultAt int64 `json:"last_result_at"`
}

type ProbeReceipt struct {
	DNS         *int
	Monitor     *[4]int
	Reconnected bool
}

func (s *DBService) ListProbeActivity(ctx context.Context) (map[int64]ProbeActivity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT probe_id,dns_at,monitor_at,dns_count,entry_count,port_count,pool_count,run_count,last_result_at FROM v2_dns_probe_activity`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64]ProbeActivity{}
	for rows.Next() {
		var id int64
		var a ProbeActivity
		if err = rows.Scan(&id, &a.DNSAt, &a.MonitorAt, &a.DNS, &a.Entries, &a.Ports, &a.Pool, &a.Runs, &a.LastResultAt); err != nil {
			return nil, err
		}
		result[id] = a
	}
	return result, rows.Err()
}

// Use panel time and update the two streams independently. The auxiliary poll
// is asynchronous, so an absent header must not be interpreted as zero tasks.
func (s *DBService) RecordProbeReceipt(ctx context.Context, id int64, r ProbeReceipt) error {
	if r.Reconnected {
		// A receipt queued before a reconnect belongs to the previous session.
		_, err := s.db.ExecContext(ctx, `UPDATE v2_dns_probe_activity SET dns_at=0,monitor_at=0,dns_count=0,entry_count=0,port_count=0,pool_count=0,run_count=0 WHERE probe_id=$1`, id)
		return err
	}
	if r.DNS == nil && r.Monitor == nil {
		return nil
	}
	var a ProbeActivity
	now := time.Now().Unix()
	if r.DNS != nil {
		a.DNS = *r.DNS
		a.DNSAt = now
	}
	if r.Monitor != nil {
		a.MonitorAt = now
		a.Entries, a.Ports, a.Pool, a.Runs = r.Monitor[0], r.Monitor[1], r.Monitor[2], r.Monitor[3]
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO v2_dns_probe_activity AS a(probe_id,dns_at,monitor_at,dns_count,entry_count,port_count,pool_count,run_count)
        SELECT id,$2,$3,$4,$5,$6,$7,$8 FROM v2_dns_probe WHERE id=$1 AND enabled=1 AND last_heartbeat_at IS NOT NULL
        ON CONFLICT(probe_id) DO UPDATE SET
        dns_at=GREATEST(a.dns_at,$2),monitor_at=GREATEST(a.monitor_at,$3),
        dns_count=CASE WHEN $2>0 AND $2>=a.dns_at THEN $4 ELSE a.dns_count END,
        entry_count=CASE WHEN $3>0 AND $3>=a.monitor_at THEN $5 ELSE a.entry_count END,
        port_count=CASE WHEN $3>0 AND $3>=a.monitor_at THEN $6 ELSE a.port_count END,
        pool_count=CASE WHEN $3>0 AND $3>=a.monitor_at THEN $7 ELSE a.pool_count END,
        run_count=CASE WHEN $3>0 AND $3>=a.monitor_at THEN $8 ELSE a.run_count END`, id, a.DNSAt, a.MonitorAt, a.DNS, a.Entries, a.Ports, a.Pool, a.Runs)
	return err
}

// An accepted negative TCP observation is still a successful report. Never
// advance this clock for an empty batch, duplicate or rejected old session.
func (s *DBService) RecordProbeResultTime(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO v2_dns_probe_activity AS a(probe_id,last_result_at)
        SELECT id,$2 FROM v2_dns_probe WHERE id=$1 AND enabled=1 AND last_heartbeat_at IS NOT NULL
        ON CONFLICT(probe_id) DO UPDATE SET last_result_at=EXCLUDED.last_result_at WHERE a.last_result_at<EXCLUDED.last_result_at`, id, time.Now().Unix())
	return err
}
