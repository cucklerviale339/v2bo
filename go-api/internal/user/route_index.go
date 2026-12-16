package user

import (
	"context"
	"encoding/binary"
	"hash/maphash"
	"slices"
	"strings"
)

// RouteBoardDecisions is a read-only presentation index for administration.
// It deliberately holds neither User nor RelationVersion in rows. The map key
// identifies the account and the caller already has versioned assignments.
// Equal lists share storage only within this single snapshot. Never use this
// view to create receipts or determine the validity of automatic evidence.
func RouteBoardDecisions(ctx context.Context, q DispatchQueryer, at int64, ua *string) (map[int64][]RouteDecision, error) {
	return routeBoardDecisions(ctx, q, at, ua, routeReport)
}

// RouteRequestBoardDecisions is the read-only projection used when reviewing
// an edit. A subscriber can download a profile after exhausting quota, even
// though they no longer count as a valid subscriber for reporting or promotion.
// Keep these eligibility decisions on the same routeRequest path as downloads.
func RouteRequestBoardDecisions(ctx context.Context, q DispatchQueryer, at int64, ua *string) (map[int64][]RouteDecision, error) {
	return routeBoardDecisions(ctx, q, at, ua, routeRequest)
}

func routeBoardDecisions(ctx context.Context, q DispatchQueryer, at int64, ua *string, mode routeReadMode) (map[int64][]RouteDecision, error) {
	var out map[int64][]RouteDecision
	err := withRouteRead(ctx, q, func(q DispatchQueryer) error {
		d, err := loadRouteDataset(ctx, q, at, nil, ua, mode, false)
		if err != nil {
			return err
		}
		out, err = d.boardIndex(ctx)
		return err
	})
	return out, err
}

func (d *routeDataset) boardIndex(ctx context.Context) (map[int64][]RouteDecision, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if filter := d.staticBoardFilter(); filter != nil {
		return d.staticBoard(ctx, filter)
	}
	index := make(map[int64][]RouteDecision, len(d.accounts))
	shared := map[uint64][][]RouteDecision{}
	buf := make([]RouteDecision, 0, len(d.nodes))
	var hash maphash.Hash
	for _, account := range d.accounts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := d.decide(account, buf[:0])
		if err != nil {
			return nil, err
		}
		buf = rows
		if len(rows) == 0 {
			continue
		}
		hash.Reset()
		for i := range rows {
			rows[i].User, rows[i].RelationVersion = 0, 0
			// Hash only identifiers likely to differ between users. Full
			// equality below protects all fields, including versions.
			hash.WriteString(rows[i].Node)
			hash.WriteString(rows[i].Host)
			maphash.WriteComparable(&hash, rows[i].Group)
			maphash.WriteComparable(&hash, rows[i].Rule)
		}
		key := hash.Sum64()
		for _, candidate := range shared[key] {
			if slices.Equal(rows, candidate) {
				index[account.ID] = candidate
				break
			}
		}
		if _, ok := index[account.ID]; !ok {
			stored := slices.Clip(slices.Clone(rows))
			shared[key] = append(shared[key], stored)
			index[account.ID] = stored
		}
	}
	return index, nil
}

// Without conditional host expressions, identical permissions, restrictions,
// winning rule and assignments imply identical presentation. Compute this
// once per distinct combination, not once per user multiplied by node count.
func (d *routeDataset) staticBoardFilter() []int64 {
	if d.oldAddresses != nil {
		return nil
	}
	seen := map[int64]bool{}
	scopes := []int64{}
	for _, n := range d.nodes {
		if strings.ContainsAny(n.host, "(,") {
			return nil
		}
		if n.address > 0 && !n.independent && !seen[n.address] {
			scopes = append(scopes, n.address)
			seen[n.address] = true
		}
	}
	return scopes
}

func (d *routeDataset) staticBoard(ctx context.Context, scopes []int64) (map[int64][]RouteDecision, error) {
	view := make(map[int64][]RouteDecision, len(d.accounts))
	sets := map[string][]RouteDecision{}
	buf := make([]byte, 0, 24+len(scopes)*32)
	lines := make([]RouteDecision, 0, len(d.nodes))
	for _, a := range d.accounts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		buf = binary.LittleEndian.AppendUint64(buf[:0], uint64(a.GroupID))
		if a.restricted {
			buf = append(buf, 1)
		} else {
			buf = append(buf, 0)
		}
		rule, hit := d.insiders.Resolve(a.ID)
		if hit {
			buf = append(buf, 1)
		} else {
			buf = append(buf, 0)
		}
		buf = binary.LittleEndian.AppendUint64(buf, uint64(rule.ID))
		for _, scope := range scopes {
			m := d.members[routeMemberKey{a.ID, scope}]
			buf = binary.LittleEndian.AppendUint64(buf, uint64(m.group))
			buf = binary.LittleEndian.AppendUint64(buf, uint64(m.generation))
			if m.version > 0 {
				buf = append(buf, 1)
			} else {
				buf = append(buf, 0)
			}
			buf = binary.AppendUvarint(buf, uint64(len(m.host)))
			buf = append(buf, m.host...)
		}
		stored, ok := sets[string(buf)]
		if !ok {
			rows, err := d.decide(a, lines[:0])
			if err != nil {
				return nil, err
			}
			lines = rows
			for i := range rows {
				rows[i].User, rows[i].RelationVersion = 0, 0
			}
			stored = slices.Clip(slices.Clone(rows))
			sets[string(buf)] = stored
		}
		if len(stored) > 0 {
			view[a.ID] = stored
		}
	}
	return view, nil
}

// RouteAudit captures the inputs of a migration comparison. Its size scales
// with the input tables, not subscribers multiplied by visible nodes.
// Batch resolves selected accounts after the caller has staged a cutover in
// the same transaction. No query, global cache or shared mutation is involved.
type RouteAudit struct {
	data   routeDataset
	byUser map[int64]int
}

func NewRouteAudit(ctx context.Context, q DispatchQueryer, at int64, legacy bool) (*RouteAudit, error) {
	mode := routeRequest
	if legacy {
		mode = routeLegacy
	}
	var audit *RouteAudit
	err := withRouteRead(ctx, q, func(q DispatchQueryer) error {
		d, err := loadRouteDataset(ctx, q, at, nil, nil, mode, false)
		if err != nil {
			return err
		}
		// A site-wide override can suppress each ordinary decision. The
		// audit of underlying routes still needs every membership.
		if !legacy && len(d.accounts) > 0 && d.members == nil {
			if err := d.readMembers(ctx, q, nil); err != nil {
				return err
			}
		}
		audit = &RouteAudit{data: *d, byUser: make(map[int64]int, len(d.accounts))}
		for i, a := range d.accounts {
			audit.byUser[a.ID] = i
		}
		return nil
	})
	return audit, err
}

// Batch preserves input order and returns complete, versioned decisions.
// IDs missing from the captured request-eligible set are skipped. Empty input
// is always empty, so a final partial batch cannot expand to the entire site.
func (b *RouteAudit) Batch(ctx context.Context, ids []int64, ignoreInsider bool, ua *string) ([]RouteDecision, error) {
	if b == nil {
		return nil, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []RouteDecision{}, nil
	}
	d := b.data
	d.hosts = nil
	d.extras = nil
	d.conditions = nil
	if ignoreInsider {
		d.insiders = nil
	}
	d.accounts = make([]routeAccount, 0, min(len(ids), len(b.byUser)))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		i, ok := b.byUser[id]
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		a := b.data.accounts[i]
		if ua != nil {
			a.ua, a.uaKnown = *ua, true
		}
		d.accounts = append(d.accounts, a)
	}
	return d.decisions(ctx)
}
