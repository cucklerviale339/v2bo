package postgres

import "testing"

func TestEntryCorrectionIsScopedToOriginalEvent(t *testing.T) {
	events := []DispatchRiskEvent{
		riskEvent(1, 1, 1, "filtered", `{"pulled_ids":[1,2],"unpulled_ids":[3],"partitions":[{"group_id":2,"user_ids":[1,2]}]}`),
		riskEvent(2, 9, 9, "filtered", `{"pulled_ids":[4,5],"unpulled_ids":[6],"partitions":[{"group_id":10,"user_ids":[4,5]}]}`),
		riskEvent(3, 1, 1, "server_restored", `{"event_id":1}`),
		riskEvent(4, 1, 1, "server_restored", `{"event_id":2}`),
		riskEvent(5, 9, 9, "server_restored", `{"event_id":6}`),
		riskEvent(6, 9, 9, "filtered", `{"pulled_ids":[7,8],"unpulled_ids":[9],"partitions":[{"group_id":11,"user_ids":[7,8]}]}`),
	}
	cases, members, e := ProjectDispatchRisk(events)
	if e != nil {
		t.Fatal(e)
	}
	blocked := blockedRiskUsers(cases, members)
	if len(cases) != 2 || blocked[1] || blocked[2] || !blocked[4] || !blocked[7] {
		t.Fatal("unrelated cases changed", blocked)
	}
}
