package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errPlanAssignment reports an assignment whose plan or whose declared
// outputs the launcher refuses. Its text holds no text of the assignment.
var errPlanAssignment = errors.New("the assignment is not valid")

// planOutput is one plan output that the steps of a plan phase declare.
type planOutput struct {
	kind string
	path string
}

// planOutputsOf returns the plan outputs that the steps of the assignment
// declare, one for each kind. Two steps can declare the same file for a kind.
// The server stores the plan of a plan phase only, so another phase has none,
// and an output of it that a later phase needs is refused.
//
// Defense in depth: the server checks the outputs of each step that it stores;
// these checks stay so that an assignment from another release never makes the
// launcher read a file outside the checkout or send it under another name.
func planOutputsOf(a *protocol.Assignment) ([]planOutput, error) {
	var outputs []planOutput

	for i := range a.Steps {
		for _, o := range a.Steps[i].Outputs {
			if a.Phase != string(job.PhasePlan) {
				if o.Needed {
					return nil, fmt.Errorf("%w: a later phase needs an output of a phase that is not a plan phase",
						errPlanAssignment)
				}

				continue
			}

			added, err := addOutput(outputs, o)
			if err != nil {
				return nil, err
			}

			outputs = added
		}
	}

	return outputs, nil
}

// addOutput returns outputs with the checked output o of a plan phase.
func addOutput(outputs []planOutput, o protocol.Output) ([]planOutput, error) {
	if session.CheckPlanKind(o.Kind) != nil {
		return nil, fmt.Errorf("%w: a step declares an output that is not a plan output", errPlanAssignment)
	}

	if !stepchild.ValidPlanPath(o.Path) {
		return nil, fmt.Errorf("%w: the path of the output %s is not a path inside the checkout",
			errPlanAssignment, o.Kind)
	}

	for _, have := range outputs {
		if have.kind == o.Kind && have.path == o.Path {
			return outputs, nil
		}

		if have.kind == o.Kind {
			return nil, fmt.Errorf("%w: two steps declare different files for the output %s", errPlanAssignment, o.Kind)
		}

		// The apply phase writes each part to its own file.
		if have.path == o.Path {
			return nil, fmt.Errorf("%w: two outputs name the same file", errPlanAssignment)
		}
	}

	return append(outputs, planOutput{kind: o.Kind, path: o.Path}), nil
}

// checkPlan checks the plan of the assignment: only an apply phase has one, it
// has the part plan-apply, and no part twice. Each part has the kind of a plan
// output, a size from 0 to job.MaxPlanPart, a SHA-256 in lowercase hex, and a
// path inside the checkout that no other part has.
//
// Defense in depth: the server checks the stored plan before it sends it;
// these checks stay so that a plan that the server got wrong never starts a
// download or names a file outside the checkout.
func checkPlan(a *protocol.Assignment) error {
	if a.Plan == nil {
		return nil
	}

	if a.Phase != string(job.PhaseApply) {
		return fmt.Errorf("%w: a phase that is not an apply phase has a plan", errPlanAssignment)
	}

	kinds, paths := map[string]bool{}, map[string]bool{}

	for _, p := range a.Plan.Parts {
		if err := checkPlanPart(p); err != nil {
			return err
		}

		if kinds[p.Kind] {
			return fmt.Errorf("%w: the plan has the part %s twice", errPlanAssignment, p.Kind)
		}

		if paths[p.Path] {
			return fmt.Errorf("%w: two parts of the plan name the same file", errPlanAssignment)
		}

		kinds[p.Kind], paths[p.Path] = true, true
	}

	if !kinds[string(job.OutputPlanApply)] {
		return fmt.Errorf("%w: the plan has no part %s", errPlanAssignment, job.OutputPlanApply)
	}

	return nil
}

// checkPlanPart checks the values of one part of the plan of an assignment.
func checkPlanPart(p protocol.PlanPart) error {
	switch {
	case session.CheckPlanKind(p.Kind) != nil:
		return fmt.Errorf("%w: the plan has an unknown part", errPlanAssignment)
	case p.Size < 0 || p.Size > job.MaxPlanPart || !job.ValidHash(p.SHA256):
		return fmt.Errorf("%w: the plan part %s has no valid size or SHA-256", errPlanAssignment, p.Kind)
	case p.Path == "":
		return fmt.Errorf("%w: no step of the plan phase, or more than one, names the file of the plan part %s",
			errPlanAssignment, p.Kind)
	case !stepchild.ValidPlanPath(p.Path):
		return fmt.Errorf("%w: the path of the plan part %s is not a path inside the checkout",
			errPlanAssignment, p.Kind)
	default:
		return nil
	}
}

// runWork places the plan of an apply phase, runs the steps, and stores the
// plan of a plan phase. No step starts when the plan cannot be placed, and the
// phase does not succeed when its plan cannot be stored.
func (r *phaseRun) runWork(ctx context.Context, outputs []planOutput) protocol.Finish {
	if reason := r.placePlan(ctx); reason != "" {
		return r.planFailed(ctx, reason)
	}

	outcome := r.runSteps(ctx)
	if !outcome.Succeeded {
		return outcome
	}

	if reason := r.storePlan(ctx, outputs); reason != "" {
		return r.planFailed(ctx, reason)
	}

	return outcome
}

// planFailed records the refusal and returns the failed outcome of the phase.
func (r *phaseRun) planFailed(ctx context.Context, reason string) protocol.Finish {
	// The refusal belongs to the phase, so the record names no step.
	r.logRefusal(ctx, r.refuse(ctx, "", reason))
	r.log.WarnContext(ctx, "the plan of the phase failed", slog.String("reason", reason))

	return protocol.Finish{Succeeded: false, Message: reason}
}

// placePlan downloads each part of the plan of the assignment and writes it to
// its path in the checkout, before the first step starts. It returns the
// reason why it failed, or "".
func (r *phaseRun) placePlan(ctx context.Context) string {
	plan := r.sess.Assignment.Plan
	if plan == nil || r.stepsBegan() {
		return ""
	}

	for _, part := range plan.Parts {
		if reason := r.stopReason(); reason != "" {
			return reason
		}

		var content []byte

		err := r.retry(ctx, func() error {
			var readErr error

			content, readErr = r.sess.PlanPart(ctx, part)

			return readErr
		})
		if err != nil {
			return r.planCallFailed(ctx, "read the plan part "+part.Kind, err)
		}

		// The claim can end during the download. A launcher with no claim
		// writes nothing.
		if reason := r.stopReason(); reason != "" {
			return reason
		}

		if err = r.identity.writePlan(r.checkout, part.Path, part.SHA256, content); err != nil {
			return r.planFileFailed(ctx, "write the plan part "+part.Kind, err)
		}

		r.log.InfoContext(ctx, "wrote a plan part to the checkout", slog.String("part", part.Kind),
			slog.Int64("size", part.Size), slog.String("sha256", part.SHA256))
	}

	return ""
}

// stepsBegan reports whether a step of the phase has a stored state: the
// launcher restarted. The first step starts only after the plan is in the
// checkout, so the launcher does not write it again. It then resumes the
// steps, which ends a process that an earlier step left.
func (r *phaseRun) stepsBegan() bool {
	for i := range r.sess.Assignment.Steps {
		// A name that is not valid has no state. runStep refuses the step.
		name := r.sess.Assignment.Steps[i].Name
		if !job.ValidStepName(name) {
			continue
		}

		// A state that the launcher cannot read counts as a state: runStep
		// refuses the step.
		if _, err := r.store.Load(name); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}

	return false
}

// storePlan uploads each declared plan output of the phase, and commits the
// plan. The size and the hash of a part are those of the bytes that the
// launcher read and sent. A phase with no declared output stores no plan: the
// server accepts its end, and never dispatches an apply phase after it. It
// returns the reason why it failed, or "".
func (r *phaseRun) storePlan(ctx context.Context, outputs []planOutput) string {
	if len(outputs) == 0 {
		return ""
	}

	parts := make([]protocol.PlanPart, 0, len(outputs))

	for _, o := range outputs {
		part, reason := r.uploadOutput(ctx, o)
		if reason != "" {
			return reason
		}

		parts = append(parts, part)
	}

	// A canceled job must not get a plan that a person can approve.
	if reason := r.stopReason(); reason != "" {
		return reason
	}

	if err := r.retry(ctx, func() error { return r.sess.CommitPlan(ctx, parts) }); err != nil {
		return r.planCallFailed(ctx, "store the plan", err)
	}

	for _, p := range parts {
		r.log.InfoContext(ctx, "stored a plan part", slog.String("part", p.Kind), slog.Int64("size", p.Size),
			slog.String("sha256", p.SHA256))
	}

	return ""
}

// uploadOutput reads one declared output and stages it as a part of the plan.
// It returns the part, and the reason why it failed, or "".
func (r *phaseRun) uploadOutput(ctx context.Context, o planOutput) (protocol.PlanPart, string) {
	var part protocol.PlanPart

	if reason := r.stopReason(); reason != "" {
		return part, reason
	}

	content, err := r.identity.readPlan(r.checkout, o.path)
	if err != nil {
		return part, r.planFileFailed(ctx, "read the output "+o.kind, err)
	}

	err = r.retry(ctx, func() error {
		var putErr error

		part, putErr = r.sess.PutPlanPart(ctx, o.kind, content)

		return putErr
	})
	if err != nil {
		return part, r.planCallFailed(ctx, "store the output "+o.kind, err)
	}

	return part, ""
}

// planCallFailed returns the reason of a plan call that failed, and records a
// lost claim. what holds no text of the assignment but a checked part kind.
func (r *phaseRun) planCallFailed(ctx context.Context, what string, err error) string {
	r.log.WarnContext(ctx, "a plan call failed", slog.String("call", what), slog.Any("error", err))

	var answer *session.Error

	switch {
	case errors.Is(err, session.ErrClaimLost):
		r.markLost()

		return claimLostReason
	case errors.Is(err, session.ErrPlanStale):
		return "the launcher could not " + what + ": the plan is stale. Start the job again."
	case errors.Is(err, session.ErrPlanPart):
		return "the launcher could not " + what + ": the content does not have the size and the SHA-256 of the assignment"
	case errors.Is(err, session.ErrUnavailable):
		return "the launcher could not " + what + ": the server did not answer"
	case errors.As(err, &answer) && answer.Body.Code == protocol.ErrorCanceled:
		return canceledReason
	default:
		return "the launcher could not " + what + ": the server refused the call"
	}
}

// planFileFailed returns the reason of a plan file that the launcher could not
// read or write. The reason holds the text of a known error only: no path, and
// no other text of the step child.
func (r *phaseRun) planFileFailed(ctx context.Context, what string, err error) string {
	r.log.WarnContext(ctx, "a plan file failed", slog.String("file", what), slog.Any("error", err))

	for _, known := range []error{
		stepchild.ErrPlanPath, stepchild.ErrPlanMissing, stepchild.ErrPlanFile, stepchild.ErrPlanTooLarge,
		stepchild.ErrPlanExists, stepchild.ErrPlanContent,
	} {
		// The step child gives its error as text.
		if errors.Is(err, known) || strings.Contains(err.Error(), known.Error()) {
			return "the launcher could not " + what + ": " + known.Error()
		}
	}

	return "the launcher could not " + what + ": the file operation failed"
}

// readPlan reads the plan file path in the checkout as the user of the steps.
func (s stepIdentity) readPlan(checkout, path string) ([]byte, error) {
	content := &planBuffer{buf: bytes.Buffer{}, limit: stepchild.MaxPlanBytes}

	// With a step user, the checkout has mode 0700 and the step user owns it,
	// so the launcher cannot open it: the step child reads the file.
	if s.hasStepUser() {
		if err := s.runChild(stepchild.ReadPlanArgs(checkout, path), nil, content); err != nil {
			return nil, err
		}
	} else if err := stepchild.ReadPlanFile(checkout, path, content); err != nil {
		return nil, fmt.Errorf("read the plan file: %w", err)
	}

	return content.buf.Bytes(), nil
}

// writePlan writes content to the new plan file path in the checkout as the
// user of the steps. sum is the SHA-256 that the content must have.
func (s stepIdentity) writePlan(checkout, path, sum string, content []byte) error {
	if s.hasStepUser() {
		return s.runChild(stepchild.WritePlanArgs(checkout, path, sum), bytes.NewReader(content), nil)
	}

	if err := stepchild.WritePlanFile(checkout, path, sum, bytes.NewReader(content)); err != nil {
		return fmt.Errorf("write the plan file: %w", err)
	}

	return nil
}

// planBuffer keeps the content of a plan file in memory, up to limit bytes.
//
// Defense in depth: the step child refuses a file above the limit; this limit
// stays so that a child that lies, or a changed child, cannot fill the memory
// of the launcher.
type planBuffer struct {
	buf   bytes.Buffer
	limit int
}

// Write implements io.Writer. It keeps nothing of a write that passes the
// limit.
func (b *planBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, stepchild.ErrPlanTooLarge
	}

	// A bytes.Buffer never returns an error.
	b.buf.Write(p)

	return len(p), nil
}
