package aiops

import (
	"context"
	"strings"
	"testing"

	"forest/go-api/internal/admin"
)

func TestInspectionExcludesAllActions(t *testing.T) {
	s := &Service{}
	ctx := context.WithValue(context.Background(), inspectionContextKey{}, true)
	defs := s.turnToolDefinitions(ctx)
	if len(defs) != 8 {
		t.Fatal("unexpected inspection tool count", len(defs))
	}
	for _, d := range defs {
		if !inspectionTool(d.Function.Name) || toolCapabilities[d.Function.Name].ActionKind != "" {
			t.Fatal(d.Function.Name)
		}
	}
	for _, name := range []string{"entry_probe_run", "propose_panel_operation", "knowledge_create", "ssh_status", "propose_node_change", "panel_query", "future_tool"} {
		if _, err := s.callTool(ctx, 1, 1, ToolCall{Function: ToolFunction{Name: name, Arguments: "{}"}}); err != ErrForbidden {
			t.Fatal(name, err)
		}
	}
	if len(s.turnToolDefinitions(context.Background())) <= len(defs) {
		t.Fatal("inspection leaked into next turn")
	}
}
func TestProbeGuardTracksProgress(t *testing.T) {
	mk := func(name, args string) ToolCall { return ToolCall{Function: ToolFunction{Name: name, Arguments: args}} }
	var g probeTurnGuard
	a := mk("entry_probe_run", `{"monitor_ids":[3,1],"reason":"a"}`)
	b := mk("entry_probe_run", `{"monitor_ids":[1,3],"reason":"b"}`)
	c := mk("entry_probe_run", `{"pool_ids":[1,3],"reason":"a"}`)
	if g.duplicateRun(a) {
		t.Fatal("first proposal blocked")
	}
	g.recordRun(a, ToolOutcome{ActionID: 3})
	if !g.duplicateRun(b) || g.duplicateRun(c) {
		t.Fatal("identity changed")
	}
	calls := []ToolCall{mk("entry_probe_result", `{"run_id":2}`)}
	rows := []ToolOutcome{{Content: `{"status":"running","total":4,"received":0}`}}
	if g.stalled(calls, rows) || g.stalled(calls, rows) {
		t.Fatal("early guard")
	}
	rows[0].Content = `{"status":"running","total":4,"received":2}`
	if g.stalled(calls, rows) || g.stalled(calls, rows) || !g.stalled(calls, rows) {
		t.Fatal("unchanged receipt loop")
	}
	rows[0].Content = `{"status":"completed","total":4,"received":4}`
	if g.stalled(calls, rows) {
		t.Fatal("ignored progress")
	}
	rows[0].Content = `{"total":0}`
	calls[0] = mk("entry_probe_targets", `{"host":"example.test"}`)
	if g.stalled(calls, rows) || g.stalled(calls, rows) || !g.stalled(calls, rows) {
		t.Fatal("empty lookup loop")
	}
	calls[0] = mk("entry_probe_targets", `{"host":"other.example.test"}`)
	if g.stalled(calls, rows) {
		t.Fatal("new target blocked")
	}
}
func TestProbeSelectionAndProjectionBounds(t *testing.T) {
	if !(admin.AIProbeSelection{MonitorIDs: []int64{7}, PoolIDs: []int64{7}}).Valid() {
		t.Fatal("independent namespaces")
	}
	for _, invalid := range []admin.AIProbeSelection{{}, {PoolIDs: []int64{1, 1}}, {MonitorIDs: []int64{1}, ProbeIDs: []int64{-1}}, {PoolIDs: make([]int64, 21)}} {
		if invalid.Valid() {
			t.Fatal(invalid)
		}
	}
	success := true
	x := projectSample(admin.DispatchMonitorState{ProbeID: 1, Online: true, Stale: true, Success: &success, ResolvedIP: "not-an-ip", Error: "never-send"})
	if x.Status == "passed" || x.ResolvedIP != "" {
		t.Fatal(x)
	}
	labels := make([]string, 30000)
	for i := range labels {
		labels[i] = strings.Repeat("域", 120)
	}
	if got := probeLabels(labels); len(got) != 8 || jsonSize(got) > 2500 {
		t.Fatal(len(got), jsonSize(got))
	}
}
