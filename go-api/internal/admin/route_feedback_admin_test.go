package admin

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"forest/go-api/internal/platform/postgres"
)

func TestPostgresRouteFeedbackManualLifecycle(t *testing.T) {
	f := startRouteAdmin(t)
	original := f.snapshot("v2_entry_assignment", "v2_dispatch_global_member", "v2_insider_rule")
	f.deny(RouteCommand{Action: "feedbackCreate", Address: 1, Name: "bad", Host: "bad.example"})
	first := f.apply(RouteCommand{Action: "feedbackCreate", Name: "manual", Host: "manual.example"}).Group
	second := f.apply(RouteCommand{Action: "feedbackCreate", Name: "other", Host: "other.example"}).Group
	if first == 0 || first == second {
		t.Fatal(first, second)
	}
	f.apply(RouteCommand{Action: "rename", Group: first, Name: "renamed"})
	f.deny(RouteCommand{Action: "policy", Group: first, Policy: "smart"})
	f.deny(RouteCommand{Action: "archive", Group: first})
	f.deny(RouteCommand{Action: "temporary", Group: first, Host: "temporary.example", Hours: 1})
	f.deny(RouteCommand{Action: "feedbackAdd", Group: 405, Users: []int64{5}})
	f.deny(RouteCommand{Action: "feedbackAdd", Group: first, Address: 1, Users: []int64{5}})
	f.exec(`UPDATE v2_user SET email='five@example.invalid' WHERE id=5;
 UPDATE v2_user SET expired_at=1 WHERE id=42`)
	f.apply(RouteCommand{Action: "feedbackAdd", Group: first, Users: []int64{42, 5, 5}})
	if v := f.board(1); len(v.Feedback) != 2 || v.Feedback[0].Name != "renamed" || v.Feedback[0].Total != 2 || v.Feedback[0].Inactive != 1 || v.Feedback[0].Expected != 1 || v.Groups[0].Covered != 1 {
		t.Fatal(v)
	}
	f.check(5, "vmess-7", "feedback", "manual.example")
	lookup, err := f.s.RoutePlanRead(f.ctx, "selection", RouteQuery{Feedback: true, Selection: []string{"FIVE@EXAMPLE.INVALID", "5", "42", "15", "none"}})
	if err != nil {
		t.Fatal(err)
	}
	sel := lookup.(RouteSelection)
	if sel.Assigned != 2 || len(sel.IDs) != 3 || !reflect.DeepEqual(sel.Missing, []string{"none"}) {
		t.Fatal(sel)
	}
	f.deny(RouteCommand{Action: "feedbackAdd", Group: second, Users: []int64{5, 15}})
	f.deny(RouteCommand{Action: "feedbackRemove", Group: second, Users: []int64{5}})
	f.deny(RouteCommand{Action: "deleteEmpty", Groups: []int64{first, second}})
	if _, err := f.db.Exec(`DELETE FROM v2_entry_feedback_member WHERE user_id=5`); err == nil {
		t.Fatal("unreviewed feedback write")
	}
	if _, err := f.db.Exec(`UPDATE v2_entry_routing SET promotion_paused=true`); err == nil {
		t.Fatal("unreviewed promotion write")
	}
	if _, err := f.db.Exec(`UPDATE v2_dispatch_investigation_group SET roster_frozen=false WHERE id=$1`, first); err == nil {
		t.Fatal("unreviewed roster write")
	}
	if err = postgres.EnsureNodeAddressSchema(f.ctx, f.db); err != nil {
		t.Fatal("second startup", err)
	}
	f.apply(RouteCommand{Action: "host", Group: first, Host: "new-feedback.example"})
	f.check(5, "vmess-7", "feedback", "new-feedback.example")
	f.apply(RouteCommand{Action: "feedbackRemove", Group: first, Users: []int64{5}})
	f.deny(RouteCommand{Action: "deleteEmpty", Groups: []int64{first}})
	f.check(5, "vmess-7", "group", "range.example")
	if !reflect.DeepEqual(original, f.snapshot("v2_entry_assignment", "v2_dispatch_global_member", "v2_insider_rule")) {
		t.Fatal("feedback modified other sources")
	}
	f.exec(`DELETE FROM v2_user WHERE id=42`)
	if got := f.board(1).Feedback[0].Total; got != 0 {
		t.Fatal("deleted user retained", got)
	}
	f.apply(RouteCommand{Action: "deleteEmpty", Groups: []int64{first, second}})
	if len(f.board(1).Feedback) != 0 {
		t.Fatal("empty feedback groups retained")
	}
}

func TestPostgresRouteFeedbackAndInsiderCountersAreDisjoint(t *testing.T) {
	f := startRouteAdmin(t)
	id := f.apply(RouteCommand{Action: "feedbackCreate", Name: "manual", Host: "feedback.example"}).Group
	f.apply(RouteCommand{Action: "feedbackAdd", Group: id, Users: []int64{5, 15}})
	f.apply(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "override", IDs: []string{"15"}, Host: "priority.example"}})
	b := f.board(1)
	if b.Breakdown.Covered != 2 || b.Breakdown.FeedbackCovered != 1 || b.Breakdown.Expected != 0 ||
		len(b.Groups) != 1 || b.Groups[0].Covered != 2 || b.Groups[0].FeedbackCovered != 1 ||
		len(b.Feedback) != 1 || b.Feedback[0].Total != 2 || b.Feedback[0].Expected != 1 ||
		b.Feedback[0].Covered != 1 || b.Feedback[0].FeedbackCovered != 0 {
		t.Fatal("incorrect partition of effective actions", b)
	}
	for _, group := range []int64{0, 405} {
		for filter, want := range map[string][]int64{"covered": {5, 15}, "insider": {15}, "feedback": {5}} {
			m := f.members(RouteQuery{Address: 1, Group: group, Filter: filter, All: true})
			if !reflect.DeepEqual(m.IDs, want) || m.Total != len(want) {
				t.Fatal(group, filter, m.IDs)
			}
		}
	}
	if got := f.members(RouteQuery{Group: id, Filter: "insider", All: true}); !reflect.DeepEqual(got.IDs, []int64{15}) {
		t.Fatal("feedback roster must show the active insider override", got)
	}
}

func TestPostgresRouteFeedbackReleasesCurrentScopeVersions(t *testing.T) {
	f := startRouteAdmin(t)
	first := f.apply(RouteCommand{Action: "feedbackCreate", Name: "manual", Host: "feedback.example"}).Group
	f.apply(RouteCommand{Action: "feedbackAdd", Group: first, Users: []int64{5, 15}})
	old := RouteCommand{Action: "feedbackRemove", Group: first, Users: []int64{5, 15}, Note: "review", AcceptUnknown: true}
	p := f.preview(old)
	f.apply(RouteCommand{Action: "create", Address: 1, Name: "moved", Host: "moved.example", Users: []int64{5}})
	f.apply(RouteCommand{Action: "release", Address: 1, Group: 405, Users: []int64{15}})
	f.check(5, "vmess-7", "feedback", "feedback.example")
	f.check(15, "vmess-7", "feedback", "feedback.example")
	old.Mode = "apply"
	old.Revision = p.Revision
	old.Request = "stale-removed-feedback"
	if _, err := f.s.ManageRoutes(f.ctx, old); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatal("stale withdrawal", err)
	}
	old.Mode = ""
	old.Revision = ""
	old.Request = ""
	f.apply(old)
	f.check(5, "vmess-7", "group", "moved.example")
	f.check(15, "vmess-7", "default", "base.example")
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM v2_entry_eligibility_cutoff WHERE user_id IN(5,15) AND changed_at >= $1`, time.Now().Unix()-300).Scan(&n); err != nil || n != 2 {
		t.Fatal("exit evidence not reset", err, n)
	}
}

func TestPostgresRouteStageTransfersAreExplicitAndScoped(t *testing.T) {
	f := startRouteAdmin(t)
	f.deny(RouteCommand{Action: "stageCreate", Address: 1, Name: "skip", Host: "stage.example", Policy: "stable", Users: []int64{5}, Note: "test"})
	f.deny(RouteCommand{Action: "stageCreate", Address: 1, Name: "invalid", Host: "stage.example", Policy: "unknown", Note: "test"})
	stable := f.apply(RouteCommand{Action: "stageCreate", Address: 1, Name: "A", Host: "stage.example", Policy: "stable"}).Group
	white := f.apply(RouteCommand{Action: "stageCreate", Address: 1, Name: "B", Host: "white.example", Policy: "whitelist"}).Group
	f.deny(RouteCommand{Action: "move", Address: 1, Target: stable, Users: []int64{5}})
	selected := RouteCommand{Action: "stageMove", Address: 1, Group: 405, Target: stable, Users: []int64{5}}
	f.deny(selected)
	selected.Note = "reviewed"
	f.apply(selected)
	f.check(5, "vmess-7", "group", "stage.example")
	f.deny(selected)
	selected.Group, selected.Target = stable, white
	manual := f.apply(RouteCommand{Action: "feedbackCreate", Name: "manual", Host: "manual.example"}).Group
	f.apply(RouteCommand{Action: "feedbackAdd", Group: manual, Users: []int64{5}})
	f.deny(selected)
	f.apply(RouteCommand{Action: "feedbackRemove", Group: manual, Users: []int64{5}})
	f.apply(selected)
	f.check(5, "vmess-7", "group", "white.example")
	f.apply(RouteCommand{Action: "move", Address: 1, Group: white, Target: 405, Users: []int64{5}})
	f.check(5, "vmess-7", "group", "range.example")
	selected.Group = 405
	scopedFixtureEdit(t, f.splitIntegration, `INSERT INTO v2_entry_restriction(user_id,source_group,confirmed_at) VALUES(5,405,1)`)
	f.deny(selected)
}

func TestPostgresRouteFeedbackConstraintAndFirstPurchase(t *testing.T) {
	f := startRouteAdmin(t)
	first := f.apply(RouteCommand{Action: "feedbackCreate", Name: "manual", Host: "manual.example"}).Group
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 VALUES(67,'new67@example.test','test','00000000-0000-0000-0000-000000000067','00000000000000000000000000000067',1,1,10000,$1,$1)`, time.Now().Unix()-12)
	f.apply(RouteCommand{Action: "feedbackAdd", Group: first, Users: []int64{67}})
	for _, stmt := range []string{`UPDATE v2_entry_feedback_member SET group_id=405 WHERE user_id=67`,
		`UPDATE v2_dispatch_investigation_group SET roster_frozen=false WHERE address_id=0 AND route_scope='global'`} {
		tx, err := f.db.BeginTx(f.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`SET LOCAL forest.route_command='on'`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err == nil {
			t.Fatal("invalid feedback membership committed")
		}
	}
	f.apply(RouteCommand{Action: "feedbackRemove", Group: first, Users: []int64{67}})
	var cancelled bool
	if err := f.db.QueryRow(`SELECT cancelled FROM v2_entry_first_qualification WHERE user_id=67`).Scan(&cancelled); err != nil || !cancelled {
		t.Fatal("newcomer replay", err, cancelled)
	}
	f.check(67, "vmess-7", "default", "base.example")
}
