package probeagent

import (
	"net/http"
	"testing"
	"time"
)

func TestAgentReceiptsCoverAcceptedKindsOncePerPoll(t *testing.T) {
	main := &Agent{cfg: Config{Interval: time.Second}}
	aux := &Agent{auxiliary: true, auxiliaryParent: main}
	collect := func() http.Header {
		r := &http.Request{Header: make(http.Header)}
		main.addTaskReceipts(r)
		return r.Header
	}
	if len(collect()) != 0 {
		t.Fatal("reported tasks before polling")
	}
	main.acknowledgeTasks([]Task{{TargetID: 1}, {TargetID: 1}, {TargetID: 2}, {TargetID: -4}})
	aux.acknowledgeTasks([]Task{{TargetID: -1, Kind: "entry"}, {TargetID: -2, Kind: "entry"}, {TargetID: -3, Kind: "port"}, {TargetID: -4, Kind: "pool"}, {TargetID: -5, Kind: "run"}, {TargetID: -5, Kind: "run"}, {TargetID: 5}})
	h := collect()
	if h.Get("X-Forest-DNS-Tasks") != "2" || h.Get("X-Forest-Monitor-Tasks") != "2,1,1,1" {
		t.Fatal(h)
	}
	if len(collect()) != 0 {
		t.Fatal("a previous poll was reused")
	}
	aux.acknowledgeTasks([]Task{{TargetID: -42}})
	if len(collect()) != 0 {
		t.Fatal("old panel counted as empty")
	}
	aux.acknowledgeTasks(nil)
	if h = collect(); h.Get("X-Forest-Monitor-Tasks") != "0,0,0,0" || len(h) != 1 {
		t.Fatal(h)
	}
	main.dnsReceipt.Store(&taskReceipt{at: time.Now().Add(-10 * time.Minute), value: "99"})
	if len(collect()) != 0 {
		t.Fatal("stale receipt reused")
	}
}
