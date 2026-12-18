package aiops

import (
	"context"
	"encoding/json"
	"slices"

	"forest/go-api/internal/admin"
)

// This flag can only narrow an operator's capabilities. It comes from the
// current user turn, never from a relay response or an earlier message.
type inspectionContextKey struct{}

func inspectionTool(name string) bool {
	switch name {
	case "probes_list", "host_references", "entry_coverage", "entry_health", "entry_probe_targets", "entry_health_detail", "entry_probe_result", "backup_ips_list":
		return true
	}
	return false
}
func (s *Service) turnToolDefinitions(ctx context.Context) []ToolDefinition {
	defs := s.toolDefinitions()
	if ctx.Value(inspectionContextKey{}) != true {
		return defs
	}
	return slices.DeleteFunc(defs, func(d ToolDefinition) bool { return !inspectionTool(d.Function.Name) })
}

type probeTurnGuard struct {
	submitted map[string]bool
	previous  string
	repeats   int
}

func probeRunKey(call ToolCall) string {
	if call.Function.Name != "entry_probe_run" {
		return ""
	}
	var sel admin.AIProbeSelection
	if json.Unmarshal([]byte(call.Function.Arguments), &sel) != nil || !sel.Valid() {
		return ""
	}
	slices.Sort(sel.MonitorIDs)
	slices.Sort(sel.PoolIDs)
	slices.Sort(sel.ProbeIDs)
	raw, _ := json.Marshal(sel)
	return string(raw)
}
func (g *probeTurnGuard) duplicateRun(call ToolCall) bool {
	return g.submitted[probeRunKey(call)]
}
func (g *probeTurnGuard) recordRun(call ToolCall, o ToolOutcome) {
	if o.ActionID <= 0 {
		return
	}
	if key := probeRunKey(call); key != "" {
		if g.submitted == nil {
			g.submitted = map[string]bool{}
		}
		g.submitted[key] = true
	}
}

// Stop repeated empty/error pages and unchanging pending runs. A different
// page, a new sample, or work in another domain is forward progress.
func (g *probeTurnGuard) stalled(calls []ToolCall, results []ToolOutcome) bool {
	previous, repeats := g.previous, g.repeats
	g.previous, g.repeats = "", 0
	if len(calls) == 0 || len(calls) != len(results) {
		return false
	}
	keys := make([]string, 0, len(calls))
	for i, c := range calls {
		if !inspectionTool(c.Function.Name) && c.Function.Name != "entry_probe_run" {
			return false
		}
		var v struct {
			Status   string `json:"status"`
			Total    *int64 `json:"total"`
			Received int64  `json:"received"`
			Code     string `json:"code"`
		}
		if json.Unmarshal([]byte(results[i].Content), &v) != nil {
			return false
		}
		if !oneOf(v.Status, "error", "skipped", "running") && (v.Total == nil || *v.Total > 0) {
			return false
		}
		var args map[string]any
		if json.Unmarshal([]byte(c.Function.Arguments), &args) != nil {
			args = nil
		}
		delete(args, "reason")
		raw, _ := json.Marshal([]any{c.Function.Name, args, v})
		keys = append(keys, string(raw))
	}
	slices.Sort(keys)
	raw, _ := json.Marshal(keys)
	g.previous = hashOperation(string(raw))
	g.repeats = 1
	if g.previous == previous {
		g.repeats += repeats
	}
	return g.repeats >= 3
}
