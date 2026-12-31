package admin

import (
	"context"
	"database/sql"
	"fmt"
	u "forest/go-api/internal/user"
	"slices"
	"sort"
	"strings"
)

type PreviewTotals struct {
	Valid, Direct, Covered, Hidden, Abnormal, Unknown, Unmatched int
}
type PreviewMember struct {
	ID, FromRule, ToRule  int64
	Before, After, Reason string
}
type AddressImpact struct {
	Before, After                                  PreviewTotals
	Affected, Ownership, Changed, Page, SourceOnly int
	Rows                                           []PreviewMember
}

func previewSummary(report *u.AddressReport, health map[string]string) PreviewTotals {
	result := PreviewTotals{Valid: report.Total, Direct: report.Direct, Covered: report.Covered, Hidden: report.Hidden, Unmatched: report.Unmatched}
	for _, m := range report.All {
		if matchesView(m, "异常", health) {
			result.Abnormal++
		}
		if matchesView(m, "监控不全", health) {
			result.Unknown++
		}
	}
	return result
}
func describePreviewRoute(routes []u.AddressRoute, nodes bool) string {
	seen := map[string]bool{}
	var list []string
	for _, r := range routes {
		label := r.Host
		if nodes {
			label = r.Node + " → " + label
		}
		if label != "" && !seen[label] {
			list = append(list, label)
			seen[label] = true
		}
	}
	sort.Strings(list)
	return strings.Join(list, ", ")
}
func previewSources(routes []u.AddressRoute) string {
	bySource := map[string][]string{}
	for _, route := range routes {
		label := route.Source
		if route.GroupID > 0 {
			label += fmt.Sprintf(" #%d", route.GroupID)
		}
		if route.Root > 0 {
			label += fmt.Sprintf("（来源 #%d）", route.Root)
		}
		bySource[label] = append(bySource[label], route.Node)
	}
	labels := make([]string, 0, len(bySource))
	for label, nodes := range bySource {
		sort.Strings(nodes)
		if len(bySource) > 1 {
			label += " · " + strings.Join(nodes, "、")
		}
		labels = append(labels, label)
	}
	sort.Strings(labels)
	return strings.Join(labels, " / ")
}

func hasExtra(m u.AddressMember) bool {
	for _, r := range m.Routes {
		if r.Source == "额外节点" {
			return true
		}
	}
	return false
}
func (s *DBService) previewAddressChange(ctx context.Context, tx *sql.Tx, old, next NodeAddressGroupRecord, page int) (*AddressImpact, error) {
	if !addressPreviewAllowed() {
		return nil, splitEditInvalid("当前未开放此预览")
	}
	at, _ := addressClock()
	reader := u.NewAddressReportReader(tx, at)
	load := func(g NodeAddressGroupRecord) (*u.AddressReport, error) {
		return reader.Read(ctx, g.ID, -1, true, false, &u.AddressDraft{Rules: activeRules(g), Fixed: g.FixedHost})
	}
	before, err := load(old)
	if err != nil {
		return nil, err
	}
	after, err := load(next)
	if err != nil {
		return nil, err
	}
	var entries []u.DispatchEntry
	for h := range before.Hosts {
		entries = append(entries, u.DispatchEntry{Host: h})
	}
	for h := range after.Hosts {
		if before.Hosts[h] == nil {
			entries = append(entries, u.DispatchEntry{Host: h})
		}
	}
	monitors, err := s.readDispatchMonitorsAt(ctx, tx, entries, true, at)
	if err != nil {
		return nil, err
	}
	health := map[string]string{}
	for _, m := range monitors {
		health[m.Host] = monitorLabel(m)
	}
	res := &AddressImpact{Page: max(1, min(1000000, page)), Before: previewSummary(before, health), After: previewSummary(after, health)}
	prior, future := ruleMap(old), ruleMap(next)
	byID := map[int64]u.AddressMember{}
	for _, m := range before.All {
		if m.Valid {
			byID[m.ID] = m
		}
	}
	for _, m := range after.All {
		if !m.Valid {
			continue
		}
		prev := byID[m.ID]
		moved := m.Rule != prev.Rule
		if moved {
			res.Ownership++
		}
		from, to := describePreviewRoute(prev.Routes, false), describePreviewRoute(m.Routes, false)
		reason := "入口变化"
		routeChanged := true
		if from == to {
			from, to = describePreviewRoute(prev.Routes, true), describePreviewRoute(m.Routes, true)
			reason = "节点映射变化"
			if from == to {
				left, right := prior[prev.Rule], future[m.Rule]
				if (hasExtra(prev) || hasExtra(m)) && (!slices.Equal(left.ExtraNodes, right.ExtraNodes) || left.ExtraNodesPosition != right.ExtraNodesPosition) {
					reason = "额外节点配置变化"
					from, to = fmt.Sprintf("%d 个", len(left.ExtraNodes)), fmt.Sprintf("%d 个", len(right.ExtraNodes))
				} else if beforeSource, afterSource := previewSources(prev.Routes), previewSources(m.Routes); beforeSource != afterSource {
					routeChanged = false
					reason = "同址分配来源变化"
					from, to = beforeSource, afterSource
					res.SourceOnly++
				} else if moved {
					routeChanged = false
					reason = "仅规则归属变化"
					from = describePreviewRoute(prev.Routes, false)
					to = from
				} else {
					continue
				}
			}
		}
		if routeChanged {
			res.Affected++
		}
		res.Changed++
		if res.Changed > (res.Page-1)*20 && len(res.Rows) < 20 {
			res.Rows = append(res.Rows, PreviewMember{m.ID, prev.Rule, m.Rule, from, to, reason})
		}
	}
	return res, nil
}
