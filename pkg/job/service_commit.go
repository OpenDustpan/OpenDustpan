package job

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/source"
)

// resolveTimeout bounds the calls to the Git host of one start.
const resolveTimeout = 10 * time.Second

// startCode is what a start does for the code of its job.
type startCode struct {
	// replay is the job that the idempotency key names already. It counts only
	// when replayed is true: the start then makes no job.
	replay   Job
	replayed bool
	// fetch is the filter of the source snapshot of the job, or nil for a job
	// with no snapshot.
	fetch *source.Filter
	// changes are the changes of the audit entry of the start.
	changes []audit.Change
}

// fixCommit sets the commit of the location of spec, and returns the job of a
// retry instead when the key of req names one. A ref of a connection resolves
// through the connection. The caller authorized the start and the policy allows
// it, so nobody else learns from the answer which refs exist. fixCommit runs
// before the transaction of the job, and never in it.
func (s *service) fixCommit(
	ctx context.Context, a Actor, kind SourceKind, req *StartRequest, spec *Spec,
) (startCode, error) {
	none := startCode{replay: Job{}, replayed: false, fetch: nil, changes: nil}
	loc := &spec.Location

	// The planner does not decide how the commit was found: clear its value.
	spec.revisionSource = RevisionNone
	if loc.Revision != "" {
		spec.revisionSource = RevisionRequest
	}

	if s.source == nil || loc.Connection == "" {
		return none, nil
	}

	if loc.Revision != "" && !fullCommit(loc.Revision) {
		return none, fmt.Errorf("%w: the revision of a location with a connection must be a full commit ID of %d "+
			"or %d lowercase hex digits", ErrInvalid, sha1Length, sha256Length)
	}

	if loc.Revision == "" {
		first, found, err := s.replayOf(ctx, a, kind, req, spec)
		if err != nil || found {
			return startCode{replay: first, replayed: found, fetch: nil, changes: nil}, err
		}
	}

	out := none
	if err := s.setFetch(ctx, spec, &out); err != nil {
		return none, err
	}

	if loc.Revision == "" {
		if err := s.resolveRef(ctx, a, req, spec); err != nil {
			return none, err
		}
	}

	out.changes = codeChanges(spec, out.fetch != nil)

	return out, nil
}

// replayOf returns the job that the idempotency key of req names, and false
// when it names none. The ref can have another commit now, so a retry must find its job before the
// server asks the Git host. The unit and the hash of the whole request decide,
// as in the store: another request with the key is ErrKeyConflict. The store
// looks the key up again in the transaction of the job, for two starts at once.
func (s *service) replayOf(
	ctx context.Context, a Actor, kind SourceKind, req *StartRequest, spec *Spec,
) (Job, bool, error) {
	if req.IdempotencyKey == "" {
		return Job{}, false, nil
	}

	first, found, err := s.source.Store.JobOfKey(ctx, spec.Unit.Namespace(),
		scopedKey(a.Principal.Subject, req.IdempotencyKey))
	if err != nil {
		return Job{}, false, fmt.Errorf("find the job of the idempotency key: %w", err)
	}

	if !found {
		return Job{}, false, nil
	}

	if first.Spec.Unit.UnitID() != spec.Unit.UnitID() || first.RequestHash != requestHash(kind, req) {
		return Job{}, false, ErrKeyConflict
	}

	return first, true, nil
}

// setFetch sets the source filter of the snapshot of the job in out. A job gets
// no snapshot when the server fetches no code, and when it does not run on a
// runner: only a runner takes its code from the server.
func (s *service) setFetch(ctx context.Context, spec *Spec, out *startCode) error {
	if s.source.Filters == nil || spec.Executor != ExecutorRunner {
		return nil
	}

	ns := spec.Unit.Namespace()

	f, err := s.source.Filters.Filter(ctx, ns)
	if err != nil {
		return &SourceFilterError{Namespace: ns, Err: err}
	}

	out.fetch = &f

	return nil
}

// resolveRef sets the commit of the ref of spec.
func (s *service) resolveRef(ctx context.Context, a Actor, req *StartRequest, spec *Spec) error {
	action, err := startActionFor(spec.Executor, spec.Operation, spec.Purpose)
	if err != nil {
		return err
	}

	loc := spec.Location
	missing := &RefNotFoundError{Repository: loc.Repository, Ref: loc.Ref}

	callCtx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()

	c, err := s.source.Commits.Resolve(callCtx, s.refusedEntry(a, req, action, spec.Unit), spec.Unit.Namespace(), loc)
	if err != nil {
		return resolveError(ctx, callCtx, err, missing)
	}

	// Defense in depth: the adapter of the Git host checks the ID too. This
	// check stays so that no answer of a Git host puts another text in the job,
	// in the address of a fetch or in an audit entry.
	if !fullCommit(c.ID) {
		return &SourceUnavailableError{After: 0}
	}

	// A Git host can read a commit ID as a ref. Such a request names a commit,
	// so its commit never counts as the commit of a ref.
	if !c.Branch && namesCommit(loc.Ref, c.ID) {
		return missing
	}

	// The filter protects a branch by its name. When no branch has the name, the
	// ref is a tag or another ref, and its commit did not pass the protection.
	// The policy decision already read the flag, so the start stops.
	if !c.Branch && spec.RefProtected {
		return missing
	}

	from := RevisionRef
	if c.Branch {
		from = RevisionBranch
	}

	spec.Location.Revision, spec.revisionSource = c.ID, from

	return nil
}

// resolveError returns the error of a start for the error err of the resolver.
// Each text is fixed, so no text of a Git host reaches a caller, a log or an
// audit entry.
func resolveError(ctx, callCtx context.Context, err error, missing *RefNotFoundError) error {
	if ctx.Err() != nil {
		return fmt.Errorf("resolve the ref of the code location: %w", ctx.Err())
	}

	switch {
	case errors.Is(err, identity.ErrDenied):
		return fmt.Errorf("%w: the connection cannot be used", identity.ErrDenied)
	case errors.Is(err, ErrRefNotFound):
		return missing
	case errors.Is(err, ErrSourceUnavailable), callCtx.Err() != nil:
		out := &SourceUnavailableError{After: 0}
		if u, ok := errors.AsType[*SourceUnavailableError](err); ok {
			out.After = max(u.After, 0)
		}

		return out
	default:
		return fmt.Errorf("resolve the ref of the code location: %w", err)
	}
}

// codeChanges returns the changes of the audit entry of a start that say which
// commit the job has, how the server found it, and whether the server gets the
// code of the commit.
func codeChanges(spec *Spec, fetched bool) []audit.Change {
	snapshot := "none: the server does not fetch the code of this job"
	if fetched {
		snapshot = "linked"
	}

	return []audit.Change{
		{Key: "commit", Old: nil, New: spec.Location.Revision, Layer: "", TakesEffect: ""},
		{Key: "commit-source", Old: nil, New: string(spec.revisionSource), Layer: "", TakesEffect: ""},
		{Key: "source-snapshot", Old: nil, New: snapshot, Layer: "", TakesEffect: ""},
	}
}

// startWrite is how persist writes a start.
type startWrite struct {
	fence namespace.Fence
	// check authorizes the write again, directly before it.
	check func() error
	// fetch is the filter of the source snapshot, or nil for none.
	fetch *source.Filter
}

// storeStart stores j, with its source snapshot when the start needs one.
func (s *service) storeStart(
	ctx context.Context, j *Job, dispatch *durable.StartRequest, w *startWrite, e []audit.Entry,
) (Job, bool, error) {
	if w.fetch == nil {
		return s.store.Create(ctx, *j, dispatch, w.fence, e)
	}

	return s.source.Store.CreateWithSource(ctx, j, dispatch, *w.fetch, w.fence, e)
}
