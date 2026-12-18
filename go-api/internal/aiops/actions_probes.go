package aiops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"forest/go-api/internal/admin"
)

type probePlan struct {
	Selection admin.AIProbeSelection `json:"selection"`
	Targets   []admin.AIProbeTarget  `json:"targets,omitempty"`
}

type probePlanner interface {
	CaptureAIProbePlan(context.Context, *sql.Tx, admin.AIProbeSelection) ([]admin.AIProbeTarget, error)
	QueueAIProbePlan(context.Context, *sql.Tx, admin.AIProbeSelection, []admin.AIProbeTarget) (int64, error)
}

func probePlanError(err error) error {
	switch {
	case errors.Is(err, admin.ErrProbePlanChanged):
		return ErrConflict
	case errors.Is(err, admin.ErrDNSProbeInvalidRequest):
		return ErrValidation
	default:
		return err
	}
}

func probePrimary(sel admin.AIProbeSelection) (string, int64) {
	if len(sel.MonitorIDs) > 0 {
		return "entry_monitor", sel.MonitorIDs[0]
	}
	if len(sel.PoolIDs) > 0 {
		return "dispatch_pool", sel.PoolIDs[0]
	}
	return "", 0
}

func (s *Service) captureProbeAction(ctx context.Context, tx *sql.Tx, spec actionSpec) (json.RawMessage, string, string, error) {
	var plan probePlan
	if json.Unmarshal(spec.Payload, &plan) != nil || !plan.Selection.Valid() {
		return nil, "", "", ErrValidation
	}
	if typ, id := probePrimary(plan.Selection); typ != spec.TargetType || id != spec.TargetID {
		return nil, "", "", ErrValidation
	}
	if err := s.requireAdminTx(ctx, tx, spec.ActorID); err != nil {
		return nil, "", "", err
	}
	if err := panelAdminSession(ctx, tx, spec.SessionID, true); err != nil {
		return nil, "", "", err
	}
	panel, ok := s.panel.(probePlanner)
	if !ok {
		return nil, "", "", ErrUnavailable
	}
	targets, err := panel.CaptureAIProbePlan(ctx, tx, plan.Selection)
	if err != nil {
		return nil, "", "", probePlanError(err)
	}
	plan.Targets = targets
	raw, err := json.Marshal(plan)
	if err != nil || len(raw) > 32768 {
		return nil, "", "", ErrValidation
	}
	n := 0
	for _, t := range targets {
		n += len(t.Probes)
	}
	return raw, hashOperation(string(raw)), fmt.Sprintf("单次复测 · %d 个目标 · %d 份结果", len(targets), n), nil
}

func (s *Service) applyProbeAction(ctx context.Context, tx *sql.Tx, a Action) (string, error) {
	if err := s.requireAdminTx(ctx, tx, a.ApprovedBy); err != nil {
		return "", err
	}
	var plan probePlan
	if json.Unmarshal(a.Payload, &plan) != nil || !plan.Selection.Valid() || len(plan.Targets) == 0 {
		return "", ErrValidation
	}
	panel, ok := s.panel.(probePlanner)
	if !ok {
		return "", ErrUnavailable
	}
	id, err := panel.QueueAIProbePlan(ctx, tx, plan.Selection, plan.Targets)
	if err != nil {
		return "", probePlanError(err)
	}
	return fmt.Sprintf("单次复测已入队，run_id=%d。用 entry_probe_result 查询探针结果。未更改持续监控或订阅。", id), nil
}
