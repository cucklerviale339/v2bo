package admin

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	usersvc "forest/go-api/internal/user"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// A group is a destination. Business ownership stays on each relation even
// when the receiving group has a different root.
type entryKey struct {
	Root   int64  `json:"root"`
	Origin string `json:"origin"`
	User   int64  `json:"usr"`
}
type entryRelation struct {
	entryKey
	Group   int64 `json:"grp"`
	Version int64 `json:"ver"`
}
type entryGroup struct {
	ID, Root, Parent, Legacy, Monitor, Revision, Round, Port, MonitorVersion, OrdinaryID, OrdinaryRevision int64
	Host, Name, Scope, Kind, Role, Policy, Ordinary                                                        string
	Active, Manual, Frozen, Enabled                                                                        bool
}
type entryState struct {
	Groups    map[int64]entryGroup
	Relations []entryRelation
	ByKey     map[entryKey]entryRelation
	Accounts  map[int64]bool
	Omitted   map[int64]string
	Routes    []usersvc.EntryRoute
}
type entryTransition struct {
	Before, After entryRelation
	Prior, Next   entryGroup
	Nodes         []string
}
type entryTrace struct {
	FeedbackResidual string `json:",omitempty"`
	Group            entryGroup
	Relations        []entryRelation
	Destinations     []entryGroup
	After            []entryRelation
	RouteKeys        map[string][]string
	Ownership        string
	Failure          int64
}

func entryDigest(x any) string {
	b, err := json.Marshal(x)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func entryJSON(x any) string {
	b, err := json.Marshal(x)
	if err != nil {
		panic(err)
	}
	return string(b)
}
func entryRouteKey(r usersvc.EntryRoute) entryKey {
	root := r.Root
	if r.Origin == "*" {
		root = 0
	}
	return entryKey{root, r.Origin, r.User}
}
func entryNode(r usersvc.EntryRoute) string { return fmt.Sprintf("%d/%s", r.Address, r.Node) }

func entryGroups(ctx context.Context, tx *sql.Tx, ids []int64) (map[int64]entryGroup, error) {
	rows, err := tx.QueryContext(ctx, `SELECT g.id,g.root_id,g.parent_id,g.legacy_root_id,COALESCE(NULLIF(g.temporary_monitor_id,0),g.monitor_id),g.revision,g.generation,
 COALESCE(m.check_port,0),COALESCE(m.version,0),g.ordinary_address_group_id,g.ordinary_entry_revision,
 COALESCE(NULLIF(g.temporary_host,''),g.host),g.name,g.route_scope,g.kind,g.lifecycle_role,g.policy,g.ordinary_host,g.active,g.manual_only,g.roster_frozen,
 COALESCE(m.enabled AND NOT m.deleted AND m.host=COALESCE(NULLIF(g.temporary_host,''),g.host),false)
 FROM v2_dispatch_investigation_group g LEFT JOIN v2_dispatch_monitor m ON m.id=COALESCE(NULLIF(g.temporary_monitor_id,0),g.monitor_id)
 WHERE (cardinality($1::bigint[])=0 AND g.active) OR g.id=ANY($1::bigint[]) ORDER BY g.id`, append([]int64{}, ids...))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := map[int64]entryGroup{}
	for rows.Next() {
		var g entryGroup
		if err = rows.Scan(&g.ID, &g.Root, &g.Parent, &g.Legacy, &g.Monitor, &g.Revision, &g.Round, &g.Port, &g.MonitorVersion, &g.OrdinaryID, &g.OrdinaryRevision, &g.Host, &g.Name, &g.Scope, &g.Kind, &g.Role, &g.Policy, &g.Ordinary, &g.Active, &g.Manual, &g.Frozen, &g.Enabled); err != nil {
			return nil, err
		}
		groups[g.ID] = g
	}
	return groups, rows.Err()
}

func entryRelations(ctx context.Context, tx *sql.Tx, ids []int64) ([]entryRelation, error) {
	return queryEntryRelations(ctx, tx, ids, false)
}

func queryEntryRelations(ctx context.Context, tx *sql.Tx, ids []int64, byUser bool) ([]entryRelation, error) {
	filter := "cardinality($1::bigint[])=0 OR group_id=ANY($1::bigint[])"
	if byUser {
		if len(ids) == 0 {
			return nil, nil
		}
		filter = "user_id=ANY($1::bigint[])"
	}
	rows, err := tx.QueryContext(ctx, `SELECT root_id,origin_host,user_id,group_id,entry_version FROM v2_dispatch_investigation_member
 WHERE `+filter+`
 UNION ALL SELECT 0,'*',user_id,group_id,entry_version FROM v2_dispatch_global_member WHERE `+filter+`
 ORDER BY 1,2,3,4`, append([]int64{}, ids...))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []entryRelation
	for rows.Next() {
		var m entryRelation
		if err = rows.Scan(&m.Root, &m.Origin, &m.User, &m.Group, &m.Version); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// Detail requests include previous members whose pending change still
// needs evidence, and all competing assignments of those users. Mutation
// plans and the site board always compare the complete site.
func allocationDetailUsers(ctx context.Context, tx *sql.Tx, group int64) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT user_id FROM v2_dispatch_investigation_member WHERE group_id=$1
 UNION SELECT user_id FROM v2_dispatch_global_member WHERE group_id=$1
 UNION SELECT x.user_id FROM v2_entry_expected x JOIN v2_entry_change c ON c.id=x.change_id
 WHERE c.group_id=$1 OR (c.summary->>'Destination')::bigint=$1`, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []int64{}
	for rows.Next() {
		var uid int64
		if err = rows.Scan(&uid); err != nil {
			return nil, err
		}
		users = append(users, uid)
	}
	return users, rows.Err()
}

func currentEntryState(ctx context.Context, tx *sql.Tx, now int64) (entryState, error) {
	return readEntryState(ctx, tx, now, 0)
}

func readEntryState(ctx context.Context, tx *sql.Tx, now, detail int64) (entryState, error) {
	var st entryState
	var e error
	if st.Groups, e = entryGroups(ctx, tx, nil); e != nil {
		return st, e
	}
	var ids []int64
	if detail > 0 {
		if ids, e = allocationDetailUsers(ctx, tx, detail); e != nil {
			return st, e
		}
	}
	if st.Relations, e = queryEntryRelations(ctx, tx, ids, detail > 0); e != nil {
		return st, e
	}
	if detail == 0 {
		st.ByKey = make(map[entryKey]entryRelation, len(st.Relations))
		for _, m := range st.Relations {
			st.ByKey[m.entryKey] = m
		}
	}
	// An expired account remains on the roster. A deleted account does not.
	st.Accounts = make(map[int64]bool)
	rows, err := tx.QueryContext(ctx, `SELECT u.id,COALESCE(p.id IS NOT NULL AND `+usersvc.AddressValidSQL()+`,false)
 FROM v2_user u LEFT JOIN v2_plan p ON p.id=u.plan_id WHERE u.id=ANY($2::bigint[])`, now, entryIDs(st.Relations))
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var id int64
		var valid bool
		if err = rows.Scan(&id, &valid); err != nil {
			rows.Close()
			return st, err
		}
		st.Accounts[id] = valid
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return st, err
	}
	st.Omitted = map[int64]string{}
	if detail > 0 {
		st.Routes, e = usersvc.EntryRoutesForUsers(ctx, tx, now, st.Omitted, ids)
	} else {
		st.Routes, e = usersvc.EntryRoutesWithReasons(ctx, tx, now, st.Omitted)
	}
	return st, e
}

func (st entryState) groupRows(group int64) []entryRelation {
	var out []entryRelation
	for _, r := range st.Relations {
		if r.Group == group {
			out = append(out, r)
		}
	}
	return out
}
func (st entryState) hits(group int64) map[entryKey][]usersvc.EntryRoute {
	out := map[entryKey][]usersvc.EntryRoute{}
	for _, r := range st.Routes {
		if r.Group == group {
			k := entryRouteKey(r)
			out[k] = append(out[k], r)
		}
	}
	return out
}
func (st entryState) roster(rows []entryRelation) int {
	count := 0
	for _, id := range entryIDs(rows) {
		if _, ok := st.Accounts[id]; ok {
			count++
		}
	}
	return count
}
func entryIDs(rows []entryRelation) []int64 {
	seen := map[int64]bool{}
	for _, m := range rows {
		seen[m.User] = true
	}
	ids := make([]int64, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func entryOwnership(ctx context.Context, tx *sql.Tx, host string) (string, error) {
	// Preserve the exact configured owner set (including disabled rules).
	var fingerprint string
	err := tx.QueryRowContext(ctx, `WITH refs AS (
 SELECT 'rule:'||id||':'||group_id AS ref FROM v2_node_address_rule WHERE lower(rtrim(host,'.'))=$1
 UNION ALL SELECT 'fixed:'||id FROM v2_node_address_group WHERE lower(rtrim(fixed_host,'.'))=$1
 UNION ALL SELECT 'special:'||id FROM v2_insider_rule WHERE lower(rtrim(host,'.'))=$1)
 SELECT COALESCE(string_agg(ref,',' ORDER BY ref),'') FROM refs`, host).Scan(&fingerprint)
	if err != nil {
		return "", err
	}
	base, err := usersvc.DispatchEntriesBeforeInvestigationFrom(ctx, tx)
	if err != nil {
		return "", err
	}
	for _, b := range base {
		if b.Host == host {
			sources := append([]string{}, b.Sources...)
			sort.Strings(sources)
			fingerprint += ":" + strings.Join(sources, "|")
		}
	}
	return entryDigest(fingerprint), nil
}

// Probe agents use nanosecond completion times. Older probes use counters.
// A restart interrupts the pair even when an older session can be traced.
func consecutiveEntrySamples(newer, older DispatchHistorySample, c dispatchSplitCandidate) bool {
	return !newer.RecordedRestartBefore && !newer.UnverifiedRestartBefore &&
		newer.RunID == c.RunID && older.RunID == c.RunID &&
		newer.Version == c.Version && older.Version == c.Version &&
		dispatchEvidenceFollows(newer, older, c) &&
		newer.ReportedAt-older.ReportedAt <= c.Interval+(c.Timeout+999)/1000+5
}

func (s *DBService) entryHealthy(ctx context.Context, tx *sql.Tx, g entryGroup, since int64) (string, error) {
	var host string
	var version, port int64
	err := tx.QueryRowContext(ctx, `SELECT host,version,check_port FROM v2_dispatch_monitor WHERE id=$1 AND enabled AND NOT deleted`, g.Monitor).Scan(&host, &version, &port)
	if err == sql.ErrNoRows {
		return "原监控已停用或移除", nil
	}
	if err != nil {
		return "", err
	}
	if host != g.Host || version != g.MonitorVersion || port != g.Port {
		return "原监控身份、配置或端口发生变化", nil
	}
	_, states, fresh, err := investigationProbeConfig(ctx, tx, g.Monitor)
	if err != nil {
		return "", err
	}
	if !fresh {
		return "原入口缺少当前轮次的健康证据", nil
	}
	for _, p := range states {
		if s.dispatchProbeResetBlocked(p.ProbeID) || !p.Success || p.Reported < since {
			return "原入口仍有探针异常或尚未复测", nil
		}
		samples, e := investigationSamplesLimit(ctx, tx, p.dispatchSplitCandidate, since, 2)
		if e != nil {
			return "", e
		}
		if len(samples) >= 2 {
			resolved, e := netip.ParseAddr(p.ResolvedIP)
			if e != nil || resolved.IsUnspecified() || samples[0].ResolvedIP != p.ResolvedIP || samples[1].ResolvedIP != p.ResolvedIP {
				return "原入口解析目标变化或缺少证据，请复核", nil
			}
			if ip, err := netip.ParseAddr(g.Host); err == nil && ip.Unmap() != resolved.Unmap() {
				return "复测目标与原入口地址不一致", nil
			}
		}
		if len(samples) < 2 || !samples[0].Success || !samples[1].Success || samples[0].ReportedAt != p.Reported ||
			samples[0].Host != g.Host || samples[1].Host != g.Host || samples[0].Port != g.Port || samples[1].Port != g.Port ||
			samples[0].Sequence != p.Sequence || !consecutiveEntrySamples(samples[0], samples[1], p.dispatchSplitCandidate) || samples[1].ReportedAt < since ||
			!dispatchPoolStateFresh(sql.NullInt64{Int64: samples[1].ReportedAt, Valid: true}, time.Now().Unix(), p.Interval, p.Timeout) {
			return "等待原入口连续两次健康探测", nil
		}
	}
	return "", nil
}

// Compare every node and every relation, including other business assignments
// of the same person. Only the selected destinations may change.
func verifyEntryChange(old, next entryState, targets map[entryKey]int64) error {
	if len(old.Relations) != len(next.Relations) || len(old.Routes) != len(next.Routes) {
		return splitEditInvalid("分配关系或有效节点数量变化，已回滚")
	}
	for _, m := range old.Relations {
		n, ok := next.ByKey[m.entryKey]
		dest := targets[m.entryKey]
		if !ok || (dest == 0 && n != m) || (dest > 0 && n.Group != dest) {
			return splitEditInvalid("成员关系与确认范围不符，已回滚")
		}
	}
	for i, r := range old.Routes {
		n := next.Routes[i]
		if dest := targets[entryRouteKey(r)]; dest > 0 {
			g := next.Groups[dest]
			r.Group, r.Host = dest, g.Host
			r.Version = next.ByKey[entryRouteKey(r)].Version
			if r.Origin == "*" {
				r.Root = g.Root
			}
		}
		if r.Group > 0 {
			r.Round = next.Groups[r.Group].Round
		}
		if r != n {
			return splitEditInvalid("核对发现其他节点、来源或分配发生变化，已回滚")
		}
	}
	return nil
}
