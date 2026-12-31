package admin

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestPostgresEntryFocusedEditorKeepsProtectedRoster(t *testing.T) {
	f, ctx, ordinary, _ := entryFixture(t)
	migrateFixture(t, ctx, f)
	f.exec(`INSERT INTO v2_dispatch_monitor(host,check_port,enabled,check_interval_sec,tcp_timeout_ms) VALUES('feedback.example',18443,FALSE,30,500)`)
	f.exec(`INSERT INTO v2_dispatch_investigation_group(root_id,name,kind,host,monitor_id,manual_only,roster_frozen,route_scope,policy,epoch_at,created_at)
 SELECT 0,'反馈','observation',host,id,TRUE,TRUE,'global','fixed',1,1 FROM v2_dispatch_monitor WHERE host='feedback.example'`)
	g := f.group("feedback.example")
	f.exec("UPDATE v2_dispatch_investigation_group SET root_id=id WHERE id=$1", g.ID)
	f.exec("INSERT INTO v2_dispatch_global_member(user_id,group_id,joined_at) VALUES(11,$1,1),(12,$1,1)", g.ID)
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('private.example','["11","15"]',1,1)`)
	for _, lookup := range []UserLookupRequest{{EntryOnly: true, IDs: []int64{11, 12, 15}}, {EntryOnly: true, Keyword: "invest-12@example.test"}} {
		rows, e := f.s.LookupUsers(ctx, lookup)
		if e != nil || len(rows) != 1 || rows[0].ID != 12 {
			t.Fatal("invalid entry search", len(rows), e)
		}
	}
	rows, e := f.s.LookupUsers(ctx, UserLookupRequest{IDs: []int64{11, 12, 15}})
	if e != nil || len(rows) != 3 {
		t.Fatal("ordinary admin lookup changed", e)
	}
	read := func(id int64) InvestigationGroup {
		t.Helper()
		result, e := f.s.GetInvestigationAllocation(ctx, id)
		if e != nil || len(result.Groups) != 1 || len(result.Events) != 0 || result.Groups[0].ID != id {
			t.Fatalf("focused read id=%d groups=%d: %v", id, len(result.Groups), e)
		}
		return result.Groups[0]
	}
	f.exec("UPDATE v2_dispatch_monitor SET enabled=false WHERE id=$1", ordinary.MonitorID)
	v := read(ordinary.ID)
	if slices.Contains(v.UserIDs, "11") || slices.Contains(v.ExcludedUserIDs, "15") {
		t.Fatal("protected ordinary member exposed")
	}
	v = read(g.ID)
	if v.ManualRosterUserIDs == nil || !slices.Equal(*v.ManualRosterUserIDs, []string{"12"}) || v.ValidSubscriptionCount != 1 || v.MemberCount != 1 {
		t.Fatal("incorrect roster", v)
	}
	edit := func(want []string) error {
		return f.s.EditInvestigation(ctx, InvestigationEdit{ID: v.ID, Revision: v.Revision, Name: v.Name, Host: v.Host, ManualOnly: true, Policy: "fixed", UserIDs: &want, VisibleBefore: v.ManualRosterUserIDs})
	}
	if e := f.s.ReleaseInvestigation(ctx, InvestigationRelease{ID: v.ID, Revision: v.Revision, EntryOnly: true, UserIDs: []string{"11", "12"}}); e == nil {
		t.Fatal("release accepted excluded member")
	}
	if edit([]string{"12", "15"}) == nil {
		t.Fatal("private member was accepted")
	}
	f.exec("UPDATE v2_insider_rule SET enabled=0")
	if edit([]string{"13"}) == nil {
		t.Fatal("accepted a changed projection")
	}
	f.exec("UPDATE v2_insider_rule SET enabled=1")
	if e := edit([]string{"13"}); e != nil {
		t.Fatal(e)
	}
	f.assertUserHosts(11, "private.example")
	f.assertUserHosts(12, "base.example")
	f.assertUserHosts(13, g.Host)
	f.assertUserHosts(14, ordinary.Host)
	assertFeedbackLinks(t, f, []int64{12, 13}, 0)
	// The focused edit cannot mutate the hidden member's old links. The
	// separate full-site upgrade reconciles those without changing #11's rule.
	assertFeedbackLinks(t, f, []int64{11}, 1)
	v = read(g.ID)
	if !slices.Equal(*v.ManualRosterUserIDs, []string{"13"}) {
		t.Fatal("unexpected roster")
	}
	if e := edit([]string{}); e != nil {
		t.Fatal(e)
	}
	v = read(g.ID)
	if v.ManualRosterUserIDs == nil || len(*v.ManualRosterUserIDs) != 0 || v.MemberCount != 0 {
		t.Fatal("empty visible feedback roster cannot be edited")
	}
	f.exec("UPDATE v2_insider_rule SET enabled=0")
	f.assertUserHosts(11, g.Host)
	f.assertUserHosts(13, "base.example")
	f.assertUserHosts(14, ordinary.Host)
	if !slices.Equal(*read(g.ID).ManualRosterUserIDs, []string{"11"}) {
		t.Fatal("hidden assignment lost")
	}
}

func TestEntryHistoryProjection(t *testing.T) {
	raw := json.RawMessage(`{"before":{"host":"before.example","user_ids":["1777"],"confirmation_proof":{"user_id":1777}},"after":{"private":"secret"},"reason":"member 1777","user_ids":[1777,"11"],"pulled_ids":["1777","11"],"unpulled_ids":[22],"evidence":{"mode":"manual","warnings":["user 1777"],"private":"secret"},"confirmation":{"version":1,"user_id":1777},"partitions":[{"group_id":5,"user_ids":[1777],"kind":"confirmed","host":"restricted.example"},{"group_id":8,"user_ids":[11,1777],"host":"public.example"}]}`)
	v := string(entryHistoryPayload(raw, func(uid int64) bool { return uid == 1777 }))
	for _, s := range []string{"1777", "secret", "restricted", "confirmation"} {
		if strings.Contains(v, s) {
			t.Fatal("unfiltered", v)
		}
	}
	for _, s := range []string{"before.example", "public.example", `"mode":"manual"`, `"user_ids":[11]`, `"limited":true`, `"unpulled_ids":[22]`} {
		if !strings.Contains(v, s) {
			t.Fatal("missing", v)
		}
	}
}

func TestPostgresEntryHistoryIndependentOfRosters(t *testing.T) {
	f, ctx, g, _ := entryFixture(t)
	f.exec(`INSERT INTO v2_insider_rule(host,match_user_ids,created_at,updated_at) VALUES('private.example','["11"]',1,1)`)
	f.exec(`INSERT INTO v2_dispatch_investigation_event(root_id,group_id,kind,created_at,first_failure_at,payload)
 VALUES($1,$1,'edited',1,0,'{"user_ids":[11,12],"before":{"host":"prior.example","user_ids":[11]},"unrelated":"wrong"}')`, g.ID)
	v, e := f.s.GetEntryHistory(ctx, 1, "management")
	if e != nil || v.ActiveGroupCount == 0 || len(v.Groups) != 0 || len(v.Events) == 0 {
		t.Fatal("history", e)
	}
	if got := string(v.Events[0].Payload); strings.Contains(got, "11") || strings.Contains(got, "wrong") || !strings.Contains(got, "prior.example") || !strings.Contains(got, "[12]") {
		t.Fatal(got)
	}
	v, e = f.s.GetEntryHistory(ctx, 10000, "management")
	if e != nil || v.Page != 1 || len(v.Events) == 0 {
		t.Fatal("page", v.Page, e)
	}
	if _, e = f.s.GetEntryHistory(ctx, 1, "wrong"); e == nil {
		t.Fatal("invalid category accepted")
	}
	var original bool
	if e = f.db.QueryRow("SELECT payload->'user_ids' @> '[11]'::jsonb FROM v2_dispatch_investigation_event WHERE id=$1", v.Events[0].ID).Scan(&original); e != nil || !original {
		t.Fatal("source audit changed", e)
	}
}
