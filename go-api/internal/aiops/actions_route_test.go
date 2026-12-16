package aiops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestScopedAIOpsRequiresExplicitPreviewForRouteChange(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m.ExpectBegin()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, field := range []string{"host", "port", "group_id", "show", "independent_entry"} {
		for _, active := range []bool{false, true} {
			m.ExpectQuery("SELECT enabled FROM v2_entry_routing").WillReturnRows(sqlmock.NewRows([]string{"enabled"}).AddRow(active))
			err = requireDirectNodeEdit(ctx, tx, map[string]any{field: 1})
			if (active && !errors.Is(err, errNeedsRoutePreview)) || (!active && err != nil) {
				t.Fatal(field, active, err)
			}
		}
	}
	if err = requireDirectNodeEdit(ctx, tx, map[string]any{"name": "label"}); err != nil {
		t.Fatal(err)
	}
	m.ExpectQuery("SELECT enabled FROM v2_entry_routing").WillReturnRows(sqlmock.NewRows([]string{"enabled"}).AddRow(true))
	p := json.RawMessage(`{"node_type":"vmess","node_id":7,"changes":{"show":0}}`)
	err = applyNodeUpdateAction(ctx, tx, Action{Kind: "node_update", TargetType: "vmess", TargetID: 7, Payload: p})
	if !errors.Is(err, errNeedsRoutePreview) || !strings.Contains(toolErrorContent(safeAIError(err)), "route_preview_required") {
		t.Fatalf("stale node card: %v", err)
	}
	m.ExpectRollback()
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
