package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// KindReap is the kind of the durable operation that sweeps expired reveals
// and ends orphan runs. The schedule of ReapSchedule starts one on one
// instance at each interval.
const KindReap durable.Kind = "agent.reap"

// ReapKindVersion is the version of KindReap that this binary starts.
const ReapKindVersion = 1

// StepReap is the one step of a reap operation.
const StepReap = "reap"

// ReapInterval is the interval of the reap schedule. A run whose turn
// operation failed for good holds its place in the limits of active runs for
// about this long at most, and a reveal stays about this long at most after
// its ExpiresAt.
const ReapInterval = time.Minute

// ReapSchedule returns the schedule of the reap operation, for the
// durable scheduler.
func ReapSchedule() durable.ScheduleSpec {
	return durable.ScheduleSpec{
		Name:     string(KindReap),
		Kind:     KindReap,
		Version:  ReapKindVersion,
		Interval: ReapInterval,
		Input:    []byte("{}"),
	}
}

// ReapResult is what one reap did, the result of its step.
type ReapResult struct {
	Swept  int `json:"swept"`
	Reaped int `json:"reaped"`
}

// refusalCauseKey is the key of the change that gives the cause of a refused
// check in its audit entry.
const refusalCauseKey = "cause"

// ReapConfig holds the dependencies of Reap. Every field is required.
type ReapConfig struct {
	// Principal is the principal that the reap acts as: the principal of the
	// purpose agent-reaper.
	Principal identity.Principal
	// Authorizer decides the two checks of the reap from stored grants.
	Authorizer Authorizer
	// Audit appends the entry of each refused check.
	Audit RefusalAuditor
	// Runs is the port of the runs.
	Runs RunStore
	// Now returns the current time.
	Now func() time.Time
}

// validate returns ErrMissingDependency for a missing field.
func (c ReapConfig) validate() error {
	switch {
	case c.Principal.Subject == "":
		return fmt.Errorf("%w: reap principal", ErrMissingDependency)
	case c.Authorizer == nil:
		return fmt.Errorf("%w: reap authorizer", ErrMissingDependency)
	case c.Audit == nil:
		return fmt.Errorf("%w: reap audit", ErrMissingDependency)
	case c.Runs == nil:
		return fmt.Errorf("%w: reap runs", ErrMissingDependency)
	case c.Now == nil:
		return fmt.Errorf("%w: reap clock", ErrMissingDependency)
	}

	return nil
}

// Reap sweeps the sealed reveals that expired, then ends each orphan run:
// a run whose turn operation the durable runner failed or canceled with no
// step that ended the run. It reaps at most MaxRunList runs in one call; the
// next call takes the rest. A run that another instance ended or that went
// on between Orphans and Reap is not an error.
//
// The reap acts as cfg.Principal and makes two checks that stand alone. The
// sweep needs identity.ActionServerSweepAgentReveals on the installation. The
// end of each orphan run needs identity.ActionNamespaceManageAgentRuns on the
// namespace of the run. A refused check changes nothing for what it guards,
// appends one entry with the outcome denied that names the principal (for the
// runs, one entry for each namespace in one call), and makes Reap return an
// error that wraps identity.ErrDenied after the other check ran. The refusal
// of one check never lets the other check pass.
func Reap(ctx context.Context, cfg ReapConfig) (ReapResult, error) {
	var res ReapResult

	if err := cfg.validate(); err != nil {
		return res, err
	}

	// A refusal of a check, or an authorizer that cannot decide, does not stop
	// the other check. Only a failure of the run store stops the call.
	refused := cfg.sweep(ctx, &res)

	orphans, err := cfg.Runs.Orphans(ctx, MaxRunList)
	if err != nil {
		return res, errors.Join(append(refused, fmt.Errorf("list orphan runs: %w", err))...)
	}

	runRefused, err := cfg.reapOrphans(ctx, orphans, &res)
	refused = append(refused, runRefused...)

	if err != nil {
		return res, errors.Join(append(refused, err)...)
	}

	return res, errors.Join(refused...)
}

// sweep checks the sweep of reveals and runs it. A refusal returns its error
// in the list, and the sweep does not run. A failed sweep returns its error in
// the list too: the end of the runs still runs.
func (c ReapConfig) sweep(ctx context.Context, res *ReapResult) []error {
	err := c.check(ctx, identity.ActionServerSweepAgentReveals, identity.ServerObject(), "", "sweep of expired reveals")
	if err != nil {
		return []error{err}
	}

	swept, err := c.Runs.SweepReveals(ctx)
	if err != nil {
		return []error{fmt.Errorf("sweep expired reveals: %w", err)}
	}

	res.Swept = swept

	return nil
}

// reapOrphans ends each orphan run whose namespace the principal may manage.
// A namespace that refused once refuses each of its runs in this call, so the
// call asks the authorizer and writes the entry once for each namespace. It
// returns the refusals, and the error of the run store that stopped the call.
func (c ReapConfig) reapOrphans(ctx context.Context, orphans []Run, res *ReapResult) ([]error, error) {
	var refused []error

	allowed := map[namespace.Name]bool{}

	for i := range orphans {
		ok, known := allowed[orphans[i].Namespace]
		if !known {
			denied := c.authorizeRun(ctx, &orphans[i])
			ok = denied == nil
			allowed[orphans[i].Namespace] = ok

			if !ok {
				refused = append(refused, denied)
			}
		}

		if !ok {
			continue
		}

		_, err := c.Runs.Reap(ctx, orphans[i].ID)

		switch {
		case err == nil:
			res.Reaped++
		case errors.Is(err, ErrFinished), errors.Is(err, ErrTurnActive), errors.Is(err, ErrNotFound):
		default:
			return refused, fmt.Errorf("reap run %s: %w", orphans[i].ID, err)
		}
	}

	return refused, nil
}

// authorizeRun checks the end of the orphan run on the namespace of the run.
// It returns nil when the check passes.
func (c ReapConfig) authorizeRun(ctx context.Context, run *Run) error {
	return c.check(ctx, identity.ActionNamespaceManageAgentRuns, identity.NamespaceObject(run.Namespace),
		string(run.ID), "end of orphan runs")
}

// check asks the authorizer for action on obj. For a denial or an answer that
// the authorizer cannot give, it appends the denied entry and returns an error
// that wraps the answer. runID names the run that the check guards, or is
// empty.
func (c ReapConfig) check(
	ctx context.Context, action identity.Action, obj identity.Object, runID, what string,
) error {
	err := c.Authorizer.Authorize(ctx, c.Principal, action, obj)
	if err == nil {
		return nil
	}

	cause := "the principal may not do the " + what
	if !errors.Is(err, identity.ErrDenied) {
		cause = "the authorizer cannot decide the " + what
	}

	e := connectEntry(c.Now().UTC().Truncate(time.Millisecond), c.Principal.Subject, audit.ServerScope,
		action, obj.String())
	e.Channel = audit.ChannelFrom(ctx)
	e.PrincipalKind = audit.PrincipalKindService
	e.Outcome = audit.OutcomeDenied
	e.Changes = []audit.Change{{Key: refusalCauseKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	if runID != "" {
		e.Changes = append(e.Changes, audit.Change{Key: "run", Old: nil, New: runID, Layer: "", TakesEffect: ""})
	}

	refusal := fmt.Errorf("agent reap: %s: %w", what, err)

	if _, appendErr := c.Audit.AppendServer(ctx, e); appendErr != nil {
		return errors.Join(refusal, fmt.Errorf("append the audit entry of a refused reap: %w", appendErr))
	}

	return refusal
}

// ReapKind returns the durable kind of the reap operation, for
// durable.RunnerConfig.Kinds.
func ReapKind(cfg ReapConfig) durable.KindSpec {
	return durable.KindSpec{
		Kind:       KindReap,
		Version:    ReapKindVersion,
		MinVersion: ReapKindVersion,
		Steps: []durable.Step{{Name: StepReap, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
			res, err := Reap(ctx, cfg)
			if err != nil {
				return nil, err
			}

			out, err := json.Marshal(res)
			if err != nil {
				return nil, fmt.Errorf("encode the reap result: %w", err)
			}

			return out, nil
		}}},
		EndStuck: nil,
	}
}
