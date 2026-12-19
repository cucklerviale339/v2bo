package user

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"
)

// Overlapping node reports must serialize updates to the same users, even
// when individual statements see the accounts in different input orders.
func TestPostgresConcurrentTrafficAccounting(t *testing.T) {
	dsn := os.Getenv("DNS_FAILOVER_TEST_DSN")
	if dsn == "" {
		t.Skip("DNS_FAILOVER_TEST_DSN not set")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("expected an isolated PostgreSQL test URL")
	}
	root, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	schema := fmt.Sprintf("traffic_test_%d", time.Now().UnixNano())
	if _, err := root.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := root.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE v2_user(id bigint PRIMARY KEY, u bigint DEFAULT 0, d bigint DEFAULT 0,
		t bigint, updated_at bigint, traffic_reset_at bigint);
		INSERT INTO v2_user(id) SELECT generate_series(1,5000);
		UPDATE v2_user SET traffic_reset_at=100 WHERE id=17;
		UPDATE v2_user SET traffic_reset_at=101 WHERE id=18;
		UPDATE v2_user SET traffic_reset_at=99 WHERE id=16;
		ANALYZE v2_user;
		CREATE FUNCTION widen_overlap() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.id IN (1,2,3,4) THEN PERFORM pg_sleep(0.001); END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER delay_update BEFORE UPDATE ON v2_user FOR EACH ROW EXECUTE FUNCTION widen_overlap()`)
	s := &DBService{db: db}
	const workers, rounds = 8, 5
	db.SetMaxOpenConns(workers)
	start := make(chan struct{})
	failed := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			traffic := make(map[int64]TrafficUsage)
			for i := 0; i < 18; i++ {
				traffic[int64((i+3*w)%18+1)] = TrafficUsage{U: 2, D: 3}
			}
			traffic[19] = TrafficUsage{}
			traffic[0] = TrafficUsage{U: 99}
			traffic[99999] = TrafficUsage{D: 99}
			<-start
			for i := 0; i < rounds; i++ {
				if err := s.applyTrafficFetch(ctx, TrafficReport{ServerID: int64(w + 1), ServerRate: 1.5, CollectedAt: 100, Traffic: traffic}); err != nil {
					failed <- err
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(failed)
	for err := range failed {
		t.Error(err)
	}
	var matched, untouched int
	err = db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE id<=16 AND u=$1 AND d=$2),
		count(*) FILTER(WHERE id>16 AND u=0 AND d=0 AND t IS NULL) FROM v2_user`,
		3*workers*rounds, 5*workers*rounds).Scan(&matched, &untouched)
	if err != nil || matched != 16 || untouched != 4984 {
		t.Fatalf("correct balances=%d untouched=%d err=%v", matched, untouched, err)
	}
}
