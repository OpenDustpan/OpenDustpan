package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// markPlan is the run.PlanMarker of the launcher. It knows the plan of OpenTofu only.
func markPlan(ctx context.Context, tool string, display io.Reader, texts [][]byte) ([]byte, error) {
	if tool != string(launcher.ToolOpenTofu) {
		return nil, run.ErrPlanTool
	}

	marked, err := tofuplan.MarkTexts(ctx, display, texts)

	switch {
	case errors.Is(err, plansummary.ErrPlanTooLarge):
		return nil, fmt.Errorf("%w: %w", run.ErrPlanLimit, err)
	case err != nil:
		return nil, fmt.Errorf("mark the plan of OpenTofu: %w", err)
	default:
		return marked, nil
	}
}
