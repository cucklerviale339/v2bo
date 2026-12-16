package admin

import (
	"reflect"
	"strings"
	"testing"
)

// All scenarios begin with identical independent controls, two active accounts
// and a verified receipt for #15 only. Mutations are confined to test fixtures.
func previewScopedSplitBeforeChange(t *testing.T, f *splitIntegration) *RouteCommand {
	t.Helper()
	c := scopedAutoPlan(t, f, true)
	if c == nil || c.Action != "split" || !c.autoProof.Isolated || !reflect.DeepEqual(c.Users, []int64{15}) {
		t.Fatal("missing initial isolated split", c)
	}
	rev, err := f.s.previewAutomaticRoute(f.ctx, *c)
	if err != nil || len(rev) != 64 {
		t.Fatal("initial preview", err, rev)
	}
	c.Revision = rev
	return c
}

func verifyScopedSplitBecameHold(t *testing.T, f *splitIntegration, c *RouteCommand) {
	t.Helper()
	unchanged := f.snapshot("v2_entry_assignment", "v2_dispatch_investigation_group", "v2_entry_change", "v2_entry_maintenance")
	if err := f.s.applyAutomaticRoute(f.ctx, *c); err == nil || !strings.Contains(err.Error(), "条件已变化") {
		t.Fatal("a stale automatic split was not rejected on re-evaluation", err)
	}
	if !reflect.DeepEqual(unchanged, f.snapshot("v2_entry_assignment", "v2_dispatch_investigation_group", "v2_entry_change", "v2_entry_maintenance")) {
		t.Fatal("rejected split left a group, membership or maintenance change")
	}
	next := scopedAutoPlan(t, f, true)
	if next == nil || next.Action != "temporary" || next.autoProof.Isolated || len(next.Users) != 0 || next.ReserveHost != "" {
		t.Fatal("uncertain incident should preserve the complete group", next)
	}
	scopedAutoApply(t, f, next)
	if !reflect.DeepEqual(f.snapshot("v2_entry_assignment"), map[string]string{"v2_entry_assignment": unchanged["v2_entry_assignment"]}) {
		t.Fatal("emergency failover altered membership")
	}
}

func TestPostgresScopedOutageCorrelationAnchoredAtFirstFailure(t *testing.T) {
	for _, kind := range []string{"event", "sample"} {
		t.Run(kind, func(t *testing.T) {
			f, at := multiProbeAutoFixture(t)
			original := previewScopedSplitBeforeChange(t, f)
			first := original.autoProof.First
			if first >= at-600 {
				t.Fatal("fixture must start before the moving ten-minute window", first, at)
			}
			f.exec(`INSERT INTO v2_dispatch_history(source,kind,event_type,target_id,host,port,probe_id,version,run_id,sequence,success,payload,created_at)
    VALUES('entry',$1,CASE WHEN $1='event' THEN 'down' ELSE '' END,970,'elsewhere.example',18443,$2,1,1,1,false,'{}',$3),
          ('entry',$1,CASE WHEN $1='event' THEN 'recovered' ELSE '' END,970,'elsewhere.example',18443,$2,1,1,2,true,'{}',$4)`,
				kind, f.pid, first-240, first-210)
			// An older recovered failure must not veto a separate healthy baseline.
			if plan := scopedAutoPlan(t, f, false); plan == nil || plan.Action != "split" || plan.Evidence != original.Evidence {
				t.Fatal("an earlier unrelated incident invalidated the decision", plan)
			}
			// Another entry failed at the same onset and recovered within half a
			// minute. Its live status and the last ten minutes are both healthy.
			f.exec(`UPDATE v2_dispatch_history SET created_at=$1::bigint+(sequence-1)*30
    WHERE target_id=970 AND host='elsewhere.example'`, first)
			verifyScopedSplitBecameHold(t, f, original)
		})
	}
}

func TestPostgresScopedOutageRechecksEligibilityOfComparisonUsers(t *testing.T) {
	for _, change := range []string{"renewed", "unbanned", "new assignment", "new registration", "same-second cutoff"} {
		t.Run(change, func(t *testing.T) {
			f, at := multiProbeAutoFixture(t)
			original := previewScopedSplitBeforeChange(t, f)
			first := original.autoProof.First
			// The only *delivered* account is unchanged. A post-onset arrival in
			// the comparison population must not manufacture a smaller subset.
			switch change {
			case "renewed":
				f.exec(`UPDATE v2_user SET expired_at=$1 WHERE id=5`, first-1)
				f.exec(`UPDATE v2_user SET expired_at=$1 WHERE id=5`, at+86400)
			case "unbanned":
				f.exec(`UPDATE v2_user SET banned=1 WHERE id=5; UPDATE v2_user SET banned=0 WHERE id=5`)
			case "new assignment":
				scopedFixtureEdit(t, f, `UPDATE v2_entry_assignment SET updated_at=$1 WHERE address_id=1 AND user_id=5`, first+1)
			case "new registration":
				f.exec(`UPDATE v2_user SET created_at=$1 WHERE id=5`, first+1)
			case "same-second cutoff":
				f.exec(`INSERT INTO v2_entry_eligibility_cutoff(user_id,changed_at) VALUES(5,$1)`, first)
			}
			verifyScopedSplitBecameHold(t, f, original)
		})
	}
}

func TestPostgresScopedOutageUnaffectedByUnrelatedAccounts(t *testing.T) {
	f, at := multiProbeAutoFixture(t)
	original := previewScopedSplitBeforeChange(t, f)
	f.exec(`UPDATE v2_user SET expired_at=$1 WHERE id=42`, at-2000)
	f.exec(`UPDATE v2_user SET expired_at=$1 WHERE id=42`, at+86400)
	f.exec(`UPDATE v2_user SET u=u+1 WHERE id=5`)
	f.exec(`INSERT INTO v2_entry_eligibility_cutoff(user_id,changed_at) VALUES(5,$1)`, original.autoProof.First-7201)
	if next := scopedAutoPlan(t, f, false); next == nil || next.Action != "split" || next.Evidence != original.Evidence {
		t.Fatal("another account or routine traffic blocked a clean incident", next)
	}
	// A different eligible user in the same sized group cannot stand in
	// for an earlier control user, even with backdated fixture timestamps.
	scopedFixtureEdit(t, f, `UPDATE v2_entry_assignment SET user_id=42 WHERE address_id=1 AND user_id=5`)
	f.exec(`UPDATE v2_entry_eligibility_cutoff SET changed_at=$1 WHERE user_id=42`, original.autoProof.First-7201)
	next := scopedAutoPlan(t, f, false)
	if next == nil || next.Action != "split" || next.Evidence == original.Evidence {
		t.Fatal("equal-sized comparison roster swap kept the preview evidence", next)
	}
	if err := f.s.applyAutomaticRoute(f.ctx, *original); err == nil || !strings.Contains(err.Error(), "条件已变化") {
		t.Fatal("same-count roster replacement accepted an obsolete plan", err)
	}
}
