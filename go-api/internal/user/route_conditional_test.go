package user

import (
	"context"
	"testing"
)

func TestScopedConditionIsRestrictedByClientAndScope(t *testing.T) {
	d, a := routeFixture()
	d.nodes[0].host = "client.example(Uios),base.example"
	k := routeMemberKey{42, 10}
	m := d.members[k]
	m.defaults = "base.example,alt.example"
	d.members[k] = m
	check := func(ua string, known bool, source, host string, unknown bool) {
		t.Helper()
		a.ua, a.uaKnown = ua, known
		lines, err := d.decide(a, nil)
		if err != nil || len(lines) < 3 {
			t.Fatal(err, len(lines))
		}
		l := lines[0]
		if l.Source != source || l.Host != host || l.Unknown != unknown {
			t.Fatal(l)
		}
		if source == "default" && (l.Group != 0 || l.Generation != 0 || l.RelationVersion != m.version) {
			t.Fatal(l)
		}
	}
	check("ios", true, "default", "client.example", false)
	check("other", true, "group", "one.example", false)
	check("", false, "group", "", true)
	d.members[routeMemberKey{42, 0}] = routeMember{group: 72, host: "manual.example", version: 7, generation: 9}
	check("ios", true, "feedback", "manual.example", false)
	d.insiders = routeFixtureRule("top.example", "")
	check("other", true, "insider", "top.example", false)
	if RouteAssignmentApplies("notbase.example", "base.example") || RouteAssignmentApplies("base.example", "foo,base.example") || !RouteAssignmentApplies("base.example", "BASE.example.") {
		t.Fatal("condition normalization")
	}
}
func TestStaticBoardSeparatesBranchConditions(t *testing.T) {
	d, a := routeFixture()
	b := a
	b.ID = 43
	d.accounts = []routeAccount{a, b}
	m := d.members[routeMemberKey{a.ID, 10}]
	m.defaults = "different.example"
	d.members[routeMemberKey{b.ID, 10}] = m
	d.members[routeMemberKey{b.ID, 11}] = d.members[routeMemberKey{a.ID, 11}]
	out, err := d.staticBoard(context.Background(), d.staticBoardFilter())
	if err != nil || len(out) != 2 || out[a.ID][0].Source != "group" || out[b.ID][0].Source != "default" {
		t.Fatal(err, out)
	}
}
