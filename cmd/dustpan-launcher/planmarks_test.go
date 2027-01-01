package main

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
)

const (
	markedText = "tr0ub4dor"
	tofuPlan   = `{"format_version":"1.2","terraform_version":"1.12.12","planned_values":{},"resource_changes":[],"output_changes":` +
		`{"o":{"actions":["create"],"before":null,"after":"tr0ub4dor","after_unknown":false,` +
		`"before_sensitive":false,"after_sensitive":false}}}`
)

// TestMarkPlan proves that the launcher marks a plan of OpenTofu, and that it refuses the
// plan of another tool, a text that is no plan and a plan above the limit.
func TestMarkPlan(t *testing.T) {
	t.Parallel()

	texts := [][]byte{[]byte(markedText)}

	got, err := markPlan(t.Context(), string(launcher.ToolOpenTofu), strings.NewReader(tofuPlan), texts)
	if err != nil || !strings.Contains(string(got), `"after_sensitive":true`) {
		t.Fatalf("markPlan = %s, %v, want the mark", got, err)
	}

	for _, tool := range []string{"pulumi", "", "OpenTofu"} {
		got, err = markPlan(t.Context(), tool, strings.NewReader(tofuPlan), texts)
		if !errors.Is(err, run.ErrPlanTool) {
			t.Errorf("markPlan of the tool %q = %s, %v, want run.ErrPlanTool", tool, got, err)
		}
	}

	_, err = markPlan(t.Context(), string(launcher.ToolOpenTofu), strings.NewReader(markedText), texts)
	if err == nil || errors.Is(err, run.ErrPlanLimit) || strings.Contains(err.Error(), markedText) {
		t.Errorf("markPlan of a text = %v, want an error with no part of it", err)
	}

	long := strings.Replace(tofuPlan, `"1.12.12"`, `"`+strings.Repeat("1", int(planread.MaxBytes))+`"`, 1)

	_, err = markPlan(t.Context(), string(launcher.ToolOpenTofu), strings.NewReader(long), texts)
	if !errors.Is(err, run.ErrPlanLimit) {
		t.Errorf("markPlan above the limit = %v, want run.ErrPlanLimit", err)
	}
}

// TestThePhaseMarksThePlan proves that the launcher gives the marker to each phase.
func TestThePhaseMarksThePlan(t *testing.T) {
	t.Parallel()

	cfg := phaseConfig(new(launcher.Args), slog.New(slog.DiscardHandler), run.NewLogMask())
	if cfg.MarkPlan == nil {
		t.Fatal("the configuration of a phase has no PlanMarker")
	}
}

// TestPlanLimitIsTheLimitOfTheServer proves that the launcher names the limit of the
// reader of the server.
func TestPlanLimitIsTheLimitOfTheServer(t *testing.T) {
	t.Parallel()

	if run.MaxMarkedPlan != planread.MaxBytes {
		t.Errorf("run.MaxMarkedPlan = %d, want %d", run.MaxMarkedPlan, planread.MaxBytes)
	}
}
