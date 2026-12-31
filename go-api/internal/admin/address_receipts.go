package admin

import (
	"context"
	"database/sql"

	u "forest/go-api/internal/user"
)

// Read existing receipts only. A saved host alone does not prove that a
// particular group sent it. Fixed/default/direct nodes have no group receipt.
// Counts are distinct active people per current host. Several nodes can share
// the same host, and a member can have both an ordinary and a global assignment.
type AddressReceiptCounts struct {
	Users int
	Last  int64
}

func addressGroupReceipts(ctx context.Context, tx *sql.Tx, id, at int64, members []u.AddressMember) (map[string]AddressReceiptCounts, error) {
	// Keep one slice per subscriber, not a second copy of the complete
	// user × node index. Most groups have dozens of nodes per subscriber.
	byUser := make(map[int64][]u.AddressRoute)
	counts := map[string]AddressReceiptCounts{}
	for _, m := range members {
		if !m.Valid || m.Outside {
			continue
		}
		for i := range m.Routes {
			r := &m.Routes[i]
			if r.GroupID > 0 && r.Node != "" && r.Host != "" {
				byUser[m.ID] = m.Routes
				counts[r.Host] = AddressReceiptCounts{}
			}
		}
	}
	if len(byUser) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT user_id,node,group_id,generation,root_id,origin_host,
 host,ordinary_revision,relation_version,delivered_at FROM v2_entry_observation
 WHERE address_id=$1 AND delivered_at>$2 AND delivered_at<=$3`, id, at-86400, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type recipient struct {
		uid  int64
		host string
	}
	seen := map[recipient]bool{}
	for rows.Next() {
		var uid int64
		var o u.AddressRoute
		if err = rows.Scan(&uid, &o.Node, &o.GroupID, &o.Generation, &o.Root, &o.Origin, &o.Host,
			&o.OrdinaryRevision, &o.RelationVersion, &o.ReceivedAt); err != nil {
			return nil, err
		}
		routes := byUser[uid]
		for i := range routes {
			r := &routes[i]
			if r.Node != o.Node || r.GroupID <= 0 || r.GroupID != o.GroupID || r.Generation != o.Generation || r.Root != o.Root ||
				r.Origin != o.Origin || r.Host != o.Host || r.OrdinaryRevision != o.OrdinaryRevision || r.RelationVersion != o.RelationVersion {
				continue
			}
			r.ReceivedAt = o.ReceivedAt
			n := counts[r.Host]
			key := recipient{uid, r.Host}
			if !seen[key] {
				n.Users++
				seen[key] = true
			}
			n.Last = max(n.Last, o.ReceivedAt)
			counts[r.Host] = n
			break
		}
	}
	return counts, rows.Err()
}
