package admin

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const dnsFailoverRetentionDays int64 = 3
const dnsFailoverCleanupBatchSize int64 = 5000

type dnsFailoverRetentionExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func deleteDNSFailoverRetentionRows(ctx context.Context, execer dnsFailoverRetentionExecer, query string, cutoff, batchSize int64) error {
	if batchSize <= 0 {
		return fmt.Errorf("DNS cleanup batch size must be positive")
	}
	for {
		result, err := execer.ExecContext(ctx, query, cutoff, batchSize)
		if err != nil {
			return err
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted < batchSize {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

func (s *DBService) cleanupDNSFailoverRetention(ctx context.Context) error {
	cleanupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.ensureDNSFailoverSchema(cleanupCtx); err != nil {
		return err
	}
	cutoff := time.Now().Unix() - dnsFailoverRetentionDays*86400
	for _, query := range []string{
		`WITH doomed AS (SELECT id FROM v2_dns_failover_log WHERE created_at < $1 ORDER BY id LIMIT $2)
DELETE FROM v2_dns_failover_log WHERE id IN (SELECT id FROM doomed)`,
		`WITH doomed AS (SELECT id FROM v2_dns_probe_result_inbox WHERE created_at < $1 ORDER BY id LIMIT $2)
DELETE FROM v2_dns_probe_result_inbox WHERE id IN (SELECT id FROM doomed)`,
		`WITH doomed AS (
SELECT e.id FROM v2_dns_failover_event e
WHERE e.created_at < $1 AND (e.notified_at IS NOT NULL OR e.notify_next_attempt_at = 9223372036854775807)
  AND NOT (e.dedupe_key LIKE 'tg-probe:open:%' AND NOT (e.details::jsonb ? 'closed_at'))
  AND NOT EXISTS (
    SELECT 1 FROM v2_dns_failover_group g
    WHERE g.id = e.group_id AND g.enabled = 1 AND g.active_incident_type = 'all_probes_offline'
      AND g.active_incident_since = e.created_at AND e.event_type = 'all_probes_offline'
  )
  AND NOT EXISTS (
    SELECT 1 FROM v2_dns_failover_event o
    WHERE e.event_type='all_probes_offline' AND e.details::jsonb->>'telegram_delivery'='grouped_probe'
      AND o.event_type='all_probes_offline' AND o.dedupe_key LIKE 'tg-probe:open:%'
      AND NOT (o.details::jsonb ? 'closed_at') AND o.details::jsonb->>'probe_key'=e.details::jsonb->>'probe_key'
      AND COALESCE((e.details::jsonb->>'episode_ended_at')::bigint,0) >= o.created_at
  )
ORDER BY e.id LIMIT $2
)
DELETE FROM v2_dns_failover_event WHERE id IN (SELECT id FROM doomed)`,
	} {
		if err := deleteDNSFailoverRetentionRows(cleanupCtx, s.db, query, cutoff, dnsFailoverCleanupBatchSize); err != nil {
			return fmt.Errorf("cleanup DNS monitoring history: %w", err)
		}
	}
	return nil
}
