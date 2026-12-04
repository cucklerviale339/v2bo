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
