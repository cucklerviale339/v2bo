package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	u "forest/go-api/internal/user"
	"golang.org/x/sync/singleflight"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type AddressQuery struct {
	From, To                      int64
	Page                          int
	Rule, User, Probe, Allocation int64
	Revision                      string
	RuleIDs                       map[int64]bool
	Mode, Filter, Host, Search    string
	Preview, Fresh                bool
}
type cachedAddress struct {
	at     time.Time
	report AddressReport
	stamp  string
}
type addressCache struct {
	sync.Mutex
	seq    uint64
	flight singleflight.Group
	items  map[string]cachedAddress
}

func (c *addressCache) clear() { c.Lock(); defer c.Unlock(); c.seq++; c.items = nil }
func matchesView(m u.AddressMember, filter string, health map[string]string) bool {
	if m.Outside {
		return filter == "全部账号"
	}
	switch filter {
	case "全部账号":
		return true
	case "变化":
		return m.Changed
	case "其他来源":
		if !m.Valid || len(m.Routes) == 0 {
			return false
		}
		for _, route := range m.Routes {
			switch route.Source {
			case "直接下发", "业务分组", "全站分组":
				return false
			}
		}
		return true
	case "未命中":
		return m.Unmatched()
	case "按条件下发":
		if m.Valid {
			for _, r := range m.Routes {
				if r.ByBranch {
					return true
				}
			}
		}
		return false
	case "已绑定成员":
		return m.BoundGroup > 0
	case "按成员下发":
		return m.BoundGroup > 0 && m.Valid && memberUsesBinding(m)
	case "成员被覆盖":
		return m.BoundGroup > 0 && m.Valid && len(m.Routes) > 0 && !memberUsesBinding(m)
	case "回退用户":
		return m.Valid && m.Rule > 0 && len(m.Routes) > 0 && !matchesView(m, "直发", nil)
	case "无可见节点":
		return m.Valid && len(m.Routes) == 0
	case "", "有效订阅":
		return m.Valid
	}
	if !m.Valid {
		return false
	}
	for _, r := range m.Routes {
		switch filter {
		case "直接下发", "业务分组", "全站分组", "节点原址", "统一入口", "额外节点":
			if r.Source == filter {
				return true
			}
		case "近24小时分组回执":
			if r.GroupID > 0 && r.ReceivedAt > 0 {
				return true
			}
		case "直发":
			if r.Source == "直接下发" {
				return true
			}
		case "分组覆盖":
			if r.Source == "业务分组" || r.Source == "全站分组" {
				return true
			}
		case "异常", "局部异常":
			if health[r.Host] == filter {
				return true
			}
		case "已删除", "未监控", "数据不足":
			if health[r.Host] == filter {
				return true
			}
		case "监控不全":
			if health[r.Host] != "异常" && health[r.Host] != "正常" && health[r.Host] != "局部异常" {
				return true
			}
		}
	}
	return false
}
func matchMember(m u.AddressMember, q AddressQuery, health map[string]string) bool {
	if q.RuleIDs != nil && !q.RuleIDs[m.Rule] {
		return false
	}
	if q.Host != "" || q.Allocation > 0 {
		// Group, status and host must match one route, not a rule number,
		// underlying membership or the root of another node.
		var selected []u.AddressRoute
		for _, r := range m.Routes {
			if (q.Host == "" || r.Host == q.Host) && (q.Allocation == 0 || r.GroupID == q.Allocation) {
				selected = append(selected, r)
			}
		}
		if len(selected) == 0 {
			return false
		}
		m.Routes = selected
	}
	if q.Rule > 0 && q.Rule != m.Rule || !matchesView(m, q.Filter, health) {
		return false
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	if n, err := strconv.ParseInt(needle, 10, 64); err == nil {
		return m.ID == n
	}
	if needle == "" {
		return true
	}
	if strings.HasPrefix(needle, "#") {
		if id, e := strconv.ParseInt(strings.TrimPrefix(needle, "#"), 10, 64); e == nil && id > 0 {
			if id == m.Rule || id == m.BoundGroup {
				return true
			}
			for _, r := range m.Routes {
				if id == r.GroupID || id == r.Root {
					return true
				}
			}
			return false
		}
	}
	found := strings.Contains(strings.ToLower(fmt.Sprintf("%d %s #%d %s", m.ID, m.Email, m.Rule, m.Config)), needle)
	for _, r := range m.Routes {
		if !found {
			found = strings.Contains(strings.ToLower(fmt.Sprintf("%s %s #%d #%d", r.Host, r.Source, r.GroupID, r.Root)), needle)
		}
	}

	return found
}
func (s *DBService) AddressPage(ctx context.Context, id int64, q AddressQuery) (any, error) {
	if s.db == nil {
		return nil, ErrUnavailable
	}
	if q.Mode == "overview" {
		return s.addressOverview(ctx)
	}
	if q.Mode == "path" {
		return s.addressPath(ctx, q.User)
	}
	if q.Mode == "trend" {
		return s.addressTrend(ctx, id, q.Rule)
	}
	if q.Mode == "carriers" {
		return carrierRecords(ctx, s.db)
	}
	if q.Mode == "versions" {
		return s.addressVersions(ctx, id, q.Rule, q.Page)
	}
	if q.Mode == "history" {
		tx, err := s.addressMemberSnapshot(ctx, q.User)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		return addressHistory(ctx, tx, id, q)
	}
	if q.Mode == "audit" || q.Mode == "samples" {
		return addressHistory(ctx, s.db, id, q)
	}
	c := &s.addressCache
	if q.Preview && !addressPreviewAllowed() {
		return nil, splitEditInvalid("当前未开放此预览")
	}
	if q.Fresh {
		c.clear()
	}
	c.Lock()
	seq := c.seq
	key := fmt.Sprint(id, ":", q.Preview, ":", seq)
	item, hit := c.items[key]
	c.Unlock()
	stamp, err := s.addressStamp(ctx)
	if err != nil {
		return nil, err
	}
	if !hit || item.stamp != stamp || time.Since(item.at) > 12*time.Second {
		value, err, _ := c.flight.Do(key+stamp, func() (any, error) {
			report, err := s.NodeAddressReport(context.WithoutCancel(ctx), id, -1, q.Preview)
			if err != nil {
				return nil, err
			}
			next := cachedAddress{time.Now(), report, stamp}
			c.Lock()
			defer c.Unlock()
			if seq == c.seq {
				if c.items == nil || len(c.items) >= 6 {
					c.items = map[string]cachedAddress{}
				}
				c.items[key] = next
			}
			return next, nil
		})
		if err != nil {
			return nil, err
		}
		item = value.(cachedAddress)
	}
	out := item.report
	if q.Mode != "members" && q.Rule == 0 {
		return out, nil
	}
	if q.Revision != "" && q.Revision != out.Revision {
		return nil, splitEditInvalid("地址组配置已变更，请刷新入口列表后重新查看")
	}
	page := max(1, min(10000000, q.Page))
	start := (page - 1) * 20
	total := 0
	members := make([]u.AddressMember, 0, 20)
	candidates := out.All
	if target, err := strconv.ParseInt(strings.TrimSpace(q.Search), 10, 64); err == nil {
		pos := sort.Search(len(candidates), func(i int) bool { return candidates[i].ID >= target })
		if pos < len(candidates) && candidates[pos].ID == target {
			candidates = candidates[pos : pos+1]
		} else {
			candidates = nil
		}
	}
	for _, m := range candidates {
		if !matchMember(m, q, out.Health) {
			continue
		}
		// Keep the last nonempty page if memberships shrink while paging.
		if total <= start && total%20 == 0 {
			members = members[:0]
		}
		if total < start+20 {
			members = append(members, m)
		}
		total++
	}
	page = min(page, max(1, (total+19)/20))
	health := map[string]string{}
	for _, m := range members {
		for _, r := range m.Routes {
			health[r.Host] = out.Health[r.Host]
		}
	}
	return map[string]any{"Rows": members, "Page": page, "Total": total, "At": out.At, "Generated": out.Generated, "Health": health, "Revision": out.Revision}, nil
}

// Visibility and detail reads share a single snapshot. A bookmarked profile
// must stop returning data when the member leaves the public address list.
func (s *DBService) addressMemberSnapshot(ctx context.Context, uid int64) (*sql.Tx, error) {
	if uid < 1 {
		return nil, splitEditInvalid("请选择用户")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	excluded, err := u.AddressExclusions(ctx, tx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	var visible bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM v2_user WHERE id=$1)", uid).Scan(&visible); err != nil {
		tx.Rollback()
		return nil, err
	}
	if !visible || excluded(uid) {
		tx.Rollback()
		return nil, splitEditInvalid("该账号不在入口管理的可见范围内")
	}
	return tx, nil
}
func addressHistory(ctx context.Context, db dispatchQueryer, id int64, q AddressQuery) (any, error) {
	var query string
	args := []any{id}
	switch q.Mode {
	case "history":
		if q.User <= 0 {
			return nil, splitEditInvalid("请选择用户")
		}
		if q.From < 0 || q.To < 0 || q.To > 0 && q.To < q.From {
			return nil, splitEditInvalid("请选择有效时间范围")
		}
		args = []any{q.User, q.From, q.To}
		query = `SELECT json_build_object('at',at,'hosts',hosts,'evidence',evidence) FROM v2_address_delivery WHERE user_id=$1 AND ($2::bigint=0 OR at>=$2) AND ($3::bigint=0 OR at<=$3) ORDER BY id DESC LIMIT 20`
	case "audit":
		query = `SELECT json_build_object('at',at,'actor',actor,'action',action,'name',snapshot->'group'->>'name','count',jsonb_array_length(snapshot->'rules')) FROM v2_address_audit WHERE group_id=$1 ORDER BY id DESC LIMIT 50`
	case "samples":
		args = []any{q.Host, q.Probe}
		query = `SELECT json_build_object('at',h.created_at,'ok',h.success,'port',h.port,'seq',h.sequence)
FROM v2_dispatch_monitor m JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id
JOIN v2_dispatch_history h ON h.target_id=m.id AND h.version=m.version AND h.port=m.check_port
 AND h.probe_id=b.probe_id AND h.run_id=b.run_id AND h.host=m.host
WHERE m.host=$1 AND b.probe_id=$2 AND NOT m.deleted AND h.source='entry' AND h.kind='sample'
ORDER BY h.sequence DESC,h.id DESC LIMIT 100`
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	data := []json.RawMessage{}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		data = append(data, b)
	}
	return data, rows.Err()
}

// Detect committed changes made by server management, investigation jobs,
// monitor updates or another API process without installing write triggers.
// The 12-second TTL also bounds time-based expiry between database changes.
var addressStampSQL = func() string {
	var parts []string
	for _, table := range []string{
		"v2_node_address_group", "v2_node_address_rule", "v2_node_address_binding", "v2_insider_rule",
		"v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_global_member",
		"v2_server_v2node", "v2_server_vmess", "v2_server_vless", "v2_server_shadowsocks", "v2_server_trojan",
		"v2_server_tuic", "v2_server_hysteria", "v2_server_anytls", "v2_plan", "v2_user",
		"v2_dispatch_monitor", "v2_dispatch_monitor_probe", "v2_dispatch_monitor_state", "v2_dns_probe",
		"v2_address_rule_daily", "v2_address_probe_carrier",
		"v2_entry_scope", "v2_entry_scope_member", "v2_entry_branch", "v2_entry_migrations", "v2_entry_maintenance",
	} {
		parts = append(parts, "(SELECT count(*)::text||':'||COALESCE(sum(xmin::text::bigint),0)::text FROM "+table+")")
	}
	parts = append(parts, "(SELECT COALESCE(max(id),0)::text FROM v2_subscribe_access_log)")
	return "SELECT concat_ws('|'," + strings.Join(parts, ",") + ")"
}()

func (s *DBService) addressStamp(ctx context.Context) (string, error) {
	var token string
	err := s.db.QueryRowContext(ctx, addressStampSQL).Scan(&token)
	return token, err
}
