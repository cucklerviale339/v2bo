package aiops

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"

	"forest/go-api/internal/admin"
)

type probeArguments struct {
	admin.AIProbeSelection
	Revision  string `json:"revision"`
	RunID     int64  `json:"run_id"`
	MonitorID *int64 `json:"monitor_id"`
	PoolID    *int64 `json:"pool_id"`
	Reason    string `json:"reason"`
	Host      string `json:"host"`
	Kind      string `json:"kind"`
	Limit     int    `json:"limit"`
	Offset    int    `json:"offset"`
}

func (s *Service) callProbeTool(ctx context.Context, actor, session int64, call ToolCall) (ToolOutcome, error) {
	var a probeArguments
	if json.Unmarshal([]byte(call.Function.Arguments), &a) != nil {
		return ToolOutcome{}, ErrValidation
	}
	if a.Limit == 0 {
		a.Limit = 20
	}
	if a.Limit > 50 {
		a.Limit = 50
	}
	a.Host = strings.TrimSuffix(strings.TrimSpace(a.Host), ".")
	if a.Limit < 1 || a.Offset < 0 || a.Offset > 10000 || len(a.Host) > 253 || !oneOf(a.Kind, "", "entry", "pool") {
		return ToolOutcome{}, ErrValidation
	}
	// Do not give staff or shared staff sessions visibility into the probe fleet.
	if err := s.requireAdmin(ctx, actor); err != nil {
		return ToolOutcome{}, safeAIError(err)
	}
	if err := panelAdminSession(ctx, s.db, session, false); err != nil {
		return ToolOutcome{}, safeAIError(err)
	}
	var result any
	var err error
	switch call.Function.Name {
	case "entry_probe_run":
		for _, ids := range [][]int64{a.MonitorIDs, a.PoolIDs, a.ProbeIDs} {
			if ids != nil && len(ids) == 0 {
				return ToolOutcome{}, ErrValidation
			}
		}
		sel := a.AIProbeSelection
		if !sel.Valid() {
			return ToolOutcome{}, ErrValidation
		}
		typ, id := probePrimary(sel)
		payload, _ := json.Marshal(probePlan{Selection: sel})
		action, e := s.proposeAction(ctx, actor, session, call.ID, actionSpec{Kind: "entry_probe_run", TargetID: id, TargetType: typ, Payload: payload, Reason: a.Reason})
		if e != nil {
			return ToolOutcome{}, safeAIError(e)
		}
		if action.Status != "pending" {
			return ToolOutcome{}, ErrConflict
		}
		raw, _ := json.Marshal(actionToolSummary(action))
		return ToolOutcome{ActionID: action.ID, Content: string(raw), Pending: true}, nil
	case "entry_probe_result":
		if a.RunID <= 0 {
			return ToolOutcome{}, ErrValidation
		}
		result, err = s.readProbeResult(ctx, a)
	case "probes_list":
		reader, ok := s.panel.(interface {
			ListAIProbeStatus(context.Context) ([]admin.AIProbeStatus, admin.AIProbeOverview, error)
		})
		if !ok {
			return ToolOutcome{}, ErrUnavailable
		}
		items, summary, e := reader.ListAIProbeStatus(ctx)
		if e != nil {
			return ToolOutcome{}, safeAIError(e)
		}
		result = struct {
			pageDTO[admin.AIProbeStatus]
			Summary admin.AIProbeOverview `json:"summary"`
		}{boundedPage(window(items, a.Limit, a.Offset), int64(len(items)), a.Limit, a.Offset, maxToolOutputBytes-1024), summary}
	case "host_references":
		result, err = s.readHostReferences(ctx, a)
	case "entry_coverage", "entry_health", "backup_ips_list", "entry_probe_targets", "entry_health_detail":
		result, err = s.readProbeTargets(ctx, a, call.Function.Name)
	default:
		return ToolOutcome{}, ErrValidation
	}
	if err != nil {
		return ToolOutcome{}, safeAIError(err)
	}
	raw, e := json.Marshal(result)
	if e != nil || len(raw) > maxToolOutputBytes {
		return ToolOutcome{}, ErrUnavailable
	}
	return ToolOutcome{Content: string(raw)}, nil
}

type probeSample struct {
	ProbeID    int64  `json:"probe_id"`
	Online     bool   `json:"online"`
	Status     string `json:"status"`
	ReportedAt *int64 `json:"reported_at"`
	LatencyMS  *int64 `json:"latency_ms,omitempty"`
	ResolvedIP string `json:"resolved_ip,omitempty"`
}

func validProbeIP(raw string) string {
	if ip, err := netip.ParseAddr(raw); err == nil && ip.Zone() == "" {
		return ip.Unmap().String()
	}
	return ""
}
func projectSample(st admin.DispatchMonitorState) probeSample {
	x := probeSample{ProbeID: st.ProbeID, Online: st.Online, ReportedAt: st.ReportedAt}
	switch {
	case !st.Online:
		x.Status = "offline_or_disabled"
	case st.ReportedAt == nil:
		x.Status = "no_report"
	case st.Stale || st.Success == nil:
		x.Status = "stale"
	default:
		x.Status = "failed"
		if *st.Success {
			x.Status = "passed"
		}
		x.LatencyMS = st.LatencyMS
		x.ResolvedIP = validProbeIP(st.ResolvedIP)
	}
	return x
}

// Keep user lists and the pool's internal ownership and reservation data
// out of model context. The full list of samples is paged independently.
type probeTargetInfo struct {
	Kind        string        `json:"kind"`
	MonitorID   int64         `json:"monitor_id,omitempty"`
	PoolID      int64         `json:"pool_id,omitempty"`
	Host        string        `json:"host"`
	Port        int64         `json:"port,omitempty"`
	Enabled     bool          `json:"enabled"`
	PoolHealth  string        `json:"pool_health,omitempty"`
	Coverage    string        `json:"coverage,omitempty"`
	Available   *bool         `json:"available,omitempty"`
	Used        *bool         `json:"used,omitempty"`
	Sources     []string      `json:"sources,omitempty"`
	SourceCount int           `json:"source_count,omitempty"`
	UserIDCount int           `json:"user_id_count,omitempty"`
	RangeCount  int           `json:"range_count,omitempty"`
	Ranges      []string      `json:"range_preview,omitempty"`
	ProbeCount  int           `json:"probe_count"`
	Passed      int           `json:"passed"`
	Failed      int           `json:"failed"`
	Unknown     int           `json:"unknown"`
	Samples     []probeSample `json:"samples,omitempty"`
	More        bool          `json:"more_samples,omitempty"`
}

func probeLabels(v []string) []string {
	out := []string{}
	for _, label := range window(v, 8, 0) {
		out = append(out, clip(label, 80))
	}
	return out
}
func (t *probeTargetInfo) addSample(st admin.DispatchMonitorState) {
	row := projectSample(st)
	t.ProbeCount++
	switch row.Status {
	case "passed":
		t.Passed++
	case "failed":
		t.Failed++
	default:
		t.Unknown++
	}
	t.Samples = append(t.Samples, row)
}
func (s *Service) readProbeTargets(ctx context.Context, a probeArguments, name string) (any, error) {
	detail := name == "entry_health_detail"
	if detail {
		if (a.MonitorID == nil) == (a.PoolID == nil) || a.MonitorID != nil && *a.MonitorID <= 0 || a.PoolID != nil && *a.PoolID <= 0 {
			return nil, ErrValidation
		}
	}
	showEntry := name != "backup_ips_list" && a.Kind != "pool" && a.PoolID == nil
	showPool := name != "entry_coverage" && name != "entry_health" && a.Kind != "entry" && a.MonitorID == nil
	items := []probeTargetInfo{}
	matches := func(h string) bool { return a.Host == "" || strings.EqualFold(a.Host, strings.TrimSuffix(h, ".")) }
	if showEntry {
		reader, ok := s.panel.(interface {
			ListDispatchMonitors(context.Context) ([]admin.DispatchMonitor, error)
		})
		if !ok {
			return nil, ErrUnavailable
		}
		entries, err := reader.ListDispatchMonitors(ctx)
		if err != nil {
			return nil, err
		}
		for _, m := range entries {
			if !matches(m.Host) || m.Deleted || a.MonitorID != nil && *a.MonitorID != m.ID {
				continue
			}
			if name == "entry_probe_targets" && m.ID == 0 {
				continue
			}
			t := probeTargetInfo{Kind: "entry", MonitorID: m.ID, Host: m.Host, Enabled: m.Enabled, PoolHealth: m.PoolHealth}
			if m.ID > 0 || m.PoolHealth != "" {
				t.Port = m.CheckPort
			}
			if name == "entry_health" || name == "entry_coverage" {
				t.Sources = probeLabels(m.Sources)
				t.SourceCount = len(m.Sources)
				t.UserIDCount = len(m.UserIDs)
				t.RangeCount = len(m.UserIDRanges)
				t.Ranges = probeLabels(m.UserIDRanges)
			}
			for _, x := range m.States {
				t.addSample(x)
			}
			items = append(items, t)
		}
	}
	if showPool {
		reader, ok := s.panel.(interface {
			ReadDispatchPool(context.Context) ([]admin.DispatchPoolItem, error)
		})
		if !ok {
			return nil, ErrUnavailable
		}
		pool, err := reader.ReadDispatchPool(ctx)
		if err != nil {
			return nil, err
		}
		for _, m := range pool {
			if !matches(m.IP) || a.PoolID != nil && *a.PoolID != m.ID {
				continue
			}
			t := probeTargetInfo{Kind: "pool", PoolID: m.ID, Host: m.IP, Port: m.Port, Enabled: m.Enabled, PoolHealth: m.Status, Available: &m.Available, Used: &m.Used}
			for _, x := range m.States {
				t.addSample(x.DispatchMonitorState)
			}
			items = append(items, t)
		}
	}
	revision := probeTargetRevision(name, a, items)
	if a.Revision != "" && revision != a.Revision {
		return nil, ErrConflict
	}
	if detail {
		if len(items) == 0 {
			return nil, ErrNotFound
		}
		t := items[0]
		samples := t.Samples
		t.Samples = nil
		return struct {
			Revision string          `json:"revision"`
			Target   probeTargetInfo `json:"target"`
			pageDTO[probeSample]
		}{revision, t, boundedPage(window(samples, a.Limit, a.Offset), int64(len(samples)), a.Limit, a.Offset, maxToolOutputBytes-2048)}, nil
	}
	counts := map[string]int{}
	for i := range items {
		t := &items[i]
		t.Coverage = t.coverage()
		counts[t.Coverage]++
		if name == "entry_coverage" {
			t.Samples = nil
			t.Ranges = nil
			t.Sources = nil
		}
		if len(t.Samples) > 20 {
			t.Samples = t.Samples[:20]
			t.More = true
		}
	}
	return struct {
		Revision string         `json:"revision"`
		Summary  map[string]int `json:"coverage_counts"`
		pageDTO[probeTargetInfo]
	}{revision, counts, boundedPage(window(items, a.Limit, a.Offset), int64(len(items)), a.Limit, a.Offset, maxToolOutputBytes-1024)}, nil
}

type probeRunRow struct {
	Host       string `json:"host"`
	Port       int64  `json:"port"`
	ProbeID    int64  `json:"probe_id"`
	Status     string `json:"status"`
	LatencyMS  *int64 `json:"latency_ms,omitempty"`
	ResolvedIP string `json:"resolved_ip,omitempty"`
	ReportedAt *int64 `json:"reported_at,omitempty"`
}
type probeRunPage struct {
	RunID      int64  `json:"run_id"`
	Status     string `json:"status"`
	CreatedAt  int64  `json:"created_at"`
	DeadlineAt int64  `json:"deadline_at"`
	Received   int64  `json:"received"`
	Failed     int64  `json:"failed"`
	Missing    int64  `json:"missing"`
	pageDTO[probeRunRow]
}

// Reading a receipt must not advance a run or trigger history cleanup.
// Read the header and page from one snapshot even while agents report.
func (s *Service) readProbeResult(ctx context.Context, a probeArguments) (probeRunPage, error) {
	out := probeRunPage{RunID: a.RunID}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT r.status,r.created_at,r.deadline_at,count(b.probe_id),
 count(*) FILTER(WHERE b.reported_at IS NOT NULL AND b.success IS NOT NULL),
 count(*) FILTER(WHERE b.reported_at IS NOT NULL AND b.success IS FALSE)
 FROM v2_dispatch_check_run r LEFT JOIN v2_dispatch_check_target t ON t.run_id=r.id AND t.kind='run'
 LEFT JOIN v2_dispatch_check_binding b ON b.target_id=t.id WHERE r.id=$1 GROUP BY r.id`, a.RunID).Scan(&out.Status, &out.CreatedAt, &out.DeadlineAt, &out.Total, &out.Received, &out.Failed)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	if out.Status == "running" && out.DeadlineAt <= time.Now().Unix() {
		out.Status = "timeout"
	}
	out.Missing = out.Total - out.Received
	rows, err := tx.QueryContext(ctx, `SELECT t.host,t.port,b.probe_id,b.success,b.latency_ms,b.resolved_ip,b.reported_at
 FROM v2_dispatch_check_target t JOIN v2_dispatch_check_binding b ON b.target_id=t.id
 WHERE t.kind='run' AND t.run_id=$1 ORDER BY t.id,b.probe_id LIMIT $2 OFFSET $3`, a.RunID, a.Limit, a.Offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	items := []probeRunRow{}
	for rows.Next() {
		var x probeRunRow
		var success sql.NullBool
		var ip string
		if err = rows.Scan(&x.Host, &x.Port, &x.ProbeID, &success, &x.LatencyMS, &ip, &x.ReportedAt); err != nil {
			return out, err
		}
		if !success.Valid || x.ReportedAt == nil {
			x.LatencyMS = nil
			x.Status = "pending"
			if out.Status != "running" {
				x.Status = "missing"
			}
		} else {
			x.ResolvedIP = validProbeIP(ip)
			x.Status = "failed"
			if success.Bool {
				x.Status = "passed"
			}
		}
		items = append(items, x)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.pageDTO = boundedPage(items, out.Total, a.Limit, a.Offset, maxToolOutputBytes-1024)
	return out, tx.Commit()
}

func (t probeTargetInfo) coverage() string {
	switch {
	case t.Kind == "entry" && t.MonitorID == 0 && t.PoolHealth != "":
		return "via_pool"
	case t.Kind == "entry" && t.MonitorID == 0:
		return "not_configured"
	case !t.Enabled:
		return "disabled"
	case t.ProbeCount == 0:
		return "no_probe"
	case t.Unknown == t.ProbeCount:
		return "no_fresh_sample"
	case t.Unknown > 0:
		return "partial"
	default:
		return "observed"
	}
}

// Stable topology, not a frozen historical snapshot of live observations.
func probeTargetRevision(name string, a probeArguments, items []probeTargetInfo) string {
	slices.SortFunc(items, func(a, b probeTargetInfo) int {
		if n := strings.Compare(a.Kind, b.Kind); n != 0 {
			return n
		}
		if n := strings.Compare(a.Host, b.Host); n != 0 {
			return n
		}
		if n := cmp.Compare(a.MonitorID, b.MonitorID); n != 0 {
			return n
		}
		return cmp.Compare(a.PoolID, b.PoolID)
	})
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode([]any{name, a.Host, a.Kind, a.MonitorID, a.PoolID})
	for _, x := range items {
		ids := make([]int64, len(x.Samples))
		for i, s := range x.Samples {
			ids[i] = s.ProbeID
		}
		_ = enc.Encode([]any{x.Kind, x.MonitorID, x.PoolID, x.Host, x.Port, x.Enabled, ids, x.Used, x.Sources, x.SourceCount, x.UserIDCount, x.RangeCount, x.Ranges})
	}
	return hex.EncodeToString(h.Sum(nil))
}
func (s *Service) readHostReferences(ctx context.Context, a probeArguments) (any, error) {
	if a.Host == "" || strings.ContainsAny(a.Host, "/\\?#@ \t\n") {
		return nil, ErrValidation
	}
	reader, ok := s.panel.(interface {
		ReadAIHostReferences(context.Context, string) (string, []admin.AIHostReference, error)
	})
	if !ok {
		return nil, ErrUnavailable
	}
	mode, items, err := reader.ReadAIHostReferences(ctx, a.Host)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal([]any{mode, a.Host, items})
	revision := hashOperation(string(body))
	if a.Revision != "" && revision != a.Revision {
		return nil, ErrConflict
	}
	return struct {
		Mode     string `json:"mode"`
		Host     string `json:"host"`
		Revision string `json:"revision"`
		pageDTO[admin.AIHostReference]
	}{mode, a.Host, revision, boundedPage(window(items, a.Limit, a.Offset), int64(len(items)), a.Limit, a.Offset, maxToolOutputBytes-1024)}, nil
}
