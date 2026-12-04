package admin

import (
	"testing"
	"time"

	usersvc "forest/go-api/internal/user"
)

func TestPostgresOrdinaryDeliveryDoesNotCreditOriginalEntrance(t *testing.T) {
	f := newInvestigationIntegration(t)
	g := f.group("range.example")
	const userID int64 = 11
	const ordinaryHost = "ordinary.example"
	user := usersvc.NewDBService(f.s.cfg, f.db)
	ordinary := usersvc.InvestigationDelivery{GroupID: g.ID, Generation: g.Generation, Host: ordinaryHost}
	original := usersvc.InvestigationDelivery{GroupID: g.ID, Generation: g.Generation, Host: g.Host}
	at := time.Now().Unix()
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := f.db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	groupCount := func() int {
		return count(`SELECT count(*) FROM v2_dispatch_investigation_delivery WHERE group_id=$1 AND generation=$2 AND user_id=$3`, g.ID, g.Generation, userID)
	}
	stabilityCount := func() int {
		return count(`SELECT count(*) FROM v2_dispatch_stability_receipt WHERE user_id=$1 AND (host=$2 OR host=$3)`, userID, g.Host, ordinaryHost)
	}
	hostCount := func(host string) int {
		return count(`SELECT count(*) FROM v2_dispatch_host_exposure WHERE host=$1 AND user_id=$2`, host, userID)
	}

	if err := user.RecordInvestigationDelivery(f.ctx, userID, []usersvc.InvestigationDelivery{ordinary}, at); err != nil {
		t.Fatal(err)
	}
	if groupCount() != 0 || stabilityCount() != 0 || hostCount(ordinaryHost) != 1 || hostCount(g.Host) != 0 {
		t.Fatal("ordinary-only delivery should record exposure without crediting the original entrance")
	}
	if err := user.RecordInvestigationDelivery(f.ctx, userID, []usersvc.InvestigationDelivery{ordinary, original}, at+1); err != nil {
		t.Fatal(err)
	}
	if groupCount() != 1 || stabilityCount() != 1 || hostCount(ordinaryHost) != 1 || hostCount(g.Host) != 1 {
		t.Fatal("both endpoints should be recorded, with separate original-entrance lifecycle evidence")
	}
	if count(`SELECT count(*) FROM v2_dispatch_stability_receipt WHERE user_id=$1 AND host=$2 AND first_at=$3`, userID, g.Host, at+1) != 1 {
		t.Fatal("original-entrance stability must start at its own first receipt")
	}
}

func TestPostgresOrdinaryPullCountsFollowTheGroupAndEntryRevision(t *testing.T) {
	f := newInvestigationIntegration(t)
	first := f.group("range.example")
	const host = "ordinary.example"
	var secondID int64
	err := f.db.QueryRow(`INSERT INTO v2_dispatch_investigation_group
(root_id,name,kind,host,monitor_id,epoch_at,created_at,ordinary_host,ordinary_address_group_id)
VALUES(0,'second','observation','old.example',$1,1,1,$2,1) RETURNING id`, first.MonitorID, host).Scan(&secondID)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE v2_dispatch_investigation_group SET root_id=id WHERE id=$1`, secondID)
	f.exec(`UPDATE v2_dispatch_investigation_group SET ordinary_host=$1,ordinary_address_group_id=1 WHERE id=$2`, host, first.ID)
	f.exec(`UPDATE v2_dispatch_investigation_member SET root_id=$1,group_id=$1 WHERE group_id=$2 AND user_id=12`, secondID, first.ID)

	user := usersvc.NewDBService(f.s.cfg, f.db)
	receipt := func(id int64) usersvc.InvestigationDelivery {
		t.Helper()
		assignments, err := usersvc.LoadInvestigationAssignments(f.ctx, f.db, id)
		if err != nil || len(assignments) != 1 {
			t.Fatalf("user %d assignments %v, err %v", id, assignments, err)
		}
		a := assignments[0]
		return usersvc.InvestigationDelivery{GroupID: a.GroupID, Generation: a.Generation, Host: a.OrdinaryHost, OrdinaryRevision: a.OrdinaryRevision}
	}
	record := func(id int64, entries ...usersvc.InvestigationDelivery) {
		t.Helper()
		if err := user.RecordInvestigationDelivery(f.ctx, id, entries, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id, want int64) {
		t.Helper()
		g, ok := f.visibleGroup(id)
		if !ok || g.PulledCount != want {
			t.Fatalf("group %d shown=%t, pulled=%d, want %d", id, ok, g.PulledCount, want)
		}
	}
	a, b := receipt(11), receipt(12)
	record(11, usersvc.InvestigationDelivery{Host: first.Host, GroupID: first.ID, Generation: first.Generation})
	record(11, usersvc.InvestigationDelivery{Host: host, GroupID: first.ID, Generation: first.Generation})
	record(11, b)
	check(first.ID, 0)
	check(secondID, 0)
	record(11, a)
	record(11, a)
	check(first.ID, 1)
	check(secondID, 0)
	record(12, b)
	check(secondID, 1)
	f.exec(`UPDATE v2_dispatch_investigation_group SET ordinary_host='different.example' WHERE id=$1`, first.ID)
	check(first.ID, 0)
	f.exec(`UPDATE v2_dispatch_investigation_group SET ordinary_host=$1 WHERE id=$2`, host, first.ID)
	record(11, a)
	check(first.ID, 0)
	check(secondID, 1)
	current := receipt(11)
	if current.Generation != a.Generation || current.OrdinaryRevision != a.OrdinaryRevision+2 {
		t.Fatalf("ordinary entry edits should only increment the entry revision: old %+v, new %+v", a, current)
	}
	record(11, current)
	check(first.ID, 1)
}
