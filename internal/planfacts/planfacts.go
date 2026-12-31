// Package planfacts gives the gates the counts of the stored plan of a job.
package planfacts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// readLimit is the longest time of the read of one plan, with each try. The reconcile
// reads the plans one after the other, so a blob store that does not answer holds the
// other jobs for this time.
const readLimit = time.Minute

// A short fault of a store must not end a job, so the read has readTries tries inside
// readLimit, with a pause of retryPause before the second one and twice that before
// the third one.
const (
	readTries  = 3
	retryPause = 500 * time.Millisecond
)

// ErrMissingDependency reports a New call without a required port.
var ErrMissingDependency = errors.New("planfacts: a required dependency is missing")

// ErrUnknown reports a plan whose counts the server does not know. Its text says
// which part is missing and holds no text of the plan.
var ErrUnknown = errors.New("the plan is unknown")

// Jobs reads one job.
type Jobs interface {
	// Get returns the job with the ID id, or an error that matches
	// job.ErrNotFound.
	Get(ctx context.Context, id job.ID) (job.Job, error)
}

// Parts opens the parts of a stored plan. job.ArtifactReader implements it.
type Parts interface {
	// OpenPlanPart returns the plaintext of the part k of the plan, as
	// job.ArtifactReader does.
	OpenPlanPart(ctx context.Context, ns namespace.Name, plan string, k job.OutputKind) (io.ReadCloser, error)
}

// Producer gives the group gate.GroupPlan from the readable part of the stored
// plan that the next phase of a job applies. A plan that is missing, damaged, too
// large or not completely readable gives an error, so the gates get
// plan.available false and never a count of 0 for an unknown plan.
//
// The runner of the job uploaded the readable part. The server cannot compare it
// with the plan that the runner applies, so the counts are as good as that runner.
type Producer struct {
	jobs    Jobs
	parts   Parts
	readers map[string]plansummary.PlanReader
}

var _ gate.Producer = (*Producer)(nil)

// New returns a Producer that reads the plans of the tools of readers.
func New(jobs Jobs, parts Parts, readers ...plansummary.PlanReader) (*Producer, error) {
	switch {
	case jobs == nil:
		return nil, fmt.Errorf("%w: jobs", ErrMissingDependency)
	case parts == nil:
		return nil, fmt.Errorf("%w: plan parts", ErrMissingDependency)
	case len(readers) == 0 || slices.Contains(readers, nil):
		return nil, fmt.Errorf("%w: plan readers", ErrMissingDependency)
	}

	byTool := make(map[string]plansummary.PlanReader, len(readers))
	for _, r := range readers {
		byTool[r.Tool()] = r
	}

	return &Producer{jobs: jobs, parts: parts, readers: byTool}, nil
}

// Group implements gate.Producer.
func (*Producer) Group() gate.Group { return gate.GroupPlan }

// Produce implements gate.Producer. It returns an error that matches ErrUnknown for
// a plan that no later read can make known. It tries a fault of a store again, and
// then returns an error that matches gate.ErrFactsNoAnswer.
func (p *Producer) Produce(ctx context.Context, c gate.Change, unit int, f *gate.Facts) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("facts of a plan: %w", err)
	}

	if unit < 0 || unit >= len(c.Units) || c.Ref.Kind != gate.ChangeJob {
		return fmt.Errorf("%w: the change is not a job with this unit", ErrUnknown)
	}

	limited, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()

	facts, err := p.readWithRetry(limited, c, c.Units[unit])
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("facts of the plan of job %s: %w", c.Ref.ID, ctxErr)
		}

		return fmt.Errorf("facts of the plan of job %s: %w", c.Ref.ID, err)
	}

	f.Plan = facts

	return nil
}

// readWithRetry returns the result of read. It reads again after a fault of a store,
// and gives the last fault when no try is left or the time of ctx ends.
func (p *Producer) readWithRetry(
	ctx context.Context, c gate.Change, unit identity.Object,
) (gate.PlanFacts, error) {
	for try := 1; ; try++ {
		facts, err := p.read(ctx, c, unit)
		if err == nil || errors.Is(err, ErrUnknown) {
			return facts, err
		}

		if try == readTries || !pause(ctx, time.Duration(try)*retryPause) {
			return facts, fmt.Errorf("%w: %w", gate.ErrFactsNoAnswer, err)
		}
	}
}

// pause waits for d. It reports false when ctx ends first.
func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// read returns the counts of the plan that the current phase of the job applies.
func (p *Producer) read(ctx context.Context, c gate.Change, unit identity.Object) (gate.PlanFacts, error) {
	var none gate.PlanFacts

	j, err := p.jobs.Get(ctx, job.ID(c.Ref.ID))
	if err != nil {
		return none, jobError(err)
	}

	// Defense in depth: the caller builds the change from the record of the job, and
	// the store of the plans keys each plan by its namespace. This check relies on
	// neither, so that a new caller never judges a unit by the plan of another one.
	if j.ID != job.ID(c.Ref.ID) || unit.UnitID() == "" || j.Spec.Unit.UnitID() != unit.UnitID() ||
		j.Spec.Unit.Tool() != unit.Tool() || j.Spec.Unit.Namespace() != unit.Namespace() ||
		unit.Namespace() != c.Namespace {
		return none, fmt.Errorf("%w: the job is not a job of the unit", ErrUnknown)
	}

	plan, err := readablePlan(&j)
	if err != nil {
		return none, err
	}

	reader, ok := p.readers[unit.Tool()]
	if !ok {
		return none, fmt.Errorf("%w: the server cannot read the plans of this tool", ErrUnknown)
	}

	summary, err := p.summarize(ctx, reader, c.Namespace, plan)
	if err != nil {
		return none, err
	}

	return countsOf(&summary)
}

// readablePlan returns the ID of the plan that the current phase of j applies. The
// plan has a readable part.
func readablePlan(j *job.Job) (string, error) {
	if !job.NeedsPlanDecision(j) || j.Phases[j.Current-1].Plan == nil {
		return "", fmt.Errorf("%w: the job has no stored plan before its phase", ErrUnknown)
	}

	plan := j.Phases[j.Current-1].Plan
	part := plan.Part(job.OutputPlanDisplay)

	switch {
	case !plan.RedactedAt.IsZero():
		return "", fmt.Errorf("%w: the plan was redacted or has expired", ErrUnknown)
	case part == nil:
		return "", fmt.Errorf("%w: the runner stored no readable part (%s)", ErrUnknown, job.OutputPlanDisplay)
	case part.Size > planread.MaxBytes:
		return "", fmt.Errorf("%w: the readable part is above %d bytes", ErrUnknown, planread.MaxBytes)
	default:
		return plan.ID, nil
	}
}

// summarize reads the readable part of the plan to its end. The store checks the
// hash of the part there, so the counts are those of the plan of the job.
func (p *Producer) summarize(
	ctx context.Context, reader plansummary.PlanReader, ns namespace.Name, plan string,
) (plansummary.UnitSummary, error) {
	var none plansummary.UnitSummary

	part, err := p.parts.OpenPlanPart(ctx, ns, plan, job.OutputPlanDisplay)
	if err != nil {
		return none, partError(err)
	}

	summary, err := reader.Summarize(ctx, part)
	if err = errors.Join(withoutPlanText(err), part.Close()); err != nil {
		return none, partError(err)
	}

	return summary, nil
}

// jobError returns err as an error that matches ErrUnknown when a new try gives the
// same error.
func jobError(err error) error {
	switch {
	case errors.Is(err, job.ErrNotFound):
		return fmt.Errorf("%w: the job is gone: %w", ErrUnknown, err)
	case errors.Is(err, job.ErrDamaged):
		return fmt.Errorf("%w: the stored job is damaged: %w", ErrUnknown, err)
	default:
		return fmt.Errorf("read the job: %w", err)
	}
}

// partError returns err as an error that matches ErrUnknown when the content of the
// plan is gone or damaged, or when the server cannot or may not open it, because a new
// try gives the same error.
func partError(err error) error {
	switch {
	case errors.Is(err, job.ErrNotFound), errors.Is(err, secret.ErrShredded),
		errors.Is(err, namespace.ErrNotFound):
		return fmt.Errorf("%w: its content is deleted: %w", ErrUnknown, err)
	case errors.Is(err, secret.ErrDecrypt), errors.Is(err, job.ErrDamaged),
		errors.Is(err, secret.ErrItemKeyBlobMismatch), errors.Is(err, secret.ErrInvalidItemRef):
		return fmt.Errorf("%w: its content is damaged: %w", ErrUnknown, err)
	case errors.Is(err, secret.ErrKeyNotFound), errors.Is(err, secret.ErrKeyNotConfigured),
		errors.Is(err, secret.ErrWrapperMismatch):
		return fmt.Errorf("%w: the server has no key for its content: %w", ErrUnknown, err)
	case errors.Is(err, blob.ErrOutOfScope), errors.Is(err, job.ErrInvalid):
		return fmt.Errorf("%w: the server refused to open its content: %w", ErrUnknown, err)
	default:
		return fmt.Errorf("read the content of the plan: %w", err)
	}
}

// withoutPlanText replaces a refusal of a reader with a fixed text.
//
// Defense in depth: the readers put no text of a plan in an error. This mapping
// does not rely on them, so that no text of a plan reaches a log.
func withoutPlanText(err error) error {
	switch {
	case errors.Is(err, plansummary.ErrPlanTooLarge):
		return fmt.Errorf("%w: %w", ErrUnknown, plansummary.ErrPlanTooLarge)
	case errors.Is(err, plansummary.ErrPlanFormat):
		return fmt.Errorf("%w: %w", ErrUnknown, plansummary.ErrPlanFormat)
	default:
		return err
	}
}

// countsOf returns the facts of the summary s.
//
// The facts have no count of their own for an import, a move and a forget. Each of
// them changes the state, so it counts as a change: a plan with one never reads as a
// plan with no changes. The read of a data source changes nothing and has no count.
// An action that no kind covers, or a change with no resource type, makes the whole
// plan unknown. The facts have no field for the outputs and for the drift that the
// tool found, so a plan with only those has the count 0 everywhere. The user
// documentation says so.
func countsOf(s *plansummary.UnitSummary) (gate.PlanFacts, error) {
	var none gate.PlanFacts

	out := gate.PlanFacts{Available: true, Add: 0, Change: 0, Replace: 0, Destroy: 0, ResourceTypes: nil}

	for i := range s.Changes {
		c := &s.Changes[i]

		switch c.Kind {
		case plansummary.ChangeCreate:
			out.Add++
		case plansummary.ChangeUpdate, plansummary.ChangeImport, plansummary.ChangeMove, plansummary.ChangeForget:
			out.Change++
		case plansummary.ChangeReplace:
			out.Replace++
		case plansummary.ChangeDelete:
			out.Destroy++
		case plansummary.ChangeRead:
			continue
		case plansummary.ChangeUnknown:
			return none, fmt.Errorf("%w: it holds an action that the server does not know", ErrUnknown)
		default:
			return none, fmt.Errorf("%w: it holds a kind of change that the server does not know", ErrUnknown)
		}

		// A gate that looks for a type must not miss this change.
		if c.Type == "" {
			return none, fmt.Errorf("%w: it holds a change with no resource type", ErrUnknown)
		}

		out.ResourceTypes = append(out.ResourceTypes, c.Type)
	}

	slices.Sort(out.ResourceTypes)
	out.ResourceTypes = slices.Compact(out.ResourceTypes)

	return out, nil
}
