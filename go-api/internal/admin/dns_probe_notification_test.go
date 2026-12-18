package admin

import "testing"

func TestGroupedProbeNotificationTransitions(t *testing.T) {
	const now int64 = 1000
	tests := []struct {
		name             string
		set              dnsProbeNotificationSet
		closeOpen, start bool
	}{
		{"within grace", dnsProbeNotificationSet{groupID: 1, since: 701}, false, false},
		{"five minutes", dnsProbeNotificationSet{groupID: 1, since: 700}, false, true},
		{"ongoing announced", dnsProbeNotificationSet{groupID: 2, since: 300, openID: 9, openCreatedAt: 600}, false, false},
		{"last rule recovered", dnsProbeNotificationSet{openID: 9, openCreatedAt: 600, openNotifiedAt: 601}, true, false},
		{"cancel obsolete pending", dnsProbeNotificationSet{openID: 9, openCreatedAt: 600}, true, false},
		{"outage recurred while stopped", dnsProbeNotificationSet{groupID: 2, since: 900, openID: 9, openCreatedAt: 600}, true, false},
		{"new outage already matured", dnsProbeNotificationSet{groupID: 2, since: 650, openID: 9, openCreatedAt: 600}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			closeOpen, start := tt.set.transitions(now)
			if closeOpen != tt.closeOpen || start != tt.start {
				t.Fatalf("got close=%v start=%v; want close=%v start=%v", closeOpen, start, tt.closeOpen, tt.start)
			}
		})
	}
}
