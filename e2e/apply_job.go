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

// ChangeToApplyPhase makes the one plan phase of the stored job id an apply
// phase, with its steps, with direct SQL in the database of the server. It keeps
// the operation of an already claimed phase so the maintenance test can model
// an apply in progress from an earlier server.
func (e *Env) ChangeToApplyPhase(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	e.editStoredJob(ctx, tb, id, jobEdit{
		unitID: "",
		body: func(stored string) string {
			doc := decodeJobBody(tb, applyJobBody(tb, stored, applyWord))

			spec, specOK := doc["spec"].(map[string]any)
			phases, phasesOK := doc["phases"].([]any)

			if !specOK || !phasesOK {
				tb.Fatal("the job body has no spec or no phases")
			}

			steps, stepsOK := spec["steps"].([]any)
			if !stepsOK || len(phases) != 2 {
				tb.Fatal("the job body has no steps, or not two phases")
			}

			// The apply phase takes the place of the plan phase and keeps the
			// operation that the runner claims.
			plan, planOK := phases[0].(map[string]any)
			if !planOK {
				tb.Fatal("the job body has no plan phase")
			}

			plan["kind"] = applyWord
			doc["phases"] = phases[:1]
			spec["steps"] = steps[len(steps)-2:]

			return encodeJobBody(tb, doc)
		},
	})
}

// KeepApplyClaim makes the claim of the job id accepted again, with direct SQL
// in the database of the server. The claim sweep can end the claim of a job
// between the plan phase and the apply phase, and no route registers a claim for
// the apply phase yet. A runner must hold the apply phase already.
func (e *Env) KeepApplyClaim(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	var err error

	switch e.store {
	case StoreSQLite:
		_, err = e.openSQLite(tb).ExecContext(ctx,
			`UPDATE workspace_claims SET state = 'accepted', ended_at_ms = 0 WHERE job_id = ?`, id)
	case StorePostgres:
		_, err = e.openPostgres(ctx, tb).Exec(ctx,
			`UPDATE workspace_claims SET state = 'accepted', ended_at_ms = 0 WHERE job_id = $1`, id)
	default:
		tb.Fatalf("unknown store: %s", e.store)
	}

	if err != nil {
		tb.Fatalf("keep the claim of job %s: %v", id, err)
	}
}

// MakeApplyClaimWhole makes the accepted apply claim of job id the claim of the
// whole workspace, as a runner that claims an apply phase gets from the server.
// The test registers the claim before the apply phase starts through the runner
// claim route, so the claim names explicit addresses until this call.
func (e *Env) MakeApplyClaimWhole(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	var err error

	switch e.store {
	case StoreSQLite:
		_, err = e.openSQLite(tb).ExecContext(ctx,
			`UPDATE workspace_claims SET strict_case = 'whole-workspace', addresses = '[]' WHERE job_id = ?`, id)
	case StorePostgres:
		_, err = e.openPostgres(ctx, tb).Exec(ctx,
			`UPDATE workspace_claims SET strict_case = 'whole-workspace', addresses = '[]' WHERE job_id = $1`, id)
	default:
		tb.Fatalf("unknown store: %s", e.store)
	}

	if err != nil {
		tb.Fatalf("make the apply claim of job %s whole: %v", id, err)
	}
}

// applyJobBody returns the stored body of a plan job with an apply phase, as a job of
// operation.
func applyJobBody(tb testing.TB, stored, operation string) string {
	tb.Helper()

	doc := decodeJobBody(tb, stored)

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

	return encodeJobBody(tb, doc)
}

// decodeJobBody decodes the stored body of a job.
func decodeJobBody(tb testing.TB, stored string) map[string]any {
	tb.Helper()

	// UseNumber keeps each number as the body wrote it.
	dec := json.NewDecoder(strings.NewReader(stored))
	dec.UseNumber()

	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		tb.Fatalf("decode the job body: %v", err)
	}

	return doc
}

// encodeJobBody encodes the body of a job for the store.
func encodeJobBody(tb testing.TB, doc map[string]any) string {
	tb.Helper()

	out, err := json.Marshal(doc)
	if err != nil {
		tb.Fatalf("encode the job body: %v", err)
	}

	return string(out)
}
