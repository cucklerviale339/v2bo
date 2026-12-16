package admin

import (
	"reflect"
	"testing"
)

func addScopedFeedbackFixture(t *testing.T, f *splitIntegration, uid, at int64) {
	t.Helper()
	scopedFixtureEdit(t, f, `INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,address_id,
 route_scope,lifecycle_role,manual_only,roster_frozen,policy)
 VALUES(520,520,'manual feedback','observation','manual.example',0,1,1,0,'global','ordinary',true,true,'fixed')`)
	scopedFixtureEdit(t, f, `INSERT INTO v2_entry_feedback_member(user_id,group_id,updated_at) VALUES($1,520,$2)`, uid, at)
}

func exitScopedFeedbackFixture(t *testing.T, f *splitIntegration, uid, at int64) {
	t.Helper()
	// Model an exit that leaves the assignment version intact so historical
	// restore chains remain valid, but receipts must start again afterwards.
	scopedFixtureEdit(t, f, `WITH removed AS (DELETE FROM v2_entry_feedback_member WHERE user_id=$1 RETURNING user_id)
 INSERT INTO v2_entry_eligibility_cutoff(user_id,changed_at) SELECT user_id,$2 FROM removed
 ON CONFLICT(user_id) DO UPDATE SET changed_at=greatest(v2_entry_eligibility_cutoff.changed_at,EXCLUDED.changed_at)`, uid, at)
}

func TestPostgresScopedPromotionPauseKeepsReception(t *testing.T) {
	f, at, _ := readyScopedPromotion(t, "ordinary")
	scopedFixtureEdit(t, f, `UPDATE v2_entry_routing SET promotion_paused=true,promotion_observation_only=true WHERE id=1;
 UPDATE v2_entry_scope_policy SET promotion_paused=true WHERE address_id=1;
 UPDATE v2_dispatch_investigation_group SET roster_frozen=true WHERE id=405`)
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 SELECT id,'new-'||id||'@example.test','hash','00000000-0000-0000-0000-'||lpad(id::text,12,'0'),
 lpad(id::text,32,'0'),1,1,1000000,$1,$1 FROM unnest(ARRAY[61,62]) id`, at-20)
	addScopedFeedbackFixture(t, f, 62, at-10)
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "move" || c.Group != 0 || c.Target != 405 || !reflect.DeepEqual(c.Users, []int64{61}) {
		t.Fatal("promotion pause affected reception or admitted a feedback account", c)
	}
	scopedAutoApply(t, f, c)
	if another := scopedAutoPlan(t, f, true); another != nil {
		t.Fatal("unexpected promotion or feedback admission", another)
	}
}

func TestPostgresScopedPromotionFeedbackExitUsesFreshReceipts(t *testing.T) {
	f, at, start := readyScopedPromotion(t, "ordinary")
	c := expectScopedStage(t, f, "promote", "stable")
	rev, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil {
		t.Fatal(err)
	}
	c.Revision = rev
	links := f.snapshot("v2_entry_assignment")
	addScopedFeedbackFixture(t, f, 15, start+20)
	if err = f.s.applyAutomaticRoute(f.ctx, *c); err == nil {
		t.Fatal("a stale promotion moved a feedback account")
	}
	if next := scopedAutoPlan(t, f, true); next != nil {
		t.Fatal("feedback account was promoted", next)
	}
	exitScopedFeedbackFixture(t, f, 15, start+30)
	recordScopedWitness(t, f, 15, 7, start+30)
	if ids := scopedWitnessIDs(t, f, at, start, at-stableObserveSeconds); len(ids) != 0 {
		t.Fatal("pre-exit or same-second evidence survived feedback exit", ids)
	}
	if next := scopedAutoPlan(t, f, true); next != nil {
		t.Fatal("eligible on stale evidence after feedback exit", next)
	}
	if !reflect.DeepEqual(links, f.snapshot("v2_entry_assignment")) {
		t.Fatal("fixture altered assignment identities")
	}
	recordScopedWitness(t, f, 15, 7, start+31)
	expectScopedStage(t, f, "promote", "stable")
}

func TestPostgresScopedPromotionPausePreservesFaultHandling(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	initial := previewScopedSplitBeforeChange(t, f)
	scopedFixtureEdit(t, f, `UPDATE v2_entry_routing SET promotion_paused=true,promotion_observation_only=true WHERE id=1;
 UPDATE v2_entry_scope_policy SET promotion_paused=true WHERE address_id=1;
 UPDATE v2_dispatch_investigation_group SET roster_frozen=true WHERE id=405`)
	if next := scopedAutoPlan(t, f, true); next == nil || next.Action != "split" || next.Evidence != initial.Evidence {
		t.Fatal("promotion controls or freeze suppressed an independent outage", next)
	}
	scopedFixtureEdit(t, f, `UPDATE v2_dispatch_investigation_group SET lifecycle_role='whitelist',epoch_at=$1 WHERE id=405`, at-11000)
	next := scopedAutoPlan(t, f, true)
	if next == nil || next.Action != "temporary" || !next.autoProof.Isolated || len(next.Users) != 0 {
		t.Fatal("promotion controls defeated first-incident protection", next)
	}
	scopedAutoApply(t, f, next)
}

func TestPostgresScopedOutageFeedbackCannotSupplyEvidence(t *testing.T) {
	for _, tc := range []struct {
		name             string
		user, exitOffset int64
	}{
		{"current recipient", 15, 0},
		{"current comparison user", 5, 0},
		{"exited before first failure after prior receipt", 15, -30},
		{"exited comparison user after failure", 5, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := multiProbeAutoFixture(t)
			c := previewScopedSplitBeforeChange(t, f)
			addScopedFeedbackFixture(t, f, tc.user, c.autoProof.First-45)
			if tc.exitOffset != 0 {
				exitScopedFeedbackFixture(t, f, tc.user, c.autoProof.First+tc.exitOffset)
			}
			verifyScopedSplitBecameHold(t, f, c)
		})
	}
}
