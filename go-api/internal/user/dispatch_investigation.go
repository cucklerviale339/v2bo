package user

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"forest/go-api/internal/platform/postgres"
	"forest/go-api/internal/platform/userselector"
)

// The host serializes as an ordinary string. The private round identity follows
// the actual rendered server, so a late response cannot credit a newer round.
type InvestigationHost struct {
	Value                                 string
	GroupID, Generation, OrdinaryRevision int64
	RootID, AddressID, RelationVersion    int64
	OriginHost, Node                      string
}

func (h InvestigationHost) String() string               { return h.Value }
func (h InvestigationHost) MarshalJSON() ([]byte, error) { return json.Marshal(h.Value) }

type InvestigationAssignment struct {
	SourceID                            int64
	GroupID, RootID, UserID, Generation int64
	OriginHost, Host                    string
	OrdinaryAddressGroupID              int64
	OrdinaryRevision                    int64
	OrdinaryHost                        string
	RelationVersion                     int64
	// BoundAddresses belongs to the user and membership, not the current IP.
	// Comma delimiters keep this comparable and avoid partial ID matches.
	BoundAddresses string
}

func (a InvestigationAssignment) isBound(id int64) bool {
	return id > 0 && a.BoundAddresses != "" && strings.Contains(a.BoundAddresses, ","+strconv.FormatInt(id, 10)+",")
}

func (a InvestigationAssignment) hostForAddressGroup(id int64) string {
	if a.OrdinaryAddressGroupID > 0 && a.OrdinaryHost != "" {
		if id == a.OrdinaryAddressGroupID {
			return a.OrdinaryHost
		}
		// The node's own address selection remains in effect outside the
		// address group assigned to this ordinary entry.
		return ""
	}
	return a.Host
}

type InvestigationMembers struct {
	Host               string
	IDs                map[int64]bool
	DirectUntilFailure bool
}

func NormalizeDispatchHost(host string) string {
	host = strings.TrimSpace(host)
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && ip.Zone() == "" {
		return ip.Unmap().String()
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func DispatchEntryContains(e DispatchEntry, id int64) bool {
	return userselector.MatchesIDs(e.UserIDs, id) || userselector.MatchesRanges(e.UserIDRanges, id)
}

func LoadInvestigationAssignments(ctx context.Context, q DispatchQueryer, userID int64) ([]InvestigationAssignment, error) {
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return nil, err
	}
	if active {
		return nil, fmt.Errorf("本站已切换为按地址组分配，旧调查名单不可用于下发")
	}
	return loadInvestigationAssignments(ctx, q, userID, nil, 0)
}

// LoadInvestigationAssignmentsForUsers returns the complete winning relationships
// of each named account. Never turn an empty edit into a full-site read.
func LoadInvestigationAssignmentsForUsers(ctx context.Context, q DispatchQueryer, ids []int64) ([]InvestigationAssignment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return nil, err
	}
	if active {
		return nil, fmt.Errorf("本站已切换为按地址组分配，旧调查名单不可用于下发")
	}
	return queryInvestigationAssignments(ctx, q, 0, nil, 0, false, ids)
}

// Discovery only needs the ownership of candidate hosts. A business move
// affects its origin and destination. Global assignments can mask every host.
func DispatchEntriesForHostsFrom(ctx context.Context, q DispatchQueryer, hosts []string) ([]DispatchEntry, error) {
	if len(hosts) == 0 {
		return []DispatchEntry{}, nil
	}
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return nil, err
	}
	if active {
		entries, _, err := routeCatalog(ctx, q)
		if err != nil {
			return nil, err
		}
		return selectDispatchHosts(entries, hosts), nil
	}
	base, err := legacyEntriesBeforeInvestigation(ctx, q)
	if err != nil {
		return nil, err
	}
	base, err = discoveryEntrySources(ctx, q, base, hosts)
	if err != nil {
		return nil, err
	}
	selected, err := loadCatalogAssignments(ctx, q, hosts, 0)
	if err != nil {
		return nil, err
	}
	entries, _, err := investigationCatalogForAssignments(base, selected)
	if err != nil {
		return nil, err
	}
	return selectDispatchHosts(entries, hosts), nil
}

func selectDispatchHosts(entries []DispatchEntry, hosts []string) []DispatchEntry {
	wanted := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		wanted[NormalizeDispatchHost(host)] = true
	}
	result := make([]DispatchEntry, 0, len(wanted))
	for _, e := range entries {
		if wanted[e.Host] {
			result = append(result, e)
		}
	}
	return result
}

// A healthy group's observation only needs its own active accounts.
// Global coverage is still checked by the business anti-join. Always
// reload the full catalog before any action that can change routing.
func InvestigationMembersForGroup(ctx context.Context, q DispatchQueryer, group int64) (map[int64]InvestigationMembers, error) {
	if group <= 0 {
		return nil, fmt.Errorf("invalid group")
	}
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return nil, err
	}
	if active {
		_, members, err := routeCatalog(ctx, q)
		if err != nil {
			return nil, err
		}
		out := map[int64]InvestigationMembers{}
		if m, ok := members[group]; ok {
			out[group] = m
		}
		return out, nil
	}
	base, err := legacyEntriesBeforeInvestigation(ctx, q)
	if err != nil {
		return nil, err
	}
	assigned, err := loadCatalogAssignments(ctx, q, nil, group)
	if err != nil {
		return nil, err
	}
	_, members, err := investigationCatalogForAssignments(base, assigned)
	return members, err
}

func loadInvestigationAssignments(ctx context.Context, q DispatchQueryer, userID int64, hosts []string, group int64) ([]InvestigationAssignment, error) {
	return readInvestigationAssignments(ctx, q, userID, hosts, group, false)
}

// Share the account and global-override predicates with the full subscription
// query. Frozen rows whose accounts were deleted cannot activate a monitor.
const (
	businessAssignmentFrom = ` FROM v2_dispatch_investigation_group g JOIN v2_dispatch_investigation_member m ON g.id=m.group_id JOIN v2_user u ON u.id=m.user_id`
	globalAssignmentFrom   = ` FROM v2_dispatch_global_member w JOIN v2_user u ON u.id=w.user_id JOIN v2_dispatch_investigation_group g ON g.id=w.group_id`
	assignmentCovered      = `EXISTS(SELECT 1 FROM v2_dispatch_global_member w JOIN v2_dispatch_investigation_group wg ON wg.id=w.group_id AND wg.active WHERE w.user_id=m.user_id)`
)

// Keep both projections on the same host/group predicates. Host selection
// includes all global overrides so that masking never depends on the filter.
func assignmentSelection(args []any, hosts []string, group int64) (string, string, []any) {
	param := "$" + strconv.Itoa(len(args)+1)
	if group > 0 {
		return " AND m.group_id=" + param + "::bigint", " AND w.group_id=" + param + "::bigint", append(args, group)
	}
	if len(hosts) > 0 {
		return " AND (m.origin_host=ANY(" + param + "::text[]) OR COALESCE(NULLIF(g.temporary_host,''),g.host)=ANY(" + param + "::text[]))", "", append(args, hosts)
	}
	return "", "", args
}

// The monitor inventory and the ownership catalog both consume sets of
// group, origin, host and user IDs. Their base has already been projected
// through projectScopedOrigins. Avoid a second full-site aggregation of
// address links and a sort of all versioned rows under the edit lock.
// Subscription, receipt, migration and move checks still use full rows.
func loadMonitorAssignments(ctx context.Context, q DispatchQueryer) ([]InvestigationAssignment, error) {
	return loadCatalogAssignments(ctx, q, nil, 0)
}

func loadCatalogAssignments(ctx context.Context, q DispatchQueryer, hosts []string, group int64) ([]InvestigationAssignment, error) {
	filter, globalFilter, args := assignmentSelection(nil, hosts, group)
	rows, err := q.QueryContext(ctx, `SELECT g.id,m.origin_host,COALESCE(NULLIF(g.temporary_host,''),g.host),
 g.ordinary_address_group_id,g.ordinary_host,string_agg(m.user_id::text,','),coalesce(m.source_id,0)`+businessAssignmentFrom+`
 WHERE g.active AND g.route_scope='business' AND NOT `+assignmentCovered+filter+`
 GROUP BY g.id,m.origin_host,m.source_id
 UNION ALL
 SELECT g.id,'*',COALESCE(NULLIF(g.temporary_host,''),g.host),0,'',string_agg(w.user_id::text,','),0`+globalAssignmentFrom+`
 WHERE g.active AND g.route_scope='global'`+globalFilter+` GROUP BY g.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InvestigationAssignment
	for rows.Next() {
		var a InvestigationAssignment
		var ids string
		if err := rows.Scan(&a.GroupID, &a.OriginHost, &a.Host, &a.OrdinaryAddressGroupID, &a.OrdinaryHost, &ids, &a.SourceID); err != nil {
			return nil, err
		}
		out = slices.Grow(out, 1+strings.Count(ids, ","))
		for raw := range strings.SplitSeq(ids, ",") {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return nil, err
			}
			a.UserID = id
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

// Only a migration audit needs the old business rows hidden by a global
// assignment. Keep them separate from the legacy request's winning rows.
func readInvestigationAssignments(ctx context.Context, q DispatchQueryer, userID int64, hosts []string, group int64, coveredOnly bool) ([]InvestigationAssignment, error) {
	return queryInvestigationAssignments(ctx, q, userID, hosts, group, coveredOnly, nil)
}

// A report already knows its eligible users. Limit both the membership
// scan and the address link aggregation to them, keeping every competing
// group per user. A non-nil empty list must never widen to all users.
func queryInvestigationAssignments(ctx context.Context, q DispatchQueryer, userID int64, hosts []string, group int64, coveredOnly bool, subscribers []int64) ([]InvestigationAssignment, error) {
	if userID < 0 || (subscribers != nil && len(subscribers) == 0) {
		return nil, nil
	}
	// Keep single-user reads on an equality predicate even after the
	// connection has switched to a generic plan. A zero-means-all OR
	// prevents use of the membership index for individual subscriptions.
	var args []any
	if userID > 0 {
		args = append(args, userID)
	}
	filter, globalFilter, args := assignmentSelection(args, hosts, group)
	// A frozen roster can outlive an account. Apply overrides only to accounts
	// that still exist, matching the roster used by automatic and manual actions.
	// The underlying configured ID ranges remain independent of account state.
	// Build address sets once per query. A freshly populated table may still
	// have the statistics of an empty one. A correlated aggregate in this
	// path would then scan every link for every account. Keep a point lookup
	// for a single subscription, independent of the size of the full roster.
	selection := ""
	if userID > 0 {
		selection = " WHERE s.user_id=$1::bigint"
		filter += " AND m.user_id=$1::bigint"
		globalFilter += " AND w.user_id=$1::bigint"
	} else if subscribers != nil {
		args = append(args, subscribers)
		match := fmt.Sprintf("=ANY($%d::bigint[])", len(args))
		selection = " WHERE s.user_id" + match
		filter += " AND m.user_id" + match
		globalFilter += " AND w.user_id" + match
	}
	// One statement keeps the assignments and address bindings on the same
	// database snapshot, including callers outside an explicit transaction.
	// PostgreSQL can cache a generic plan sized for just a few IDs. Joining
	// both grouping sets back to the roster then rescans the materialized
	// bindings for each member. Return the binding rows first and look up each
	// relationship once instead. A NULL link is the per-user global override.
	query := `SELECT m.group_id,m.root_id,m.user_id,m.origin_host,COALESCE(NULLIF(g.temporary_host,''),g.host),g.generation,g.ordinary_address_group_id,g.ordinary_host,g.ordinary_entry_revision,m.entry_version,m.link_id,NULL::text AS addresses,COALESCE(m.source_id,0)
 ` + businessAssignmentFrom + `
 WHERE g.active AND g.route_scope='business'` + filter
	if coveredOnly {
		query += " AND " + assignmentCovered
	} else {
		query += " AND NOT " + assignmentCovered + `
UNION ALL
SELECT g.id,g.root_id,w.user_id,'*',COALESCE(NULLIF(g.temporary_host,''),g.host),g.generation,0,'',0,w.entry_version,NULL::bigint,NULL::text,0
 ` + globalAssignmentFrom + `
 WHERE g.active AND g.route_scope='global'` + globalFilter
	}
	query += `
UNION ALL
SELECT 0,0,s.user_id,'','',0,0,'',0,0,s.link_id,','||string_agg(s.address_id::text,',' ORDER BY s.address_id)||',',0
 FROM v2_entry_scope_member s` + selection + ` GROUP BY GROUPING SETS ((s.user_id,s.link_id),(s.user_id))
 ORDER BY addresses NULLS LAST,2,3,4,1`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type bindingKey struct {
		user int64
		link sql.NullInt64
	}
	bindings := make(map[bindingKey]string)
	out := []InvestigationAssignment{}
	for rows.Next() {
		var v InvestigationAssignment
		var link sql.NullInt64
		var addresses sql.NullString
		if err = rows.Scan(&v.GroupID, &v.RootID, &v.UserID, &v.OriginHost, &v.Host, &v.Generation, &v.OrdinaryAddressGroupID, &v.OrdinaryHost, &v.OrdinaryRevision, &v.RelationVersion, &link, &addresses, &v.SourceID); err != nil {
			return nil, err
		}
		key := bindingKey{v.UserID, link}
		if addresses.Valid {
			bindings[key] = addresses.String
			continue
		}
		v.BoundAddresses = bindings[key]
		out = append(out, v)
	}
	return out, rows.Err()
}

func applyInvestigationAssignment(item map[string]any, assignments []InvestigationAssignment, addressGroupID int64) *InvestigationAssignment {
	host := NormalizeDispatchHost(fmt.Sprint(item["host"]))
	for i, a := range assignments {
		if a.OriginHost != "*" && a.OriginHost != host {
			continue
		}
		if entry := a.hostForAddressGroup(addressGroupID); entry != "" {
			applyAssignmentHost(item, a, addressGroupID, entry)
			return &assignments[i]
		}
	}
	return nil
}

func applyAssignmentHost(item map[string]any, a InvestigationAssignment, addressGroupID int64, entry string) {
	host := InvestigationHost{Value: entry, GroupID: a.GroupID, Generation: a.Generation, RootID: a.RootID, OriginHost: a.OriginHost, AddressID: addressGroupID, RelationVersion: a.RelationVersion}
	if id := mapInt64(item["id"]); id > 0 {
		host.Node = nodeAddressServerKey(fmt.Sprint(item["type"]), id)
	}
	if a.OrdinaryAddressGroupID > 0 && a.OrdinaryHost != "" {
		host.OrdinaryRevision = a.OrdinaryRevision
	}
	item["host"] = host
}

// Apply only to ownership already produced by the existing three address
// layers. Disabled/removed rules and nodes therefore do not reappear here.
func investigationCatalog(ctx context.Context, q DispatchQueryer, entries []DispatchEntry) ([]DispatchEntry, map[int64]InvestigationMembers, error) {
	assignments, err := loadCatalogAssignments(ctx, q, nil, 0)
	if err != nil {
		return nil, nil, err
	}
	return investigationCatalogForAssignments(entries, assignments)
}

func investigationCatalogForAssignments(entries []DispatchEntry, assignments []InvestigationAssignment) ([]DispatchEntry, map[int64]InvestigationMembers, error) {
	// These entries are the normalized, unique hosts from configuredDispatchEntries.
	// Compile once per projection: a fragmented host can have thousands of
	// selectors and tens of thousands of assignments on a single probe poll.
	byHost := make(map[string]*userselector.Matcher, len(entries))
	registration := map[string]*registrationOrigin{}
	bySource := map[int64][]dispatchSpan{}
	published := false
	for _, e := range entries {
		matcher, err := userselector.Compile(e.UserIDs, e.UserIDRanges)
		if err != nil {
			return nil, nil, fmt.Errorf("index dispatch ownership for %q: %w", e.Host, err)
		}
		byHost[e.Host] = matcher
		if e.registration != nil {
			registration[e.Host] = e.registration
		}
		if e.paths != nil {
			published = true
		}
		for id, spans := range e.paths {
			if id > 0 {
				bySource[id] = append(bySource[id], spans...)
			}
		}
	}
	for id, spans := range bySource {
		bySource[id] = mergeDispatchSpans(spans)
	}
	sourceMasks := map[int64][]dispatchSpan{}
	result := map[string]*dispatchOwnership{}
	masks := map[string][]dispatchSpan{}
	members := map[int64]InvestigationMembers{}
	for _, a := range assignments {
		if a.OriginHost == "*" {
			matched := false
			for _, e := range entries {
				if byHost[e.Host].Matches(a.UserID) {
					masks[e.Host] = append(masks[e.Host], dispatchSpan{a.UserID, a.UserID})
					matched = true
				}
			}
			if matched {
				if members[a.GroupID].IDs == nil {
					members[a.GroupID] = InvestigationMembers{Host: a.Host, IDs: map[int64]bool{}}
				}
				members[a.GroupID].IDs[a.UserID] = true
				addDispatchOwnership(result, a.Host, []dispatchSpan{{a.UserID, a.UserID}}, fmt.Sprintf("谁是卧底 #%d", a.GroupID))
			}
			continue
		}
		if published {
			if !containsMemberID(bySource[a.SourceID], a.UserID) {
				continue
			}
			sourceMasks[a.SourceID] = append(sourceMasks[a.SourceID], dispatchSpan{a.UserID, a.UserID})
		} else {
			if !byHost[a.OriginHost].Matches(a.UserID) {
				continue
			}
			masks[a.OriginHost] = append(masks[a.OriginHost], dispatchSpan{a.UserID, a.UserID})
		}
		group := members[a.GroupID]
		if group.IDs == nil {
			origin := registration[a.Host]
			group = InvestigationMembers{Host: a.Host, IDs: map[int64]bool{}, DirectUntilFailure: origin != nil && origin.direct}
		}
		group.DirectUntilFailure = group.DirectUntilFailure && a.Host == a.OriginHost
		group.IDs[a.UserID] = true
		members[a.GroupID] = group
		addDispatchOwnership(result, a.Host, []dispatchSpan{{a.UserID, a.UserID}}, fmt.Sprintf("谁是卧底 #%d", a.GroupID))
	}
	for _, e := range entries {
		spans := []dispatchSpan{}
		if e.paths != nil {
			for id, ranges := range e.paths {
				spans = append(spans, subtractDispatchSpans(ranges, mergeDispatchSpans(sourceMasks[id]))...)
			}
		} else {
			for _, raw := range e.UserIDs {
				n, _ := strconv.ParseInt(raw, 10, 64)
				spans = append(spans, dispatchSpan{n, n})
			}
			for _, raw := range e.UserIDRanges {
				a, b, ok := userselector.ParseRange(raw)
				if ok {
					spans = append(spans, dispatchSpan{a, b})
				}
			}
		}
		spans = subtractDispatchSpans(mergeDispatchSpans(spans), mergeDispatchSpans(masks[e.Host]))
		for _, source := range e.Sources {
			addDispatchOwnership(result, e.Host, spans, source)
		}
	}
	out := []DispatchEntry{}
	for host, v := range result {
		e := DispatchEntry{Host: host, UserIDs: []string{}, UserIDRanges: []string{}, Sources: []string{}, registration: registration[host]}
		for _, span := range mergeDispatchSpans(v.spans) {
			if span.start == span.end {
				e.UserIDs = append(e.UserIDs, strconv.FormatInt(span.start, 10))
			} else {
				e.UserIDRanges = append(e.UserIDRanges, fmt.Sprintf("%d-%d", span.start, span.end))
			}
		}
		for source := range v.sources {
			e.Sources = append(e.Sources, source)
		}
		sort.Strings(e.Sources)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, members, nil
}

type InvestigationDelivery struct {
	GroupID          int64  `json:"group_id"`
	Generation       int64  `json:"generation"`
	Host             string `json:"host"`
	OrdinaryRevision int64  `json:"ordinary_revision"`
	RootID           int64  `json:"root_id"`
	AddressID        int64  `json:"address_id"`
	OriginHost       string `json:"origin_host"`
	Node             string `json:"node"`
	RelationVersion  int64  `json:"relation_version"`
}

var investigationDeliveryFailure atomic.Int64

func InvestigationDeliveryFailureAt() int64 { return investigationDeliveryFailure.Load() }

// Only called after a complete successful HTTP body write, with hosts parsed
// from that body. This is server delivery evidence, not a client read receipt.
func (s *DBService) RecordInvestigationDelivery(ctx context.Context, userID int64, entries []InvestigationDelivery, at int64) error {
	if s == nil || s.db == nil || userID <= 0 || len(entries) == 0 {
		return nil
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	// Keep ordinary-node receipts separate from the original host's evidence
	// used by health checks and lifecycle transitions.
	_, err = s.db.ExecContext(ctx, `WITH entries AS (
SELECT * FROM jsonb_to_recordset($1::jsonb) e(group_id bigint,generation bigint,host text,ordinary_revision bigint,
 root_id bigint,address_id bigint,origin_host text,node text,relation_version bigint)
 WHERE EXISTS(SELECT 1 FROM v2_entry_routing WHERE id=1 AND NOT enabled)
), verified AS (
 SELECT e.* FROM entries e JOIN v2_dispatch_investigation_group g ON g.id=e.group_id AND g.active AND g.generation=e.generation
 WHERE e.node<>'' AND e.origin_host<>'' AND $3>=g.epoch_at AND
 ((e.ordinary_revision=0 AND g.ordinary_host='' AND COALESCE(NULLIF(g.temporary_host,''),g.host)=e.host)
 OR (e.ordinary_revision>0 AND e.ordinary_revision=g.ordinary_entry_revision AND e.address_id=g.ordinary_address_group_id AND e.host=g.ordinary_host))
 AND ((g.route_scope='global' AND e.origin_host='*' AND e.root_id=g.root_id AND EXISTS (
 SELECT 1 FROM v2_dispatch_global_member w WHERE w.group_id=g.id AND w.user_id=$2 AND w.entry_version=e.relation_version AND $3>=w.joined_at))
 OR (g.route_scope='business' AND EXISTS (SELECT 1 FROM v2_dispatch_investigation_member m WHERE m.group_id=g.id AND m.user_id=$2
 AND m.root_id=e.root_id AND m.origin_host=e.origin_host AND m.entry_version=e.relation_version)
 AND NOT EXISTS(SELECT 1 FROM v2_dispatch_global_member w JOIN v2_dispatch_investigation_group wg ON wg.id=w.group_id AND wg.active WHERE w.user_id=$2)))
), distinct_nodes AS (
 SELECT v.* FROM verified v JOIN (SELECT node FROM verified GROUP BY node HAVING count(*)=1) single USING(node)
), node_receipt AS (
 INSERT INTO v2_entry_observation(user_id,node,group_id,generation,root_id,origin_host,address_id,host,ordinary_revision,relation_version,delivered_at)
 SELECT $2::bigint,v.node,v.group_id,v.generation,v.root_id,v.origin_host,v.address_id,v.host,v.ordinary_revision,v.relation_version,$3::bigint
 FROM distinct_nodes v
 ORDER BY v.node ON CONFLICT(user_id,node) DO UPDATE SET group_id=excluded.group_id,generation=excluded.generation,root_id=excluded.root_id,
 origin_host=excluded.origin_host,address_id=excluded.address_id,host=excluded.host,ordinary_revision=excluded.ordinary_revision,
 relation_version=excluded.relation_version,delivered_at=excluded.delivered_at WHERE excluded.delivered_at>=v2_entry_observation.delivered_at
), eligible_entries AS (
 SELECT * FROM distinct_nodes UNION ALL SELECT * FROM entries WHERE node='' AND origin_host=''
), ordinary_delivery AS (
INSERT INTO v2_dispatch_investigation_ordinary_delivery(group_id,generation,entry_revision,user_id,delivered_at)
SELECT DISTINCT g.id,g.generation,g.ordinary_entry_revision,$2::bigint,$3::bigint FROM eligible_entries e
JOIN v2_dispatch_investigation_group g ON g.id=e.group_id AND g.generation=e.generation AND g.active
WHERE e.ordinary_revision=g.ordinary_entry_revision AND g.ordinary_host=e.host AND g.ordinary_address_group_id>0
AND g.route_scope='business' AND EXISTS(SELECT 1 FROM v2_dispatch_investigation_member m WHERE m.group_id=g.id AND m.user_id=$2)
AND NOT EXISTS(SELECT 1 FROM v2_dispatch_global_member w JOIN v2_dispatch_investigation_group wg ON wg.id=w.group_id AND wg.active WHERE w.user_id=$2)
ON CONFLICT(group_id,generation,entry_revision,user_id) DO NOTHING
), eligible AS (
SELECT DISTINCT g.id,g.generation,$2::bigint AS user_id,$3::bigint AS delivered_at,e.host FROM eligible_entries e
JOIN v2_dispatch_investigation_group g ON g.id=e.group_id AND g.generation=e.generation AND COALESCE(NULLIF(g.temporary_host,''),g.host)=e.host AND g.active
JOIN v2_dispatch_investigation_settings s ON s.id=1 AND s.enabled AND $3>=s.armed_at
WHERE e.ordinary_revision=0 AND $3>=g.epoch_at AND (EXISTS(SELECT 1 FROM v2_dispatch_investigation_member m WHERE m.group_id=g.id AND m.user_id=$2) OR EXISTS(SELECT 1 FROM v2_dispatch_global_member w WHERE w.group_id=g.id AND w.user_id=$2))), first_delivery AS (
INSERT INTO v2_dispatch_investigation_delivery(group_id,generation,user_id,delivered_at)
SELECT id,generation,user_id,delivered_at FROM eligible ON CONFLICT(group_id,generation,user_id) DO UPDATE SET delivered_at=LEAST(EXCLUDED.delivered_at,v2_dispatch_investigation_delivery.delivered_at)), recent_delivery AS (
INSERT INTO v2_dispatch_investigation_delivery_recent(group_id,generation,user_id,delivered_at)
SELECT id,generation,user_id,delivered_at FROM eligible ON CONFLICT DO NOTHING), stability AS (
INSERT INTO v2_dispatch_stability_receipt(origin_host,user_id,host,first_at,last_at)
SELECT m.origin_host,$2::bigint,min(v.host),$3::bigint,$3::bigint FROM eligible e
JOIN eligible_entries v ON v.group_id=e.id AND v.generation=e.generation AND v.host=e.host AND v.ordinary_revision=0
JOIN v2_dispatch_investigation_member m ON m.group_id=e.id AND m.user_id=$2
WHERE (v.origin_host=m.origin_host AND v.root_id=m.root_id AND v.relation_version=m.entry_version)
OR (v.origin_host='' AND NOT EXISTS (SELECT 1 FROM v2_dispatch_investigation_member x WHERE x.group_id=m.group_id AND x.user_id=m.user_id
 AND (x.root_id,x.origin_host)<>(m.root_id,m.origin_host)))
GROUP BY m.origin_host HAVING count(DISTINCT v.host)=1
ON CONFLICT(origin_host,user_id) DO UPDATE SET host=EXCLUDED.host,
first_at=CASE WHEN v2_dispatch_stability_receipt.host=EXCLUDED.host THEN GREATEST(LEAST(v2_dispatch_stability_receipt.first_at,EXCLUDED.first_at),
COALESCE((SELECT max(CASE WHEN rm.cleared_event_id>0 THEN rm.cleared_at ELSE rc.resolved_at END) FROM v2_dispatch_risk_member rm JOIN v2_dispatch_risk_case rc ON rc.event_id=rm.event_id WHERE rm.user_id=$2),0)) ELSE EXCLUDED.first_at END,
last_at=EXCLUDED.last_at WHERE EXCLUDED.last_at>=v2_dispatch_stability_receipt.last_at)
INSERT INTO v2_dispatch_host_exposure(host,user_id,first_at,last_at)
SELECT DISTINCT host,$2::bigint,$3::bigint,$3::bigint FROM entries e
WHERE e.group_id>0 OR EXISTS(SELECT 1 FROM v2_dispatch_investigation_settings WHERE id=1 AND enabled AND lifecycle_enabled)
ON CONFLICT(host,user_id) DO UPDATE SET first_at=LEAST(v2_dispatch_host_exposure.first_at,EXCLUDED.first_at),last_at=GREATEST(v2_dispatch_host_exposure.last_at,EXCLUDED.last_at)`, string(raw), userID, at)
	if err != nil {
		investigationDeliveryFailure.Store(time.Now().Unix())
	}
	return err
}

func (s *DBService) MarkInvestigationDeliveryFailure(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE v2_dispatch_investigation_health SET delivery_failure_at=$1 WHERE id=1`, time.Now().Unix())
	return err
}

// Shared by both automatic systems: an actual singleton never gets an
// automatic address, even when its configured numeric range contains more IDs.
func DispatchAccountIDs(ctx context.Context, q DispatchQueryer, e DispatchEntry) ([]int64, error) {
	spans := []map[string]int64{}
	for _, v := range e.UserIDs {
		n, err := strconv.ParseInt(v, 10, 64)
		if err == nil && n > 0 {
			spans = append(spans, map[string]int64{"a": n, "b": n})
		}
	}
	for _, v := range e.UserIDRanges {
		a, b, ok := userselector.ParseRange(v)
		if ok {
			spans = append(spans, map[string]int64{"a": a, "b": b})
		}
	}
	raw, _ := json.Marshal(spans)
	// Start with the selected spans so PostgreSQL can use the account primary
	// key for each range. A correlated EXISTS instead scans every account
	// against every span on fragmented rosters. DISTINCT preserves membership
	// semantics when exact IDs and ranges overlap.
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT u.id FROM jsonb_to_recordset($1::jsonb) x(a bigint,b bigint) JOIN v2_user u ON u.id BETWEEN x.a AND x.b ORDER BY u.id`, string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
