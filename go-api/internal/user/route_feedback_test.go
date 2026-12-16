package user

import (
	"context"
	"slices"
	"testing"

	"forest/go-api/internal/subscribelink"
)

func TestScopedFeedbackPreservesMembershipAndVisibility(t *testing.T) {
	d, a := routeFixture()
	key := routeMemberKey{a.ID, feedbackScope}
	d.members[key] = routeMember{group: 81, version: 12, generation: 4, host: "Feedback.Example."}
	read := func(count int) []RouteDecision {
		t.Helper()
		rows, err := d.decide(a, nil)
		if err != nil || len(rows) != count {
			t.Fatalf("expected %d nodes: %v %+v", count, err, rows)
		}
		return rows
	}
	rows := read(4)
	for i, r := range rows[:3] {
		if r.Source != "feedback" || r.Group != 81 || r.RelationVersion != 12 || r.Generation != 4 || r.Host != "feedback.example" ||
			r.Address != d.nodes[i].address || r.BindingVersion != d.nodes[i].binding || r.Rule != 0 {
			t.Fatalf("feedback lost its own membership or the original binding: %+v", r)
		}
	}
	if r := rows[3]; r.Source != "default" || r.Host != "independent.example" || r.Group != 0 {
		t.Fatalf("feedback changed independent destination: %+v", r)
	}
	d.insiders = routeFixtureRule("", subscribelink.PositionBefore)
	if rows = read(5); rows[0].Source != "feedback" || rows[3].Source != "default" || rows[4].Source != "extra" {
		t.Fatal("append displaced feedback or independent node")
	}
	d.insiders = routeFixtureRule("override.example", "")
	for _, r := range read(4) {
		if r.Source != "insider" || r.Group != 0 || r.Host != "override.example" {
			t.Fatalf("insider did not take priority: %+v", r)
		}
	}
	d.insiders = routeFixtureRule("", subscribelink.PositionReplace)
	if r := read(1)[0]; !r.Replacement || r.Source != "extra" {
		t.Fatalf("replacement exposed a managed route: %+v", r)
	}
	d.insiders = nil
	a.uaKnown = false
	d.nodes[0].host = "conditional.example(Uios)"
	d.nodes[1].host = "conditional.example(Uios),fallback.example"
	if rows = read(4); !rows[0].Unknown || rows[0].Host != "" || rows[1].Unknown || rows[1].Host != "feedback.example" {
		t.Fatal("feedback must preserve visibility while masking an uncertain host")
	}
	a.uaKnown, a.ua = true, "desktop"
	if rows = read(3); rows[0].Node != "trojan-2" {
		t.Fatal("feedback enabled a hidden node")
	}
	d.members[key] = routeMember{group: 81, version: 13}
	if _, err := d.decide(a, nil); err == nil {
		t.Fatal("missing feedback target fell through to a lower address")
	}
	a.GroupID = 99
	if r := read(1)[0]; r.Node != "v2node-4" {
		t.Fatal("invalid feedback target affected unrelated independent route")
	}
	a.restricted = true
	read(0)
	a.GroupID, a.ua, a.restricted = 5, "ios", false
	delete(d.members, key)
	if rows = read(4); rows[0].Group != 8 || rows[1].Group != 18 || rows[2].Source != "default" {
		t.Fatal("removing feedback failed to restore the original assignments")
	}
}

func TestScopedMigratedInsiderExcludesIndependentOnEveryAction(t *testing.T) {
	for _, action := range []string{"host", "append", "replace"} {
		d, a := routeFixture()
		d.members[routeMemberKey{42, feedbackScope}] = routeMember{group: 81, version: 12, generation: 4, host: "feedback.example"}
		rule := nodeAddressRule{ID: 8, MatchUserIDs: []string{"42"}, ExcludeIndependent: true, ExtraNodeSource: "insider"}
		expected := 3
		switch action {
		case "host":
			rule.Host = "override.example"
		case "append", "replace":
			rule.ExtraNodes = []string{"trojan://example@extra.example:443#Extra"}
			rule.ExtraNodesPosition = subscribelink.PositionBefore
			expected = 4
			if action == "replace" {
				rule.ExtraNodesPosition = subscribelink.PositionReplace
				expected = 1
			}
		}
		d.insiders = &insiderSelector{index: indexDispatchRules([]nodeAddressRule{rule})}
		got, err := d.decide(a, nil)
		if err != nil || len(got) != expected || action == "append" && got[0].Source != "feedback" {
			t.Fatalf("%s: %v %+v", action, err, got)
		}
		for _, r := range got {
			if r.Node == "v2node-4" {
				t.Fatalf("%s: migrated rule exposed an independent node", action)
			}
		}
		a.GroupID = 99
		if rows, err := d.decide(a, nil); err != nil || len(rows) != 0 {
			t.Fatalf("%s: hidden independent node authorized a managed or extra node", action)
		}
		d.insiders = nil
		if rows, err := d.decide(a, nil); err != nil || len(rows) != 1 || rows[0].Node != "v2node-4" {
			t.Fatalf("%s: exclusion survived removal", action)
		}
	}
}

func TestScopedFeedbackBoardAndAuditKeepUnboundUsersSeparate(t *testing.T) {
	d, a := routeFixture()
	d.nodes = d.nodes[2:4]
	for i := int64(42); i <= 45; i++ {
		a.ID = i
		d.accounts = append(d.accounts, a)
		if i < 45 {
			group := int64(81)
			if i == 44 {
				group++
			}
			d.members[routeMemberKey{i, feedbackScope}] = routeMember{group: group, version: i, generation: 3, host: "shared.example"}
		}
	}
	ctx := context.Background()
	board, err := d.boardIndex(ctx)
	if err != nil || len(board) != 4 || len(board[42]) != 2 || len(board[43]) != 2 || len(board[44]) != 2 || len(board[45]) != 2 {
		t.Fatalf("board: %v %+v", err, board)
	}
	if &board[42][0] != &board[43][0] || board[42][0].Group != 81 || board[44][0].Group != 82 || board[45][0].Source != "default" ||
		board[42][0].User != 0 || board[42][0].RelationVersion != 0 {
		t.Fatalf("feedback memberships mixed in static presentation: %+v", board)
	}
	d.insiders = &insiderSelector{index: indexDispatchRules([]nodeAddressRule{
		{ID: 7, Host: "override.example", MatchUserIDs: []string{"42"}},
	})}
	audit := &RouteAudit{data: *d, byUser: map[int64]int{42: 0, 43: 1}}
	ignore, err := audit.Batch(ctx, []int64{42, 43}, true, nil)
	if err != nil || len(ignore) != 4 || ignore[0].Source != "feedback" || ignore[0].RelationVersion != 42 || ignore[2].RelationVersion != 43 {
		t.Fatalf("underlying audit lost feedback provenance: %v %+v", err, ignore)
	}
	actual, err := audit.Batch(ctx, []int64{42, 43}, false, nil)
	if err != nil || len(actual) != 4 || actual[0].Source != "insider" || !slices.Equal(actual[2:], ignore[2:]) {
		t.Fatalf("batch overrides leaked across accounts: %v %+v", err, actual)
	}
}
