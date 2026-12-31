package user

import (
	"context"
	"testing"
)

func TestAddressTraceDistinguishesRulesAndOverrides(t *testing.T) {
	sel := &nodeAddressSelector{bindings: map[string]int64{"vmess-3": 7}, rules: map[int64][]nodeAddressRule{
		7: {{ID: 8, GroupID: 7, Host: "direct.example", MatchUserIDs: []string{"14"}}},
	}, fixedHosts: map[int64]string{}}
	server := map[string]any{"type": "vmess", "id": int64(3), "host": AddressGroupHost("direct.example")}
	account := serverFetchUser{ID: 14}
	ctx := WithAddressTrace(context.Background())
	traceSelection(ctx, sel, account, server, false, nil, true)
	got := AddressTraceOf(ctx, server)
	if !got.Direct || got.Group != 7 || got.Rule != 8 {
		t.Fatal("missing direct rule", got)
	}
	ctx = WithAddressTrace(context.Background())
	traceSelection(ctx, sel, account, server, true, nil, true)
	if AddressTraceOf(ctx, server).Rule != 0 {
		t.Fatal("insider wrongly credited")
	}
	service := &DBService{}
	if err := service.RecordAddressDelivery(ctx, account.ID, []string{"private.example"}); err != nil {
		t.Fatal(err)
	}
	trace := ctx.Value(addressTraceKey{}).(*addressTrace)
	trace.reset(service, 23)
	if trace.private {
		t.Fatal("private status retained across requests")
	}
	ctx = WithAddressTrace(context.Background())
	server["host"] = InvestigationHost{Value: "over.example", GroupID: 2}
	traceSelection(ctx, sel, account, server, false, nil, true)
	if v := AddressTraceOf(ctx, server); v.Direct || v.Rule != 8 {
		t.Fatal("incorrect coverage", v)
	}
	sel.fixedHosts[7] = "direct.example"
	server["host"] = AddressGroupHost("direct.example")
	ctx = WithAddressTrace(context.Background())
	traceSelection(ctx, sel, account, server, false, nil, true)
	if AddressTraceOf(ctx, server).Direct {
		t.Fatal("fixed host was attributed as direct")
	}
}
func TestAddressLayoutPartialOverlap(t *testing.T) {
	rules := []AddressRuleSpec{{ID: 1, MatchUserIDRanges: []string{"1-12"}}, {ID: 2, MatchUserIDs: []string{"2"}, MatchUserIDRanges: []string{"8-2000000000"}}}
	layout := NewAddressLayout(rules)
	overlap := layout.Conflicts(rules, []int64{1, 2, 7, 8, 10, 40}, []int64{2, 8})
	if len(overlap) != 2 || overlap[0].Winner != 2 || overlap[0].Range != "2" || overlap[0].Valid != 1 || overlap[1].Winner != 1 || overlap[1].Accounts != 2 || overlap[1].Valid != 1 || !layout.Future(2, 40) {
		t.Fatal(overlap)
	}
}
