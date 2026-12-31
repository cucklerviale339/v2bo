package user

import (
	"context"
	"fmt"
	"strings"
)

type registrationSlots struct {
	young, fallback int
	host            string
}

// Only change priority for the node convention ID ranges + D30 + default.
// Plans, clients and other day predicates retain their configured order.
func registrationBranches(parts []string) (registrationSlots, bool) {
	b := registrationSlots{young: -1, fallback: -1}
	for i, raw := range parts {
		part := strings.TrimSpace(raw)
		switch {
		case part == "":
		case !strings.Contains(part, "("):
			b.fallback = i
		case strings.HasSuffix(part, "(D30)"), strings.HasSuffix(part, "(D<=30)"):
			host, _, _ := strings.Cut(part, "(")
			if b.young >= 0 || strings.TrimSpace(host) == "" || strings.Count(part, "(") != 1 {
				return b, false
			}
			b.young, b.host = i, strings.TrimSpace(host)
		case !serverFetchUserRangePattern.MatchString(part):
			return b, false
		}
	}
	return b, b.young >= 0
}

// Keep the configured inventory intact. Automatic enrolment additionally needs
// the node keys that can actually select each registration branch. A new node
// with the same text cannot inherit a previously published source.
func registrationOrigins(ctx context.Context, q DispatchQueryer, nodes dispatchNodes) (map[string]*registrationOrigin, error) {
	origins := map[string]*registrationOrigin{}
	var pending []string
	for _, node := range nodes.servers {
		expression := fmt.Sprint(node["host"])
		if !strings.Contains(expression, "(D30)") && !strings.Contains(expression, "(D<=30)") {
			continue
		}
		key := nodeAddressServerKey(fmt.Sprint(node["type"]), mapInt64(node["id"]))
		if nodes.addresses.fixedHosts[nodes.addresses.bindings[key]] != "" {
			continue
		}
		parts := strings.Split(expression, ",")
		b, ok := registrationBranches(parts)
		if !ok {
			continue
		}
		for i, raw := range parts {
			host, _, conditional := strings.Cut(raw, "(")
			host = NormalizeDispatchHost(host)
			if host == "" || (!conditional && i != b.fallback) {
				continue
			}
			o := origins[host]
			if o == nil {
				o = &registrationOrigin{selectors: map[string]bool{}}
				origins[host] = o
			}
			o.direct = o.direct || i == b.young || i == b.fallback
			attached := nodes.addresses.paths == nil || nodes.addresses.paths.source(key, i+1, expression) > 0
			o.selectors[key] = o.selectors[key] || attached
			if !attached {
				pending = append(pending, host)
			}
		}
	}
	if len(pending) == 0 {
		return origins, nil
	}
	rows, err := q.QueryContext(ctx, "SELECT origin FROM v2_entry_source WHERE origin=ANY($1::text[])", pending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		for key, attached := range origins[host].selectors {
			if !attached {
				delete(origins[host].selectors, key)
			}
		}
		if len(origins[host].selectors) == 0 {
			delete(origins, host)
		}
	}
	return origins, rows.Err()
}

type registrationOrigin struct {
	direct    bool
	selectors map[string]bool
}

func (e DispatchEntry) RegistrationBranch() bool { return e.registration != nil }

func (e DispatchEntry) DirectUntilFailure() bool {
	return e.registration != nil && e.registration.direct
}

// A business override takes precedence even if its final host happens to
// equal the node default. Only the current direct monitor may retain a user.
func (e DispatchEntry) RegistrationRecipients(routes []EntryRoute, monitorGroup int64) []int64 {
	if !e.RegistrationBranch() {
		return nil
	}
	var ids []int64
	for _, r := range routes {
		if r.Host != e.Host || (r.Group != 0 && r.Group != monitorGroup) || r.Private {
			continue
		}
		if _, ok := e.registration.selectors[r.Node]; !ok {
			continue
		}
		if (r.Group == 0 && r.Reason != "节点原址") || (r.Group > 0 && r.Origin != e.Host) {
			continue
		}
		if len(ids) == 0 || ids[len(ids)-1] != r.User {
			ids = append(ids, r.User)
		}
	}
	return ids
}
