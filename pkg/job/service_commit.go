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

// commitFunc is the type of ServiceConfig.ResolveCommit.
type commitFunc = func(ctx context.Context, e audit.Entry, ns namespace.Name, loc Location) (
	id string, branch bool, err error)

// filterFunc is the type of ServiceConfig.SourceFilter.
type filterFunc = func(ctx context.Context, ns namespace.Name) (source.Filter, error)

// limitFunc is the type of ServiceConfig.SourceLimit.
type limitFunc = func(principal string, ns namespace.Name, now time.Time) (giveBack func(), err error)

// startCode is what a start does for the code of its job.
type startCode struct {
	// replay is the job that the idempotency key names already. It counts only
	// when replayed is true: the start then makes no job.
	replay   Job
	replayed bool
	// fetch is the filter of the source snapshot of the job, or nil for a job
	// with no snapshot.
	fetch *source.Filter
	// giveBack takes the start out of the count of the starts that made no job. The
	// start calls it only for a new job: a start that gets the job of its key from
	// the store asked the Git host and made none. It is nil for a start that asked
	// no Git host.
	giveBack func()
	// changes are the changes of the audit entry of the start.
	changes []audit.Change
}

// codedStart is a start that every rule allows, before its commit is fixed.
type codedStart struct {
	decided

	fence         namespace.Fence
	policyVersion string
}

// startCoded fixes the commit of the start c and stores its job, or returns the
// job of a retry.
func (s *service) startCoded(ctx context.Context, a Actor, origin startOrigin, c *codedStart) (Job, bool, error) {
	code, err := s.fixCommit(ctx, a, c, origin.follows)
	if err != nil {
		return Job{}, false, err
	}

	if code.replayed {
		// A retry writes nothing, so no other check follows. The job of the key can
		// need other actions than the spec that the planner made now.
		err = s.checkStartWrite(ctx, a, c.req, &code.replay, origin)
		if err != nil {
			return Job{}, false, err
		}

		return code.replay, false, nil
	}

	j := s.newJob(a, &c.decided)

	e, err := s.entry(a, c.req, &j, c.policyVersion)
	if err != nil {
		return Job{}, false, err
	}

	e.Changes = append(e.Changes, code.changes...)

	stored, isNew, err := s.persist(ctx, &j, &startWrite{
		fence: c.fence, check: func() error { return s.checkStartWrite(ctx, a, c.req, &j, origin) }, fetch: code.fetch,
	}, e)
	if isNew && code.giveBack != nil {
		code.giveBack()
	}

	return stored, isNew, err
}

// fixCommit sets the commit of the location of the start c, and returns the job of a
// retry instead when the key of c names one. A ref of a connection, and a
// commit that the request names, go through the connection. The caller authorized
// the start and the policy allows it, so nobody else learns from the answer which
// refs exist. fixCommit runs before the transaction of the job, and never in it.
func (s *service) fixCommit(ctx context.Context, a Actor, c *codedStart, f *followsAdmission) (startCode, error) {
	var none startCode

	req, spec := c.req, &c.spec
	loc := &spec.Location

	fixRevisionSource(req, spec)

	err := checkPlannedCommit(req, loc)
	if err != nil {
		return none, err
	}

	err = checkCommitHasConnection(spec)
	if err != nil {
		return none, err
	}

	if s.commitOf == nil || loc.Connection == "" {
		return none, nil
	}

	first, found, err := s.replayOf(ctx, a, c)
	if err != nil || found {
		return startCode{replay: first, replayed: found, fetch: nil, giveBack: nil, changes: nil}, err
	}

	// Defense in depth: the claim can end during this second lookup.
	// A miss must not let an old worker read the filter or ask the Git host.
	if deliveryErr := s.checkDelivery(ctx, f); deliveryErr != nil {
		return none, deliveryErr
	}

	out := none

	err = s.setFetch(ctx, spec, &out)
	if err != nil {
		return none, err
	}

	out.giveBack, err = s.askGitHost(ctx, a, req, spec)
	if err != nil {
		return none, err
	}

	out.changes = out.audit(spec)

	return out, nil
}

// checkCommitHasConnection refuses a job on a runner that names a commit and no
// connection. The server gives a runner the code of a commit only through a
// connection, so the launcher would start no step of the job.
func checkCommitHasConnection(spec *Spec) error {
	if spec.Executor != ExecutorRunner || spec.Location.Revision == "" || spec.Location.Connection != "" {
		return nil
	}

	return fmt.Errorf("%w: a location with a revision needs a connection, because the server gets the code of "+
		"a commit only through a connection", ErrUnsupported)
}

// askGitHost checks the commit of the request, or finds the commit of the ref. It
// counts the start first, and returns the function that gives the count back.
func (s *service) askGitHost(ctx context.Context, a Actor, req *StartRequest, spec *Spec) (func(), error) {
	// The planner chose the commit, and the job depends on exactly that one.
	if spec.revisionSource == RevisionServer {
		return func() {}, nil
	}

	giveBack, err := s.sourceLimit(a.Principal.Subject, spec.Unit.Namespace(), s.now())
	if err != nil {
		return nil, err
	}

	if spec.revisionSource == RevisionRequest {
		return giveBack, s.checkNamedCommit(ctx, a, req, spec)
	}

	return giveBack, s.resolveRef(ctx, a, req, spec)
}

// checkPlannedCommit checks the form of a commit that the planned location loc has,
// and, for a location of a connection, that it is the commit that the request names.
func checkPlannedCommit(req *StartRequest, loc *Location) error {
	if loc.Connection != "" && req.Location.Revision != "" && loc.Revision != req.Location.Revision {
		return errPlannedCommit
	}

	if loc.Revision != "" && !fullCommit(loc.Revision) {
		return fmt.Errorf("%w: the revision of a location must be a full commit ID of %d "+
			"or %d lowercase hex digits", ErrInvalid, sha1Length, sha256Length)
	}

	return nil
}

// fixRevisionSource sets the source of a commit that spec has before the server
// asks the Git host. Only the request decides whether the commit is the one of the
// caller: a request that names a commit never gives RevisionServer. A planner
// cannot say how the commit was found.
func fixRevisionSource(req *StartRequest, spec *Spec) {
	switch {
	case spec.Location.Revision == "":
		spec.revisionSource = RevisionNone
	case req.Location.Revision != "":
		spec.revisionSource = RevisionRequest
	default:
		spec.revisionSource = RevisionServer
	}
}

// errPlannedCommit stops a start whose planner lost the commit of the request.
var errPlannedCommit = errors.New("the planner changed the commit that the request names")

// replayOf returns the job that the idempotency key of the start c names, and false
// when it names none. The ref can have another commit now, so a retry must find
// its job before the server asks the Git host. The unit, the ID of the starter and
// the hash of the whole request decide: another request with the key, or a new
// principal with the subject of the starter, is ErrKeyConflict. The store looks the
// key up again in the transaction of the job, for two starts at once.
func (s *service) replayOf(ctx context.Context, a Actor, c *codedStart) (Job, bool, error) {
	var none Job

	unit := c.spec.Unit
	if c.req.IdempotencyKey == "" {
		return none, false, nil
	}

	first, found, err := s.store.JobOfKey(ctx, unit.Namespace(),
		scopedKey(a.Principal.Subject, c.req.IdempotencyKey))
	if err != nil {
		return Job{}, false, fmt.Errorf("find the job of the idempotency key: %w", err)
	}

	if !found {
		return none, false, nil
	}

	if first.Spec.Unit.UnitID() != unit.UnitID() || first.StartedByID != c.starterID ||
		first.RequestHash != requestHash(c.source, c.req, c.starterID) {
		return Job{}, false, ErrKeyConflict
	}

	return first, true, nil
}

// setFetch sets the source filter of the snapshot of the job in out. A job that
// does not run on a runner gets no snapshot: only a runner takes its code from the
// server. A server that fetches no code refuses the job of a runner, because the
// launcher starts no step of a job that names a commit and has no snapshot.
func (s *service) setFetch(ctx context.Context, spec *Spec, out *startCode) error {
	if spec.Executor != ExecutorRunner {
		return nil
	}

	if s.sourceFilter == nil {
		return fmt.Errorf("%w: this server does not get code from a Git host, so a job on a runner cannot name "+
			"a connection", ErrUnsupported)
	}

	ns := spec.Unit.Namespace()

	f, err := s.sourceFilter(ctx, ns)
	if err != nil {
		return &SourceFilterError{Namespace: ns, Err: err}
	}

	out.fetch = &f

	return nil
}

// checkNamedCommit asks the Git host for the commit that the request names, and
// refuses a commit that the connection does not find. The commit stays a commit of
// the request: a Git host can also find a commit that no branch of the repository
// holds, so the answer does not make the commit trusted.
func (s *service) checkNamedCommit(ctx context.Context, a Actor, req *StartRequest, spec *Spec) error {
	missing := &RefNotFoundError{Repository: spec.Location.Repository, Ref: spec.Location.Revision}

	id, _, err := s.askCommit(ctx, a, req, spec, missing)
	if err != nil {
		return err
	}

	// A branch or a tag can have the text of a commit ID as its name. The answer
	// is then another commit, and not the commit that the request names.
	if id != spec.Location.Revision {
		return missing
	}

	return nil
}

// askCommit asks the Git host for the commit of the location of spec, with a time
// limit. missing is the error for an unknown one.
func (s *service) askCommit(
	ctx context.Context, a Actor, req *StartRequest, spec *Spec, missing *RefNotFoundError,
) (string, bool, error) {
	action, err := startActionFor(spec.Executor, spec.Operation, spec.Purpose)
	if err != nil {
		return "", false, err
	}

	callCtx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()

	id, branch, err := s.commitOf(callCtx, s.refusedEntry(a, req, action, spec.Unit), spec.Unit.Namespace(),
		spec.Location)
	if err != nil {
		return "", false, resolveError(ctx, callCtx, err, missing)
	}

	// Defense in depth: the adapter of the Git host checks the ID too. This
	// check stays so that no answer of a Git host puts another text in the job,
	// in the address of a fetch or in an audit entry.
	if !fullCommit(id) {
		return "", false, &SourceUnavailableError{After: 0}
	}

	return id, branch, nil
}

// resolveRef sets the commit of the ref of spec.
func (s *service) resolveRef(ctx context.Context, a Actor, req *StartRequest, spec *Spec) error {
	loc := spec.Location
	missing := &RefNotFoundError{Repository: loc.Repository, Ref: loc.Ref}

	id, branch, err := s.askCommit(ctx, a, req, spec, missing)
	if err != nil {
		return err
	}

	// Defense in depth: the adapter looks for a branch and a tag by the exact name
	// only. This check stays so that a Git host that reads a commit ID as a ref
	// never gives a commit that counts as the commit of a ref.
	if !branch && namesCommit(loc.Ref, id) {
		return missing
	}

	// The filter protects a branch by its name. When no branch has the name, the
	// ref is a tag or another ref, and its commit did not pass the protection.
	// The policy decision already read the flag, so the start stops.
	if !branch && spec.RefProtected {
		return missing
	}

	from := RevisionRef
	if branch {
		from = RevisionBranch
	}

	spec.Location.Revision, spec.revisionSource = id, from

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

// audit returns the changes of the audit entry of a start that say which
// commit the job has, how the server found it, and whether the server gets the
// code of the commit.
func (c *startCode) audit(spec *Spec) []audit.Change {
	snapshot := "none: the server does not get the code of this job"
	if c.fetch != nil {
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

	return s.store.CreateWithSource(ctx, &SourceWrite{
		Job: j, Dispatch: dispatch, Filter: *w.fetch, Fence: w.fence, Entries: e,
	})
}
