package admin

import (
	"testing"
	"time"
)

func TestPostgresRouteDeletedIDCannotInheritExplicitSelectorsOrReceipts(t *testing.T) {
	f := startRouteAdmin(t)
	f.apply(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "individual", Host: "special.example", IDs: []string{"5", "15"}}})
	f.apply(RouteCommand{Action: "insider", Insider: &RouteInsider{Name: "single", Host: "single.example", IDs: []string{"42"}}})
	f.exec(`INSERT INTO v2_entry_receipt(user_id,node,address_id,group_id,epoch,source,host,port,delivered_at,precise)
 VALUES(5,'vmess-7',1,405,1,'group','range.example',18443,$1,true)`, time.Now().Unix()-1)
	f.exec(`DELETE FROM v2_user WHERE id IN (5,42)`)
	f.exec(`INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 SELECT id,'reuse-'||id||'@example.test','x','00000000-0000-0000-1000-'||lpad(id::text,12,'0'),
 lpad(id::text,32,'f'),1,1,1000000,1,1 FROM unnest(ARRAY[5,42]) id`)
	f.check(5, "vmess-7", "default", "base.example")
	f.check(15, "vmess-7", "insider", "special.example")
	f.check(42, "vmess-7", "default", "base.example")
	var inactive, old int
	if err := f.db.QueryRow(`SELECT count(*) FROM v2_insider_rule WHERE name='single' AND enabled=0`).Scan(&inactive); err != nil || inactive != 1 {
		t.Fatal(err, inactive)
	}
	if err := f.db.QueryRow(`SELECT count(*) FROM v2_entry_receipt WHERE user_id=5`).Scan(&old); err != nil || old != 1 {
		t.Fatal("missing historical evidence", err)
	}
	if v := f.members(RouteQuery{User: 5}); v.Total != 1 || v.Items[0].Actual != 0 || len(v.Items[0].Receipts) > 0 {
		t.Fatal("new identity received old history", v)
	}
}
