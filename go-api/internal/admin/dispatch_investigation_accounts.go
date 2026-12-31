package admin

import (
	"context"
	"time"

	usersvc "forest/go-api/internal/user"
)

// One immutable dispatch catalog, within one phase of an action. Discard this
// cache before commit-time validation: accounts may have been deleted while
// the action was running even though address writers are locked out.
type investigationDispatchAccounts struct {
	q   usersvc.DispatchQueryer
	ids map[string][]int64
}

func newInvestigationDispatchAccounts(q usersvc.DispatchQueryer) *investigationDispatchAccounts {
	return &investigationDispatchAccounts{q: q, ids: map[string][]int64{}}
}

func (a *investigationDispatchAccounts) load(ctx context.Context, entry usersvc.DispatchEntry) ([]int64, error) {
	if ids, ok := a.ids[entry.Host]; ok {
		return ids, nil
	}
	if entry.DirectUntilFailure() {
		if _, err := a.directUsers(ctx, entry.Host, 0); err != nil {
			return nil, err
		}
		return a.ids[entry.Host], nil
	}
	ids, err := usersvc.DispatchAccountIDs(ctx, a.q, entry)
	if err == nil {
		a.ids[entry.Host] = ids
	}
	return ids, err
}

// The ownership inventory contains all possible alternatives of a node. It
// cannot establish whether another subscriber is actually on the failed one.
func (a *investigationDispatchAccounts) directUsers(ctx context.Context, host string, group int64) ([]int64, error) {
	routes, err := usersvc.RegistrationRoutes(ctx, a.q, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	var all, assigned []int64
	for _, r := range routes {
		if r.Host != host {
			continue
		}
		if len(all) == 0 || all[len(all)-1] != r.User {
			all = append(all, r.User)
		}
		if r.Group == group && r.Origin == host && (len(assigned) == 0 || assigned[len(assigned)-1] != r.User) {
			assigned = append(assigned, r.User)
		}
	}
	a.ids[host] = all
	return assigned, nil
}
