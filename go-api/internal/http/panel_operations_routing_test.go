package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"forest/go-api/internal/admin"
	"forest/go-api/internal/aiops"
	"forest/go-api/internal/config"
)

type panelRouteFixture struct {
	admin.Service
	active, bounded     bool
	modeErr             error
	lookups, activateOn int
	reads, deletes      int
}

func (f *panelRouteFixture) RoutePlanActive(ctx context.Context) (bool, error) {
	f.lookups++
	_, f.bounded = ctx.Deadline()
	if f.activateOn == f.lookups {
		f.active = true
	}
	return f.active, f.modeErr
}

func (f *panelRouteFixture) ListNodeAddressGroups(context.Context, *int64) ([]admin.NodeAddressGroupRecord, error) {
	f.reads++
	return []admin.NodeAddressGroupRecord{{ID: 3, Name: "legacy"}}, nil
}

func (f *panelRouteFixture) DeleteClientEntryGroup(context.Context, int64) (bool, error) {
	f.deletes++
	return true, nil
}

func panelRouteIndex(ops []aiops.PanelOperation) map[string]aiops.PanelOperation {
	index := make(map[string]aiops.PanelOperation, len(ops))
	for _, op := range ops {
		index[op.Name] = op
	}
	return index
}

func TestPanelRoutingCatalogChangesWithModeWithoutAddingCapabilities(t *testing.T) {
	f := &panelRouteFixture{}
	p := newPanelOperations(config.Config{}, &routerState{admin: f})
	before := p.Operations()
	if !reflect.DeepEqual(before, panelOperationCatalog()) || f.lookups != 1 || !f.bounded {
		t.Fatal("legacy catalog changed or mode read was unbounded")
	}
	f.active = true
	active := panelRouteIndex(p.Operations())
	if f.lookups != 2 {
		t.Fatal("expected one mode lookup per catalog")
	}
	legacy := panelRouteIndex(before)
	hidden := []string{"entry_addresses.list", "entry_addresses.save", "entry_addresses.delete",
		"insider_rules.save", "insider_rules.delete", "client_entries.resolve", "client_entries.save",
		"client_entries.delete", "nodes.replace_host"}
	for protocol := range managedServerRouterTypes {
		for _, action := range []string{"save", "copy", "delete", "update"} {
			hidden = append(hidden, "nodes."+protocol+"."+action)
		}
	}
	for _, name := range hidden {
		if legacy[name].Name != name || active[name].Name != "" {
			t.Fatalf("bad mode filter for %s", name)
		}
	}
	if len(active) != len(legacy)-len(hidden) {
		t.Fatal("an unrelated operation changed availability")
	}
	for name, op := range active {
		original := legacy[name]
		if !op.Mutating {
			op.Description = original.Description
		}
		if !reflect.DeepEqual(op, original) || !op.AdminOnly {
			t.Fatalf("permission, schema, path, or write changed for %s", name)
		}
	}
	for name, text := range map[string]string{
		"nodes.list": "节点默认地址", "insider_rules.list": "全部可用节点",
		"client_entries.list": "历史来源已停用", "entry_monitors.list": "实际响应",
		"entry_checks.history": "仅供核对历史探测", "entry_checks.results": "当前成员归属",
		"entry_checks.continuous_history": "实际下发",
	} {
		if !strings.Contains(active[name].Description, text) {
			t.Fatalf("missing current read guidance for %s", name)
		}
	}
	// Caller changes to one returned schema must not survive a refresh.
	active["nodes.list"].Parameters[0] = '!'
	f.active = false
	if !reflect.DeepEqual(before, p.Operations()) {
		t.Fatal("switching back failed to restore the exact legacy catalog")
	}
}

func TestPanelRoutingRejectsStaleProposalsAndExecutionBeforeReadingOldRows(t *testing.T) {
	f := &panelRouteFixture{}
	p := newPanelOperations(config.Config{}, &routerState{admin: f})
	actor := aiops.PanelOperationActor{ID: 1, IsAdmin: true}
	ctx := context.Background()
	if err := p.Validate(ctx, actor, "client_entries.delete", json.RawMessage(`{"id":3}`)); err != nil {
		t.Fatal(err)
	}
	f.active = true
	for _, name := range []string{"entry_addresses.list", "entry_addresses.save", "client_entries.resolve",
		"client_entries.delete", "nodes.v2node.update", "insider_rules.save", "nodes.replace_host"} {
		params := json.RawMessage(`{"id":3}`)
		if err := p.Validate(ctx, actor, name, params); !errors.Is(err, aiops.ErrConflict) {
			t.Fatalf("stale proposal %s: %v", name, err)
		}
		if _, err := p.Execute(ctx, actor, name, params); !errors.Is(err, aiops.ErrConflict) {
			t.Fatalf("stale execution %s: %v", name, err)
		}
	}
	if f.reads != 0 || f.deletes != 0 {
		t.Fatal("a rejected action reached a legacy service")
	}
	f.active = false
	raw, err := p.Execute(ctx, actor, "entry_addresses.list", json.RawMessage(`{}`))
	if err != nil || f.reads != 1 || !strings.Contains(string(raw), "legacy") {
		t.Fatalf("legacy read failed after rollback: %v", err)
	}
}

func TestPanelRoutingRechecksModeJustBeforeDispatch(t *testing.T) {
	f := &panelRouteFixture{activateOn: 2}
	p := newPanelOperations(config.Config{}, &routerState{admin: f})
	actor := aiops.PanelOperationActor{ID: 1, IsAdmin: true}
	_, err := p.Execute(context.Background(), actor, "client_entries.delete", json.RawMessage(`{"id":3}`))
	if !errors.Is(err, aiops.ErrConflict) || f.lookups != 2 || f.deletes != 0 {
		t.Fatalf("mode changed between validation and dispatch: %v, lookups %d, deletes %d", err, f.lookups, f.deletes)
	}
}

func TestPanelRoutingUnknownModeDoesNotOfferLegacyFallback(t *testing.T) {
	f := &panelRouteFixture{modeErr: errors.New("private mode error")}
	p := newPanelOperations(config.Config{}, &routerState{admin: f})
	ctx := context.Background()
	if err := p.Validate(ctx, aiops.PanelOperationActor{ID: 8}, "entry_addresses.list", nil); !errors.Is(err, aiops.ErrForbidden) || f.lookups != 0 {
		t.Fatal("permission checks must precede route lookup")
	}
	ops := panelRouteIndex(p.Operations())
	if ops["entry_addresses.list"].Name != "" || ops["nodes.vless.save"].Name != "" || ops["client_entries.resolve"].Name != "" ||
		ops["dns.records"].Name == "" || !strings.Contains(ops["entry_monitors.list"].Description, "暂时无法确认") {
		t.Fatal("old operations exposed, misleading description, or unrelated read suppressed")
	}
	actor := aiops.PanelOperationActor{ID: 1, IsAdmin: true}
	if _, err := p.Execute(ctx, actor, "entry_addresses.list", nil); err != aiops.ErrUnavailable || f.reads != 0 {
		t.Fatalf("mode error was ignored or exposed: %v", err)
	}
	if err := p.Validate(ctx, actor, "nodes.list", nil); err != nil {
		t.Fatalf("unrelated read should still validate: %v", err)
	}
}
