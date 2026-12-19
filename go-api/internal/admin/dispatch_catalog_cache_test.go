package admin

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	usersvc "forest/go-api/internal/user"
	"github.com/DATA-DOG/go-sqlmock"
)

// Hold the first read across a timeout or a committed address change.
type blockedDispatchCatalog struct {
	started chan struct{}
	release chan struct{}
	reads   atomic.Int32
}

func (c *blockedDispatchCatalog) DispatchEntries(ctx context.Context) ([]usersvc.DispatchEntry, error) {
	host := "new.example"
	if c.reads.Add(1) == 1 {
		host = "old.example"
		close(c.started)
		select {
		case <-c.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []usersvc.DispatchEntry{{Host: host, UserIDs: []string{"42"}}}, nil
}

func TestDispatchCatalogConcurrentRefresh(t *testing.T) {
	for _, invalidate := range []bool{false, true} {
		name := "shared"
		if invalidate {
			name = "invalidated"
		}
		t.Run(name, func(t *testing.T) {
			s, mock := newDispatchTestService(t)
			c := &blockedDispatchCatalog{started: make(chan struct{}), release: make(chan struct{})}
			s.dispatchCatalog = c
			s.dispatchHistoryEnabled, s.dispatchHistorySchemaOK = true, true
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			expect := func(host string) {
				mock.ExpectQuery("SELECT DISTINCT scope.host").WillReturnRows(sqlmock.NewRows([]string{"host"}).AddRow(host))
				mock.ExpectQuery("SELECT host FROM v2_entry_maintenance").WillReturnRows(sqlmock.NewRows([]string{"host"}))
			}
			want := "old.example"
			if invalidate {
				want = "new.example"
				expect(want)
			}
			expect("old.example")
			done := make(chan error, 1)
			go func() {
				hosts, scopes, err := s.dispatchTaskCatalog(ctx)
				if err == nil && (len(hosts) != 1 || !hosts[want] || len(scopes) != 1 || scopes[want].Host != want) {
					err = errors.New("published an invalidated task or ownership snapshot")
				}
				done <- err
			}()
			select {
			case <-c.started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			// A history waiter must be allowed to stop without cancelling the
			// task or starting another full inventory under the expired context.
			short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
			batch := s.prepareDispatchHistory(short)
			stop()
			if batch == nil || batch.scopesKnown || c.reads.Load() != 1 {
				t.Fatal("timed-out history used unverified ownership or duplicated a refresh")
			}
			if invalidate {
				s.invalidateDispatchCatalog()
				hosts, _, err := s.dispatchTaskCatalog(ctx)
				if err != nil || !hosts[want] {
					t.Fatal("fresh request blocked by the old read", hosts, err)
				}
			}
			close(c.release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			batch = s.prepareDispatchHistory(ctx)
			if !batch.scopesKnown || batch.scopes[want].Host != want || len(batch.scopes) != 1 {
				t.Fatal("history and task snapshots disagree")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
