package user

import (
	"strconv"
	"strings"
	"time"
)

// PossibleRouteDefaultHosts returns every address the specified account can
// receive from this expression, including clients that send no User-Agent.
func PossibleRouteDefaultHosts(raw string, userID, planID, createdAt int64) []string {
	return PossibleRouteDefaultHostsAt(raw, userID, planID, createdAt, time.Now().Unix())
}

// PossibleRouteDefaultHostsAt uses the same clock as the publication snapshot.
// Conditions are first-match. Plain addresses are last-wins fallbacks.
func PossibleRouteDefaultHostsAt(raw string, userID, planID, createdAt, at int64) []string {
	if !strings.Contains(raw, "(U") {
		h, ok := parseServerHostByCondition(raw, serverFetchUser{ID: userID, PlanID: planID, CreatedAt: createdAt}, "", at)
		if !ok {
			return []string{}
		}
		return []string{NormalizeDispatchHost(h)}
	}
	account := serverFetchUser{ID: userID, PlanID: planID, CreatedAt: createdAt}
	seen := make(map[string]bool)
	result := []string{}
	add := func(h string) {
		h = NormalizeDispatchHost(h)
		if h != "" && !seen[h] {
			result = append(result, h)
			seen[h] = true
		}
	}
	var prior []routeClientBranch
	emptyAvailable := true
	fallback := ""
	for _, piece := range strings.Split(raw, ",") {
		piece = strings.TrimSpace(piece)
		if piece == "" {
			continue
		}
		var host, rules string
		if m := serverFetchUAWithRangePattern.FindStringSubmatch(piece); len(m) == 5 {
			lo, _ := strconv.ParseInt(m[3], 10, 64)
			hi, _ := strconv.ParseInt(m[4], 10, 64)
			if userID < lo || userID > hi {
				continue
			}
			host, rules = m[1], m[2]
		} else if m := serverFetchUAPattern.FindStringSubmatch(piece); len(m) == 3 {
			host, rules = m[1], m[2]
		} else {
			selected, ok := parseServerHostByCondition(piece, account, "", at)
			if !ok {
				continue
			}
			fallback = selected
			if selected != piece {
				break
			} // A matching ID, plan or age condition stops the scan.
			continue
		}
		current := parseRouteClientBranch(rules)
		emptyHit := emptyAvailable && serverFetchUAHit(rules, "")
		if emptyHit || nonemptyClientCanReach(prior, current) {
			add(host)
		}
		emptyAvailable = emptyAvailable && !emptyHit
		prior = append(prior, current)
	}
	if fallback != "" && (emptyAvailable || nonemptyClientCanReach(prior, routeClientBranch{})) {
		add(fallback)
	}
	return result
}

// For a non-empty UA, a missing-UA keyword counts as a positive alternative
// that cannot match. Its presence still prevents the "no positives" default.
type routeClientBranch struct {
	hasPositive        bool
	positive, negative []string
}

func parseRouteClientBranch(raw string) routeClientBranch {
	var b routeClientBranch
	for _, k := range strings.Split(raw, "|") {
		k = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(k), "U"), "u")
		if k == "" {
			continue
		}
		if n, ok := serverFetchNegatedUAKeyword(k); ok {
			b.negative = append(b.negative, strings.ToLower(n))
		} else {
			b.hasPositive = true
			if !serverFetchMissingUAKeyword(k) {
				b.positive = append(b.positive, strings.ToLower(k))
			}
		}
	}
	return b
}

// A later branch must fail every earlier match. If all the earlier branch's
// exclusions are impossible, none of its positive substrings can be present.
// Repeat until no more strings are forbidden. Every remaining keyword can
// coexist, separated by a character absent from the expression. This handles
// overlapping keywords and chains of negations without enumerating UA subsets.
func nonemptyClientCanReach(prior []routeClientBranch, target routeClientBranch) bool {
	forbidden := make(map[string]bool, len(target.negative))
	for _, k := range target.negative {
		if k == "" {
			return false
		}
		forbidden[k] = true
	}
	possible := func(words []string) bool {
		for _, word := range words {
			blocked := false
			for part := range forbidden {
				if strings.Contains(word, part) {
					blocked = true
					break
				}
			}
			if !blocked {
				return true
			}
		}
		return false
	}
	for {
		before := len(forbidden)
		for _, b := range prior {
			if possible(b.negative) {
				continue
			}
			if !b.hasPositive {
				return false
			}
			for _, k := range b.positive {
				forbidden[k] = true
			}
		}
		if len(forbidden) == before {
			break
		}
	}
	return !target.hasPositive || possible(target.positive)
}
