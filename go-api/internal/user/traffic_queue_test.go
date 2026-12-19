package user

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"forest/go-api/internal/config"
	"forest/go-api/internal/queue"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestQueueTrafficReportEnqueuesTrafficAndStatJobs(t *testing.T) {
	service := NewDBService(config.Config{}, nil).WithQueueRuntime(&captureTrafficQueue{})

	err := service.QueueTrafficReport(context.Background(), TrafficReport{
		ServerID:   7,
		ServerType: "vmess",
		ServerRate: 1.5,
		Traffic: map[int64]TrafficUsage{
			11: {U: 10, D: 20},
			12: {U: 30, D: 40},
		},
	})
	if err != nil {
		t.Fatalf("queue traffic report: %v", err)
	}

	q := service.jobs.(*captureTrafficQueue)
	if len(q.queueNames) != 2 || q.queueNames[0] != "traffic_fetch" || q.queueNames[1] != "stat" {
		t.Fatalf("unexpected queue names: %#v", q.queueNames)
	}
}

func TestApplyTrafficFetchDoesNotRestoreTrafficCollectedBeforeReset(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()

	service := NewDBService(config.Config{}, db)
	const collectedAt = int64(1_754_000_000_123)
	mock.ExpectExec(`(?s)UPDATE v2_user AS target.*COALESCE\(target.traffic_reset_at, 0\) < \$4`).
		WithArgs(int64(11), int64(10), int64(20), collectedAt, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = service.applyTrafficFetch(context.Background(), TrafficReport{
		ServerID:    7,
		ServerType:  "vmess",
		ServerRate:  1,
		CollectedAt: collectedAt,
		Traffic: map[int64]TrafficUsage{
			11: {U: 10, D: 20},
		},
	})
	if err != nil {
		t.Fatalf("apply traffic fetch: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("expectations: %v", err)
	}
}

func TestTrafficFetchOnlyRetriesConfirmedAborts(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01"}
	serialization := &pgconn.PgError{Code: "40001"}
	messageOnly := errors.New("SQLSTATE 40P01")
	constraint := &pgconn.PgError{Code: "23505"}
	const collectedAt = int64(1_754_000_000_123)
	for _, tc := range []struct {
		name     string
		failures []error
		want     error
	}{
		{"deadlock", []error{deadlock}, nil},
		{"wrapped serialization", []error{fmt.Errorf("DB: %w", serialization), deadlock}, nil},
		{"bounded", []error{deadlock, serialization, deadlock}, deadlock},
		{"unknown outcome", []error{io.ErrUnexpectedEOF}, io.ErrUnexpectedEOF},
		{"no message matching", []error{messageOnly}, messageOnly},
		{"non-retryable database error", []error{constraint}, constraint},
		{"cancelled", []error{context.Canceled}, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			expect := func() *sqlmock.ExpectedExec {
				return mock.ExpectExec(`(?s)ORDER BY account.id FOR NO KEY UPDATE OF account.*UPDATE v2_user AS target.*FROM locked.*traffic_reset_at`).
					WithArgs(int64(5), int64(3), int64(5), collectedAt, sqlmock.AnyArg())
			}
			for _, failure := range tc.failures {
				expect().WillReturnError(failure)
			}
			if tc.want == nil {
				expect().WillReturnResult(sqlmock.NewResult(0, 1))
			}
			err = (&DBService{db: db}).applyTrafficFetch(context.Background(), TrafficReport{
				ServerID: 7, ServerRate: 1.5, CollectedAt: collectedAt,
				Traffic: map[int64]TrafficUsage{5: {U: 2, D: 3}},
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

type captureTrafficQueue struct {
	queueNames []string
}

func (c *captureTrafficQueue) Enqueue(queueName, jobName string, fn queue.JobFunc) error {
	c.queueNames = append(c.queueNames, queueName)
	return nil
}

func (c *captureTrafficQueue) Snapshot() queue.Snapshot {
	return queue.Snapshot{}
}
