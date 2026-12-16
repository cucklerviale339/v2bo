package admin

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	u "forest/go-api/internal/user"
)

// The paste dialog accepts only the unfiltered or valid-only roster of one
// scope. Resolve exact IDs and emails in a single snapshot without projecting
// every node or consulting receipt history. No assignment is made here.
type RouteSelection struct {
	IDs      []int64  `json:"ids"`
	Missing  []string `json:"missing"`
	Assigned int      `json:"assigned"`
}

func readRouteSelection(ctx context.Context, tx *sql.Tx, st RouteState, q RouteQuery) (RouteSelection, error) {
	out := RouteSelection{IDs: []int64{}, Missing: []string{}}
	if q.Address < 0 || (q.Address == 0) != q.Feedback || len(q.Selection) == 0 || len(q.Selection) > 50000 {
		return out, errors.New("请选择节点地址组，每次核对 1 到 50,000 项")
	}
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM v2_node_address_group WHERE id=$1 AND enabled=1)", q.Address).Scan(&enabled); err != nil {
		return out, err
	}
	if !enabled && !q.Feedback {
		return out, errors.New("节点范围不存在或已归档")
	}
	ids := []int64{}
	mails := []string{}
	requested := map[string]bool{}
	order := make([]string, 0, len(q.Selection))
	for _, raw := range q.Selection {
		key := strings.ToLower(strings.TrimSpace(raw))
		if len(key) == 0 || len(key) > 512 || strings.ContainsRune(key, 0) {
			return out, errors.New("名单含有空值或过长的项目，请重新核对")
		}
		number := strings.TrimPrefix(key, "#")
		id, err := strconv.ParseInt(number, 10, 64)
		isID := err == nil && id > 0 && strconv.FormatInt(id, 10) == number
		if isID {
			key = number
		}
		if requested[key] {
			continue
		}
		requested[key] = true
		order = append(order, key)
		if isID {
			ids = append(ids, id)
		} else if strings.Contains(key, "@") {
			mails = append(mails, key)
		}
	}
	found := map[string]int64{}
	selected := map[int64]bool{}
	// A union of keys lets PostgreSQL hash the pasted roster once rather
	// than comparing every account with two large arrays through an OR.
	err := scanRouteRows(ctx, tx, `WITH wanted AS (
 SELECT id FROM unnest($3::bigint[]) AS t(id)
 UNION SELECT u.id FROM v2_user u JOIN unnest($4::text[]) AS m(email) ON lower(u.email)=m.email
 )
 SELECT u.id,lower(u.email),COALESCE(`+u.AddressValidSQL()+`,false),CASE WHEN $2::integer=0 THEN EXISTS (SELECT FROM v2_entry_feedback_member f WHERE f.user_id=u.id) ELSE a.group_id IS NOT NULL END
 FROM wanted w JOIN v2_user u ON u.id=w.id
 LEFT JOIN v2_entry_assignment a ON a.user_id=u.id AND a.address_id=$2`, func(rows *sql.Rows) error {
		var id int64
		var email string
		var valid, assigned bool
		if err := rows.Scan(&id, &email, &valid, &assigned); err != nil {
			return err
		}
		key := strconv.FormatInt(id, 10)
		// Refuse an ambiguous email even if one of its accounts is expired.
		// A pasted ID is always unambiguous.
		if requested[email] && strings.Contains(email, "@") {
			if prev := found[email]; prev != 0 && prev != id {
				return errors.New("名单中有邮箱对应多个账号，请改用用户 ID")
			}
			found[email] = id
		}
		if q.Valid && !valid {
			return nil
		}
		if requested[key] {
			found[key] = id
		}
		selected[id] = true
		if assigned {
			out.Assigned++
		}
		return nil
	}, st.At, q.Address, ids, mails)
	if err != nil {
		return RouteSelection{}, err
	}
	for _, name := range order {
		if !selected[found[name]] {
			out.Missing = append(out.Missing, name)
		}
	}
	out.IDs = sortedRouteKeys(selected)
	return out, nil
}
