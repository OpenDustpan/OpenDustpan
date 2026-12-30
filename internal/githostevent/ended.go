package githostevent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// KindReviewEnded is the durable kind of the operation that acts on the end of a
	// review request: a person merged or closed it.
	KindReviewEnded durable.Kind = "git-host.review-ended"
	// ReviewEndedVersion is the version of the steps of KindReviewEnded.
	ReviewEndedVersion = 1
	// endedTimeout bounds one run of the operation.
	endedTimeout = 5 * time.Minute
)

// ErrConfig reports a dependency that is missing.
var ErrConfig = errors.New("the event operation is not configured")

// PlanReview returns the planner of the events of a review request. One event takes
// one planner, so this one chooses the operation. An event that ends the review
// request starts KindReviewEnded. Each other event starts nothing.
func PlanReview() func(forge.Event, forge.Kind, string) (durable.StartRequest, bool, error) {
	ended := PlanHint(KindReviewEnded, ReviewEndedVersion)

	return func(ev forge.Event, host forge.Kind, apiAddress string) (durable.StartRequest, bool, error) {
		if !ev.Ended {
			var none durable.StartRequest

			return none, false, nil
		}

		return ended(ev, host, apiAddress)
	}
}

// ReviewEnd names a review request that an event says ended. It is a hint: a part
// reads the review request from the Git host before it changes a record.
type ReviewEnd struct {
	Namespace namespace.Name
	RepoID    string
	Repo      string
	ReviewID  string
	// First is true until a run of the operation failed. A part can return an error to
	// read one time more.
	First bool
}

// ReviewPart acts on the end of a review request. It returns nil for a review request
// that is not its own. It must be safe to repeat: an error of one part runs each part
// again.
type ReviewPart func(ctx context.Context, end ReviewEnd) error

// EndedStore is the part of forge.Store that the operation reads.
type EndedStore interface {
	GetRegistration(ctx context.Context, kind forge.Kind) (forge.Registration, error)
	GetAssignment(ctx context.Context, installationID string) (forge.Assignment, error)
}

// HomeNamespaces tells whether this installation is the primary one of a namespace.
type HomeNamespaces interface {
	// WritableHere returns the namespace, or namespace.ErrNotHome when another
	// installation is its primary one.
	WritableHere(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// ReviewEndedConfig holds the dependencies of ReviewEnded. Each one is required.
type ReviewEndedConfig struct {
	Store      EndedStore
	Namespaces HomeNamespaces
	Parts      []ReviewPart
	Logger     *slog.Logger
}

// ReviewEnded runs the operation KindReviewEnded.
type ReviewEnded struct{ cfg ReviewEndedConfig }

// NewReviewEnded returns the operation. It returns ErrConfig when a dependency is
// missing.
func NewReviewEnded(cfg ReviewEndedConfig) (*ReviewEnded, error) {
	if cfg.Store == nil || cfg.Namespaces == nil || cfg.Logger == nil || len(cfg.Parts) == 0 {
		return nil, fmt.Errorf("%w: a dependency of the end of a review request is missing", ErrConfig)
	}

	for _, part := range cfg.Parts {
		if part == nil {
			return nil, fmt.Errorf("%w: a part of the end of a review request is nil", ErrConfig)
		}
	}

	return &ReviewEnded{cfg: cfg}, nil
}

// Kind returns the durable kind of the operation.
func (r *ReviewEnded) Kind() durable.KindSpec {
	return durable.KindSpec{
		Kind: KindReviewEnded, Version: ReviewEndedVersion, MinVersion: ReviewEndedVersion,
		EndStuck: nil,
		Steps: []durable.Step{
			{Name: "act", Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
				hint, err := ParseHint(sc.Operation.Input)
				if err != nil {
					return nil, durable.Permanent(err)
				}

				return nil, r.run(ctx, &hint, sc.Operation.Failures == 0)
			}},
		},
	}
}

// run reads the installation map again, because it can differ from the one of the
// delivery, and then runs each part. An event that this server does not act on ends
// with success and a log line that says why.
func (r *ReviewEnded) run(ctx context.Context, hint *Hint, first bool) error {
	ctx, cancel := context.WithTimeout(ctx, endedTimeout)
	defer cancel()

	ns, why, err := r.namespaceOf(ctx, hint)
	if err != nil {
		return err
	}

	if why != "" {
		r.cfg.Logger.InfoContext(ctx, "the end of a review request changes nothing", slog.String("reason", why),
			slog.String("installation", hint.InstallationID), slog.String("review_request", hint.ReviewID))

		return nil
	}

	end := ReviewEnd{Namespace: ns, RepoID: hint.RepoID, Repo: hint.Repo, ReviewID: hint.ReviewID, First: first}

	var errs []error

	for _, part := range r.cfg.Parts {
		errs = append(errs, part(ctx, end))
	}

	if err = errors.Join(errs...); err != nil {
		return fmt.Errorf("act on the end of a review request: %w", err)
	}

	return nil
}

// namespaceOf returns the namespace that owns the installation of the hint now, or the
// reason why this server does not act on the event.
func (r *ReviewEnded) namespaceOf(ctx context.Context, hint *Hint) (namespace.Name, string, error) {
	reg, err := r.cfg.Store.GetRegistration(ctx, hint.Forge)

	switch {
	case errors.Is(err, forge.ErrNoRegistration):
		return "", "the Git host has no registration now", nil
	case err != nil:
		return "", "", fmt.Errorf("read the registration of an event: %w", err)
	case reg.BaseURL != hint.APIAddress:
		// The IDs of an event are unique on one Git host only.
		return "", "the registration names a different Git host now", nil
	}

	owner, err := r.cfg.Store.GetAssignment(ctx, hint.InstallationID)

	switch {
	case errors.Is(err, forge.ErrAssignmentNotFound):
		return "", "no namespace owns the installation now", nil
	case err != nil:
		return "", "", fmt.Errorf("read the installation of an event: %w", err)
	}

	_, err = r.cfg.Namespaces.WritableHere(ctx, owner.Namespace)

	switch {
	case errors.Is(err, namespace.ErrNotHome), errors.Is(err, namespace.ErrNotFound):
		return "", "this installation is not the primary one of the namespace", nil
	case err != nil:
		return "", "", fmt.Errorf("read the namespace of an event: %w", err)
	}

	return owner.Namespace, "", nil
}
