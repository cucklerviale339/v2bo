package user

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Registrations live in the existing business roster. Only an update or
// explicit enrolment can attach a branch to that roster's source number.
// A nil map is the old reader; a published but empty map is default-only.
const EntryPathMigration = "member_paths_v1"

type EntryPath struct {
	Selector   string `json:"selector"`
	Slot       int    `json:"slot"`
	Definition string `json:"definition"`
	Origin     string `json:"origin"`
}

type entryBranch struct {
	definition string
	source     int64
}
type entryBranches map[string]map[int]entryBranch

func rulePath(id int64) string { return "rule/" + strconv.FormatInt(id, 10) }

var serverHostPredicates = []*regexp.Regexp{
	serverFetchUAWithRangePattern, serverFetchUAPattern, serverFetchPlanPattern, serverFetchDayRangePattern,
	serverFetchDayGTPathern, serverFetchDayLEPattern, serverFetchDayShortPattern, serverFetchUserRangePattern,
}

// Build only at publication. Slot zero is the unparsed original on rules
// which append extra nodes. Normal conditions use one-based positions.
func NodeEntryPaths(key, expression string) []EntryPath {
	var result []EntryPath
	expression = strings.TrimSpace(expression)
	if expression == "" {
		return nil
	}
	result = append(result, EntryPath{key, 0, expression, NormalizeDispatchHost(expression)})
	for slot, part := range strings.Split(expression, ",") {
		host := strings.TrimSpace(part)
		// Exactly the prefixes understood by selectServerHostBranch. Unrecognized
		// expressions remain literal defaults as in the original parser.
		for _, pattern := range serverHostPredicates {
			if matches := pattern.FindStringSubmatch(host); len(matches) > 1 {
				host = matches[1]
				break
			}
		}
		if strings.TrimSpace(host) != "" {
			result = append(result, EntryPath{key, slot + 1, expression, NormalizeDispatchHost(host)})
		}
	}
	return result
}

func RuleEntryPath(id int64, host string) EntryPath {
	return EntryPath{rulePath(id), 0, strings.TrimSpace(host), NormalizeDispatchHost(host)}
}

func (s *nodeAddressSelector) loadEntryBranches(ctx context.Context, q DispatchQueryer) error {
	rows, err := q.QueryContext(ctx, `SELECT COALESCE(p.selector,''),COALESCE(p.slot,0),COALESCE(p.definition,''),COALESCE(p.source_id,0)
 FROM v2_entry_migrations m LEFT JOIN v2_entry_branch p ON true WHERE m.name=$1`, EntryPathMigration)
	if err != nil {
		return fmt.Errorf("读取节点分配关系: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var slot int
		var b entryBranch
		if err = rows.Scan(&key, &slot, &b.definition, &b.source); err != nil {
			return err
		}
		if s.paths == nil {
			s.paths = entryBranches{}
		}
		if key == "" {
			continue
		}
		if slot < 0 || b.source <= 0 || b.definition == "" {
			return fmt.Errorf("节点分配关系不完整")
		}
		if s.paths[key] == nil {
			s.paths[key] = map[int]entryBranch{}
		}
		s.paths[key][slot] = b
	}
	return rows.Err()
}

// Only aggregate reports need equivalence classes. Keep the ordinary
// per-account subscription reader free of signature allocation and sorting.
// Compare slots and source numbers only among identical definitions.
func (s *nodeAddressSelector) indexEntryBranches() {
	if s == nil || len(s.paths) == 0 {
		return
	}
	s.pathClass = map[string]int{}
	known := map[string][]string{}
	for key, slots := range s.paths {
		if strings.HasPrefix(key, "rule/") {
			continue
		}
		var def string
		for _, p := range slots {
			def = p.definition
			break
		}
		for _, example := range known[def] {
			if maps.Equal(slots, s.paths[example]) {
				s.pathClass[key] = s.pathClass[example]
				break
			}
		}
		if s.pathClass[key] == 0 {
			s.pathClass[key] = len(s.pathClass) + 1
			known[def] = append(known[def], key)
		}
	}
}

// A changed or new selector cannot accidentally pick up a different roster
// because it happens to resolve to the same address. The definition serves
// only as a revision check. The output hostname is never a lookup key.
func (p entryBranches) source(key string, slot int, definition string) int64 {
	if p == nil {
		return 0
	}
	b := p[key][slot]
	if b.source > 0 && b.definition == strings.TrimSpace(definition) {
		return b.source
	}
	return 0
}

func applyEntrySource(item map[string]any, assignments []InvestigationAssignment, user, address, source int64) *InvestigationAssignment {
	for i := range assignments {
		a := &assignments[i]
		if a.UserID != user || (a.OriginHost != "*" && (source == 0 || source != a.SourceID)) {
			continue
		}
		if host := a.hostForAddressGroup(address); host != "" {
			applyAssignmentHost(item, *a, address, host)
			return a
		}
	}
	return nil
}

func containsMemberID(spans []dispatchSpan, id int64) bool {
	i := sort.Search(len(spans), func(i int) bool { return spans[i].end >= id })
	return i < len(spans) && spans[i].start <= id
}

// An ordinary node and an unrelated direct node may share an address.
// Enrollment may only use the part explicitly attached to this source.
func (e DispatchEntry) ForMemberSource(source int64) (DispatchEntry, bool) {
	if e.paths == nil {
		return e, true
	}
	spans := e.paths[source]
	if source <= 0 || len(spans) == 0 {
		return DispatchEntry{}, false
	}
	out := DispatchEntry{Host: e.Host, Sources: e.Sources, registration: e.registration}
	for _, span := range spans {
		if span.start == span.end {
			out.UserIDs = append(out.UserIDs, strconv.FormatInt(span.start, 10))
		} else {
			out.UserIDRanges = append(out.UserIDRanges, fmt.Sprintf("%d-%d", span.start, span.end))
		}
	}
	return out, true
}

func (e DispatchEntry) OwnsMembership(a InvestigationAssignment) bool {
	if e.paths == nil {
		return DispatchEntryContains(e, a.UserID)
	}
	return a.SourceID > 0 && containsMemberID(e.paths[a.SourceID], a.UserID)
}

// This is the inventory used to verify moves, not a subscription render.
// Include every attached and direct alternative separately for the same ID.
func (e DispatchEntry) AddMemberDestinations(id int64, assigned []InvestigationAssignment, hosts map[string]bool) {
	selected := func(source int64) string {
		for _, a := range assigned {
			if a.UserID != id {
				continue
			}
			if a.OriginHost == "*" || (e.paths == nil && a.OriginHost == e.Host) || (source > 0 && source == a.SourceID) {
				return a.Host
			}
		}
		return e.Host
	}
	if e.paths == nil {
		if DispatchEntryContains(e, id) {
			hosts[selected(0)] = true
		}
		return
	}
	for source, spans := range e.paths {
		if containsMemberID(spans, id) {
			hosts[selected(source)] = true
		}
	}
}

// Only discovery is allowed to register an entirely new source. A direct
// alternative matching the text of a registered source is not eligible for
// that registration, even after that source's last group has been removed.
func discoveryEntrySources(ctx context.Context, q DispatchQueryer, entries []DispatchEntry, hosts []string) ([]DispatchEntry, error) {
	if len(entries) == 0 || entries[0].paths == nil {
		return entries, nil
	}
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = NormalizeDispatchHost(h)
	}
	rows, err := q.QueryContext(ctx, "SELECT origin,id FROM v2_entry_source WHERE origin=ANY($1::text[])", names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := map[string]int64{}
	for rows.Next() {
		var host string
		var id int64
		if err = rows.Scan(&host, &id); err != nil {
			return nil, err
		}
		known[host] = id
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(known) == 0 {
		return entries, nil
	}
	out := make([]DispatchEntry, 0, len(entries))
	for _, e := range entries {
		if id := known[e.Host]; id > 0 {
			attached, ok := e.ForMemberSource(id)
			if !ok {
				continue
			}
			attached.paths = map[int64][]dispatchSpan{id: e.paths[id]}
			e = attached
		}
		out = append(out, e)
	}
	return out, nil
}
