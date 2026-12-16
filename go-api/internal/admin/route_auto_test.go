package admin

import (
	"context"
	"testing"

	u "forest/go-api/internal/user"
)

func TestScopedMembershipRequiresFreshExactEvidence(t *testing.T) {
	g := autoGroup{ID: 8, Address: 1, Generation: 3, Epoch: 2, GlobalVersion: 5, NodeVersion: 6, Host: "group.test"}
	base := u.RouteDecision{User: 11, Address: 1, Group: 8, RelationVersion: 123, Generation: 3, BindingVersion: 7, Epoch: 2,
		InsiderVersion: 5, NodeVersion: 6, Host: "group.test", Node: "vmess-9", Source: "group", Port: 443}
	proof := autoReceipt{User: 11, Version: 123, Binding: 7, Node: "vmess-9", Port: 443}
	extra := u.RouteDecision{User: 11, Node: "extra/insider/1/1", Source: "extra"}
	if !autoCurrentUser(g, []u.RouteDecision{base, extra}, proof, false) {
		t.Fatal("an extra node displaced a valid scoped receipt")
	}
	extra.Replacement = true
	if autoCurrentUser(g, []u.RouteDecision{base, extra}, proof, false) {
		t.Fatal("replacement bypassed")
	}
	for name, change := range map[string]func(*u.RouteDecision){
		"no recipient":      func(d *u.RouteDecision) { d.User++ },
		"global":            func(d *u.RouteDecision) { d.Source = "insider" },
		"hidden":            func(d *u.RouteDecision) { d.Host = "" },
		"unknown":           func(d *u.RouteDecision) { d.Unknown = true },
		"scope":             func(d *u.RouteDecision) { d.Address++ },
		"group":             func(d *u.RouteDecision) { d.Group++ },
		"generation":        func(d *u.RouteDecision) { d.Generation++ },
		"epoch":             func(d *u.RouteDecision) { d.Epoch++ },
		"rebind":            func(d *u.RouteDecision) { d.BindingVersion++ },
		"moved back":        func(d *u.RouteDecision) { d.RelationVersion++ },
		"released override": func(d *u.RouteDecision) { d.InsiderVersion++ },
		"node change":       func(d *u.RouteDecision) { d.NodeVersion++ },
		"port":              func(d *u.RouteDecision) { d.Port++ },
		"node":              func(d *u.RouteDecision) { d.Node = "vmess-10" },
	} {
		t.Run(name, func(t *testing.T) {
			d := base
			change(&d)
			if autoCurrentUser(g, []u.RouteDecision{d}, proof, false) {
				t.Fatal("stale receipt accepted")
			}
		})
	}
	d := base
	d.Host = "default.example"
	d.Group = 0
	d.Source = "default"
	d.RelationVersion = 0
	if !autoCurrentUser(g, []u.RouteDecision{d}, autoReceipt{}, true) {
		t.Fatal("new subscriber was not eligible")
	}
	d.RelationVersion = 99
	if autoCurrentUser(g, []u.RouteDecision{d}, autoReceipt{}, true) {
		t.Fatal("voluntary release undone by automatic reception")
	}
}

func autoSamplesFixture() (routeEndpoint, []DispatchHistorySample) {
	d := routeEndpoint{dispatchSplitCandidate: dispatchSplitCandidate{ID: 1, Version: 3, ProbeID: 10, RunID: 7, Sequence: 24, Interval: 30,
		Timeout: 500, Reported: 10000, Host: "host.test", Error: "timeout"}, Source: "entry", Port: 443, IP: "192.0.2.99", Known: true}
	var samples []DispatchHistorySample
	for i := int64(0); i < 24; i++ {
		samples = append(samples, DispatchHistorySample{Source: d.Source, TargetID: d.ID, ProbeID: d.ProbeID, Version: d.Version,
			RunID: d.RunID, Sequence: d.Sequence - i, Success: i == 23, Error: "timeout", Host: d.Host, ResolvedIP: d.IP, ReportedAt: d.Reported - 30*i, Port: d.Port})
	}
	return d, samples
}

func TestScopedAutomaticFaultNeedsIndependentBaseline(t *testing.T) {
	d, samples := autoSamplesFixture()
	first, isolated := autoFailureSpan(samples, d, 10000, 9000)
	if first != 9340 || !isolated {
		t.Fatal(first, isolated)
	}
	samples[7].ResolvedIP = "192.0.2.100"
	if f, ok := autoFailureSpan(samples, d, 10000, 9000); f != first || ok {
		t.Fatal("changed backend must exclude member splitting", f, ok)
	}
	samples[7].ResolvedIP = d.IP
	samples[6].Error = "dns"
	if f, ok := autoFailureSpan(samples, d, 10000, 9000); f != first || ok {
		t.Fatal("DNS failures cannot be attributed to members", f, ok)
	}
	samples[6].Error = "timeout"
	samples[8].Sequence--
	if f, _ := autoFailureSpan(samples, d, 10000, 9000); f != 0 {
		t.Fatal("incomplete history counted")
	}
	if f, _ := autoFailureSpan(samples[:20], d, 10000, 9000); f != 0 {
		t.Fatal("missing baseline counted")
	}
}

func TestScopedObservationDoesNotBridgeMissingSamplesOrRestarts(t *testing.T) {
	d, samples := autoSamplesFixture()
	d.Success = true
	d.Error = ""
	for i := range samples {
		samples[i].Success = true
		samples[i].Error = ""
	}
	old := d
	old.Sequence = samples[10].Sequence
	old.Reported = samples[10].ReportedAt
	if !autoSuccessSpan(samples, old, d) {
		t.Fatal("complete healthy span rejected")
	}
	for _, name := range []string{"failure", "gap", "run", "IP", "port", "identity", "unknown", "timestamp"} {
		log := append([]DispatchHistorySample{}, samples...)
		prior := old
		switch name {
		case "failure":
			log[4].Success = false
		case "gap":
			log[2].Sequence--
		case "run":
			prior.RunID--
		case "IP":
			log[4].ResolvedIP = "192.0.2.100"
		case "port":
			log[3].Port = 444
		case "identity":
			log[7].TargetID++
		case "unknown":
			prior.Known = false
		case "timestamp":
			log[6].ReportedAt -= 65
		}
		if autoSuccessSpan(log, prior, d) {
			t.Fatal("bridged", name)
		}
	}
	g := autoGroup{ID: 2, Address: 3, Generation: 4, Revision: 50, StationSession: 1, ScopeSession: 1}
	key := autoObservationKey(g, []routeEndpoint{d})
	g.Revision++
	if key != autoObservationKey(g, []routeEndpoint{d}) {
		t.Fatal("an unrelated member edit stopped observation")
	}
	g.ScopeSession++
	if key == autoObservationKey(g, []routeEndpoint{d}) {
		t.Fatal("resumed stale observations after pause")
	}
	g.ScopeSession--
	g.GlobalVersion++
	if key == autoObservationKey(g, []routeEndpoint{d}) {
		t.Fatal("global override changes must invalidate observation")
	}
	role, duration := promotionWindow("ordinary")
	if role != "stable" || duration != 3*86400 {
		t.Fatal(role, duration)
	}
	role, duration = promotionWindow("stable")
	if role != "whitelist" || duration != 7*86400 {
		t.Fatal(role, duration)
	}
	if role, _ = promotionWindow("review"); role != "" {
		t.Fatal("review needs human decision")
	}
}

func TestScopedAutomaticRevalidationRejectsSnapshotsAndUnsafeOptions(t *testing.T) {
	s := DBService{}
	ctx := context.Background()
	t.Setenv("FOREST_TEST_ADDRESS_PREVIEW", "1")
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "1234")
	if err := s.runScopedAutomation(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.cleanupRouteEvidence(ctx); err != nil {
		t.Fatal(err)
	}
	valid := RouteCommand{Group: 77, ExpectedGeneration: 1, ExpectedRevision: 2, Evidence: "sample", EvidenceAt: 1234}
	if s.checkAutomaticRoute(ctx, nil, valid, 1234) == nil {
		t.Fatal("snapshot allowed mutation")
	}
	t.Setenv("FOREST_ADDRESS_SNAPSHOT", "")
	for i := range []string{"shared", "bypass", "future", "old", "missing"} {
		c := valid
		switch i {
		case 0:
			c.Shared = true
		case 1:
			c.AcceptUnknown = true
		case 2:
			c.EvidenceAt++
		case 3:
			c.EvidenceAt -= 61
		case 4:
			c.Evidence = ""
		}
		if s.checkAutomaticRoute(ctx, nil, c, 1234) == nil {
			t.Fatal(i)
		}
	}
}
