//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

// applyWord is the operation, the phase, the step and the command of an apply.
const applyWord = "apply"

// AddApplyPhase makes the stored plan job id an apply job of OpenTofu, with
// direct SQL in the database of the server: it adds an apply phase, and the
// steps "apply-init" and "apply", which applies the file tfplan. The plan phase
// and its steps stay.
//
// The server starts no apply job yet. A test starts a plan job and changes it with
// this helper, as a restored database or another server could, before a runner
// claims the job.
func (e *Env) AddApplyPhase(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	e.editStoredJob(ctx, tb, id, jobEdit{
		unitID: "",
		body:   func(stored string) string { return applyJobBody(tb, stored, applyWord) },
	})
}

// AddDestroyPhase is AddApplyPhase for a job with the operation destroy.
func (e *Env) AddDestroyPhase(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	e.editStoredJob(ctx, tb, id, jobEdit{
		unitID: "",
		body:   func(stored string) string { return applyJobBody(tb, stored, "destroy") },
	})
}

// applyJobBody returns the stored body of a plan job with an apply phase, as a job of
// operation.
func applyJobBody(tb testing.TB, stored, operation string) string {
	tb.Helper()

	// UseNumber keeps each number as the body wrote it.
	dec := json.NewDecoder(strings.NewReader(stored))
	dec.UseNumber()

	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		tb.Fatalf("decode the job body: %v", err)
	}

	spec, specOK := doc["spec"].(map[string]any)
	phases, phasesOK := doc["phases"].([]any)

	if doc == nil || !specOK || !phasesOK || len(phases) != 1 {
		tb.Fatal("the job body has no spec with one phase")
	}

	steps, stepsOK := spec["steps"].([]any)
	if !stepsOK || len(steps) == 0 {
		tb.Fatal("the spec of the job body has no steps")
	}

	first, firstOK := steps[0].(map[string]any)
	plan, planOK := phases[0].(map[string]any)

	if !firstOK || !planOK {
		tb.Fatal("the job body has no step or no phase")
	}

	initStep, applyStep, applyPhase := maps.Clone(first), maps.Clone(first), maps.Clone(plan)
	initStep["name"], initStep["phase"] = "apply-init", applyWord
	applyStep["name"], applyStep["phase"], applyStep["changesResources"] = applyWord, applyWord, true
	applyStep["args"] = []any{"tofu", applyWord, "-input=false", "tfplan"}
	applyPhase["kind"], applyPhase["operation"], applyPhase["claims"] = applyWord, "", 0

	spec["operation"] = operation
	spec["steps"] = append(steps, initStep, applyStep)
	doc["phases"] = append(phases, applyPhase)

	out, err := json.Marshal(doc)
	if err != nil {
		tb.Fatalf("encode the job body: %v", err)
	}

	return string(out)
}
