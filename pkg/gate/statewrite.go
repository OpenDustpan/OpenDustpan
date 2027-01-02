package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// stateWriteSchema returns the version of the fact schema of state.write.
func stateWriteSchema() SchemaVersion {
	return SchemaVersion{Subject: string(PointStateWrite), Major: 1, Minor: 0}
}

// defaultApprovalTimeout is the timeout of an approval rule that sets none.
const defaultApprovalTimeout = 7 * 24 * time.Hour

// placeholder matches the fact paths that a gate message names, as
// {{unit.collection}}.
var placeholder = regexp.MustCompile(`\{\{\s*([A-Za-z][A-Za-z0-9]*(?:\.[A-Za-z][A-Za-z0-9]*)*)\s*\}\}`)

// StateWrite is one write of state, or one end of a lock, that a tool
// adapter is about to make for a person's own CLI or CI, or that the
// tool-neutral API is about to make.
type StateWrite struct {
	// Principal is the caller, after the grants allowed the call.
	Principal identity.Principal
	// Unit is the unit that the write changes.
	Unit identity.Object
	// Operation says what kind of write it is.
	Operation OperationKind
	// Action is the authorization action of the route. The access limits
	// are evaluated for it.
	Action identity.Action
	// Source is cli for a write from the CLI of a tool, and api for a call
	// of the tool-neutral API.
	Source SourceKind
	// PlanLock is true when the write takes or ends the lock or the update
	// lease of the plan of a job. Only a job token uses it.
	PlanLock bool
	// State is what the write changes in the state of the unit, read by the
	// adapter, or nil when the server holds no new state for the write. The
	// guard puts it into the facts state.resources and state.removed.
	State *StateChange
	// BreakGlass is the ID of the break-glass pass that the request
	// presents, or empty. The adapter reads it from the header
	// X-Dustpan-Break-Glass-Pass and does not check it: the guard does.
	BreakGlass string
}

// GuardStateWrite checks the access limits of the action of w, then
// evaluates the gates of state.write for the unit of w. It returns the
// decision and nil when nothing refuses the write. A refusal is a
// *RefusalError, and any other error also refuses the write: the guard fails
// closed.
//
// A write with a job token meets the job model first: a phase that passed
// change.apply writes a unit of its own job, and any other phase writes only
// the lock or the update lease of its plan. Each other write with a job token
// fails with identity.ErrDenied, runs no gate and writes no decision record.
// A write that the job model allows then meets the gates of state.write and
// writes a decision record, as the write of a person does, so a deny gate
// refuses it. The access limits hold for a job token too.
//
// A refusal of a write with a job token is a *RefusalError whose Job is the
// claim of the subject: a refusal of the job model wraps identity.ErrDenied
// and no gate sentinel. A refusal of the subject source has no subject, so it
// has no claim.
func (s *Service) GuardStateWrite(ctx context.Context, w StateWrite) (Decision, error) {
	ctx = withFactMemo(ctx)

	subject, err := s.writeSubject(ctx, w)
	if err != nil {
		return Decision{}, fmt.Errorf("state.write: %w", err)
	}

	d, err := s.guardSubjectWrite(ctx, w, subject)
	if err != nil {
		return Decision{}, WithSubjectID(withJobClaim(err, subject.Job), subject.PrincipalID)
	}

	d.subjectID = subject.PrincipalID

	return d, nil
}

// GuardJobWrite applies the job model to w, a write under a lock that the
// caller holds. The gates ran at that lock and do not run again: a refusal of
// a gate after an apply would leave resources that no stored state records.
// The lock proves nothing about the phase of a job, because a phase that did
// not pass change.apply may take the lock of its plan. So this check reads the
// job on each write.
//
// It returns nil for a principal with no job token, and for a job whose phase
// passed change.apply and that holds the unit of w. It ignores PlanLock: a
// write of state is never the lock of a plan. A refusal of the job model is a
// *RefusalError that wraps identity.ErrDenied. Any other error also refuses
// the write: the guard fails closed. It writes no decision record.
func (s *Service) GuardJobWrite(ctx context.Context, w StateWrite) error {
	if w.Principal.JobID == "" && w.Principal.Credential != identity.CredentialJobToken {
		return nil
	}

	subject, err := s.writeSubject(ctx, w)
	if err != nil {
		return fmt.Errorf("state.write under a lock: %w", err)
	}

	// Defense in depth: the authenticator sets a job ID only with the
	// credential of a job token. This check does not rely on it: a principal
	// with a job ID and another credential writes no state here.
	if subject.Credential != CredentialJobToken {
		return fmt.Errorf("%w: the principal has a job and no job token", identity.ErrDenied)
	}

	denied := s.jobTokenWrite(ctx, Change{
		Point: PointStateWrite, Namespace: w.Unit.Namespace(), Ref: ChangeRef{Kind: ChangeStateWrite, ID: ""},
		Subject: subject, Source: SourceFacts{Kind: w.Source, Ref: "", Protected: false, Commit: "", UpstreamUnit: ""},
		Author: subject.ID, Operation: w.Operation,
		Units: []identity.Object{w.Unit}, Holders: nil, PlanLock: false, BreakGlass: "", Caller: nil,
		Fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, State: nil, PathSets: nil,
	})
	if denied != nil {
		return withJobClaim(denied, subject.Job)
	}

	return nil
}

// writeSubject returns the subject of the principal of w. It returns an error
// that wraps identity.ErrDenied for a principal with a job ID or a job token
// whose subject has another credential than a job token.
func (s *Service) writeSubject(ctx context.Context, w StateWrite) (Subject, error) {
	subject, err := s.subjects.Subject(ctx, w.Principal)
	if err != nil {
		return Subject{}, err
	}

	// Defense in depth: the authenticator sets a job ID only with the
	// credential of a job token, and the HTTP adapters refuse another
	// credential with a job ID. The subject source keeps the credential of a
	// job token. This check does not rely on them: without it, such a
	// principal is a person here and skips the job model.
	job := w.Principal.JobID != "" || w.Principal.Credential == identity.CredentialJobToken
	if job && subject.Credential != CredentialJobToken {
		return Subject{}, fmt.Errorf("%w: the principal has a job and no job token", identity.ErrDenied)
	}

	return subject, nil
}

// withJobClaim returns err with the job claim on its refusal. A refusal of
// the job model is not a *RefusalError, so it becomes one that wraps it. Any
// other error comes back unchanged.
func withJobClaim(err error, job *JobClaim) error {
	// Defense in depth: the subject source sets a claim only for a job token,
	// and the log of the refusal checks for a nil claim too; this check does
	// not rely on them and stays so that a refusal with no claim never becomes
	// a job-model refusal.
	if job == nil {
		return err
	}

	if refused, ok := errors.AsType[*RefusalError](err); ok {
		// Defense in depth: the gate code builds each refusal as a non-nil
		// value, and the subject, unit and fence sources return their own
		// errors; this check does not rely on them and stays so that a typed
		// nil from a new source cannot panic here.
		if refused != nil {
			refused.Job = job
		}

		return err
	}

	if errors.Is(err, identity.ErrDenied) {
		return &RefusalError{Err: err, Record: "", Messages: nil, Job: job}
	}

	return err
}

// guardSubjectWrite checks the access limits and evaluates the gates of w
// for subject.
func (s *Service) guardSubjectWrite(ctx context.Context, w StateWrite, subject Subject) (Decision, error) {
	if err := s.checkWriteLimits(ctx, w, subject); err != nil {
		return Decision{}, err
	}

	// The fence is read for each credential: a write with a job token that the
	// job model allows writes a decision record too.
	fence, err := s.fences.Fence(ctx, w.Unit.Namespace())
	if err != nil {
		return Decision{}, fmt.Errorf("state.write: fence: %w", err)
	}

	c := stateWriteChange(w, subject)
	c.Fence = fence

	return s.Evaluate(ctx, c)
}

// checkWriteLimits checks the access limits of the action of w. A session of a
// break-glass account is outside the limits.
func (s *Service) checkWriteLimits(ctx context.Context, w StateWrite, subject Subject) error {
	if subject.BreakGlassAccount {
		return nil
	}

	return s.checkLimits(
		ctx,
		subject,
		AccessCall{Principal: w.Principal, Action: w.Action, Object: w.Unit},
		recordRefusal,
	)
}

// stateWriteChange returns the change of w at state.write, with no fence. The
// caller sets the fence before the evaluation writes a record.
func stateWriteChange(w StateWrite, subject Subject) Change {
	return Change{
		Point:      PointStateWrite,
		Namespace:  w.Unit.Namespace(),
		Ref:        ChangeRef{Kind: ChangeStateWrite, ID: ""},
		Subject:    subject,
		Source:     SourceFacts{Kind: w.Source, Ref: "", Protected: false, Commit: "", UpstreamUnit: ""},
		Author:     subject.ID,
		Operation:  w.Operation,
		Units:      []identity.Object{w.Unit},
		Holders:    nil,
		PlanLock:   w.PlanLock,
		BreakGlass: w.BreakGlass,
		Caller:     &w.Principal,
		Fence:      namespace.Fence{Namespace: "", FailoverVersion: 0},
		State:      w.State,
		PathSets:   nil,
	}
}

// unitEval holds what the evaluation of one unit needs.
type unitEval struct {
	unit identity.Object
	// id is the stable ID of the unit, or empty when neither the reference nor
	// the source has one.
	id string
	// scopes holds the scopes whose configuration holds for the unit: its
	// chain and the holders of the change.
	scopes []Scope
	facts  Facts
	doc    map[string]any
	// pathSets holds the path sets that hold for the unit. It is nil at
	// state.write, whose fact schema has no group paths.
	pathSets []PathSet
}

// gateRun is one evaluation of the gates of one decision point.
type gateRun struct {
	svc      *Service
	change   Change
	units    []unitEval
	cfg      Config
	gates    []Gate
	invalid  map[PolicyID]string
	engine   engineRun
	requires []Requirement
	// ruleScopes holds the scope of the approval rule of each requirement.
	ruleScopes map[RequirementName]Scope
	warnings   []string
	result     Result
	refusal    *RefusalError
	policy     ApproverPolicy
	// onlyErrors is true when the gates in error are the only reason of the
	// refusal: no deny, no approval and no engine failure that
	// stops the change.
	onlyErrors bool
	// basis and revision describe what the gates of state.write read. They
	// are the zero value at each other point.
	basis    string
	revision string
}

// unitEffect collects what the enforced gates say about one unit.
type unitEffect struct {
	denies    []string
	errs      []string
	approvals []string
	warns     []string
	// blocked is true when a gate in error matched with an outcome that is
	// not a warning, an approval gate has no rule, or required state facts are missing.
	// A break-glass pass cannot bypass these checks.
	blocked bool
}

// onlyErrs reports whether gates in error are the only effect that stops the
// change.
func (e *unitEffect) onlyErrs() bool {
	return len(e.denies) == 0 && len(e.approvals) == 0 && !e.blocked && len(e.errs) > 0
}

// result returns the result of the unit: the strictest effect.
func (e *unitEffect) result() Result {
	switch {
	case len(e.denies) > 0:
		return ResultDeny
	case len(e.errs) > 0:
		return ResultError
	case len(e.approvals) > 0:
		return ResultAwaitingApproval
	case len(e.warns) > 0:
		return ResultWarn
	default:
		return ResultAllow
	}
}

// evaluateWrite evaluates state.write: the job model for a job token, and then
// the gates.
func (s *Service) evaluateWrite(ctx context.Context, c Change, policy ApproverPolicy) (Decision, error) {
	if c.Subject.Credential == CredentialJobToken {
		// The job model decides first. A write that it refuses runs no gate and
		// writes no record. A write that it allows meets the gates of
		// state.write as the write of a person does.
		if denied := s.jobTokenWrite(ctx, c); denied != nil {
			return Decision{}, denied
		}

		// A job token has no break-glass pass. GuardStateWrite gives the pass of
		// the request as it is, so this check refuses a job that sends one.
		// Defense in depth: a pass is of a person, and the check of the holder
		// refuses a job too. This check does not rely on it.
		if c.BreakGlass != "" {
			return Decision{}, fmt.Errorf(
				"%w: a job token sets no break-glass pass: %w", identity.ErrDenied, ErrPassRefused,
			)
		}
	}

	return s.evaluateStateWrite(ctx, c, policy)
}

// evaluateStateWrite evaluates the gates of state.write for each unit of c
// and writes the decision record. policy is the approver policy of the
// installation, read once for the call.
func (s *Service) evaluateStateWrite(ctx context.Context, c Change, policy ApproverPolicy) (Decision, error) {
	setsPass, err := s.checkBreakGlass(c)
	if err != nil {
		return Decision{}, err
	}

	// Defense in depth: the store checks the fence of the record too. This
	// check stays so that no record is built with the fence of another
	// namespace.
	if !sameNamespaceFence(c.Fence, c.Namespace) {
		return Decision{}, fmt.Errorf("%w: the fence is not the fence of namespace %q", ErrInvalid, c.Namespace)
	}

	// Boundary check of the state change. It runs before any read of the
	// configuration, so a hostile change costs no store call. Defense in
	// depth: the adapter reads the state from the store, and the facts
	// builder checks the change again. This check does not rely on either.
	if err = checkStateChange(c); err != nil {
		return Decision{}, &RefusalError{Err: err, Record: "", Messages: []string{cleanText(err.Error())}, Job: nil}
	}

	run, err := s.newStateWriteRun(ctx, c, policy)
	if err != nil {
		return Decision{}, err
	}

	var passKey BreakGlassKey

	if setsPass {
		if passKey, err = run.breakGlassKey(); err != nil {
			return Decision{}, err
		}
	}

	rec := run.record()

	// A used pass stores the record in the transaction of the use, so a pass
	// is never used with no record. Every other record is stored here.
	stored := setsPass && run.applyBreakGlass(ctx, &rec, passKey)

	if !stored {
		if err := run.storeRefused(ctx, rec); err != nil {
			return Decision{}, err
		}
	}

	if run.refusal != nil {
		run.refusal.Record = rec.ID

		return Decision{}, run.refusal
	}

	return Decision{
		Record:       rec.ID,
		Result:       rec.Result,
		Requirements: nil,
		Warnings:     run.warnings,
		AutoApply:    false,
		Basis:        run.basis,
		Revision:     run.revision,
		subjectID:    "",
	}, nil
}

// store writes the decision record of the run in a transaction of its own. An
// error is a *RefusalError: a change whose record is lost does not go on. When
// the gates refused the change, its chain has an *UnrecordedRefusalError.
func (r *gateRun) store(ctx context.Context, rec Record) error {
	err := r.svc.store.Records().Put(ctx, rec, r.change.Fence)
	if err == nil {
		return nil
	}

	// The refusal of the gates stays in the error: a lost record must not hide
	// that they refused the change.
	if r.refusal != nil {
		err = &UnrecordedRefusalError{Refusal: r.refusal, Err: err}
	}

	// The record ID is known, but the record is not stored. The refusal names
	// the ID so that the person can tell support which write failed.
	return &RefusalError{
		Err:      fmt.Errorf("%w: write the decision record: %w", ErrUnavailable, err),
		Record:   rec.ID,
		Messages: []string{"The decision record could not be written, so the " + r.noun() + " is refused."},
		Job:      nil,
	}
}

// storeRefused is store, and its error also has the mark ErrPassRefused when the
// run refused the break-glass pass of the change. So the audit entry names the
// pass also when the record is lost.
func (r *gateRun) storeRefused(ctx context.Context, rec Record) error {
	err := r.store(ctx, rec)

	refused, ok := errors.AsType[*RefusalError](err)
	if ok && refused != nil && r.refusal != nil && errors.Is(r.refusal, ErrPassRefused) {
		refused.Err = fmt.Errorf("%w: %w", refused.Err, ErrPassRefused)
	}

	return err
}

// newStateWriteRun reads the configuration and asks the engine.
func (s *Service) newStateWriteRun(ctx context.Context, c Change, policy ApproverPolicy) (*gateRun, error) {
	in, err := s.readWriteInputs(ctx, c)
	if err != nil {
		return nil, err
	}

	run := &gateRun{
		svc:     s,
		change:  c,
		units:   in.units,
		cfg:     in.cfg,
		invalid: nil,
		engine:  engineRun{gateErrs: nil, unitErrs: nil, answers: nil, fault: nil},
		gates: slices.DeleteFunc(
			slices.Clone(in.cfg.Gates),
			func(g Gate) bool { return g.DecisionPoint != PointStateWrite },
		),
		requires:   nil,
		ruleScopes: nil,
		warnings:   nil,
		result:     ResultAllow,
		refusal:    nil,
		policy:     policy,

		onlyErrors: false,
		basis:      in.basis,
		revision:   in.revision,
	}

	schema := Schema{Version: stateWriteSchema(), PathSets: nil}
	run.ask(ctx, func(*Gate) Schema { return schema })

	return run, nil
}

// newRecord returns a decision record of the change c with a new ID, the time of
// now and no evaluation yet.
func (s *Service) newRecord(c Change) Record {
	at := s.now()
	id := NewRecordID()

	// A state write has no change object, so its record names itself.
	ref := c.Ref
	if c.Point == PointStateWrite {
		ref = ChangeRef{Kind: ChangeStateWrite, ID: string(id)}
	}

	return Record{
		ID:             id,
		Point:          c.Point,
		Change:         ref,
		Namespace:      c.Namespace,
		At:             at,
		Subject:        c.Subject.ID,
		SubjectID:      c.Subject.PrincipalID,
		Schema:         schemaOf(c.Point),
		PathSets:       nil,
		Units:          make([]UnitResult, 0, len(c.Units)),
		Requirements:   nil,
		Warnings:       nil,
		AutoApply:      false,
		Controls:       nil,
		BreakGlass:     "",
		OnlyGateErrors: false, Access: nil,
		Action: "",
		Count:  1,
		LastAt: at,
		Result: ResultAllow,
	}
}

// record builds the decision record of the run and decides the result.
func (r *gateRun) record() Record {
	rec := r.svc.newRecord(r.change)
	rec.PathSets = pathSetVersions(r.units)

	total := unitEffect{denies: nil, errs: nil, approvals: nil, warns: nil, blocked: false}

	for i := range r.units {
		res, eff := r.unitResult(i)
		rec.Units = append(rec.Units, res)

		total.denies = append(total.denies, eff.denies...)
		total.errs = append(total.errs, eff.errs...)
		total.approvals = append(total.approvals, eff.approvals...)
		total.warns = append(total.warns, eff.warns...)
		total.blocked = total.blocked || eff.blocked
	}

	// A state change with a reason says why state.available is false. The
	// record and the decision name the reason, so a person can see that a gate
	// on state.* read no fact.
	if sc := r.change.State; sc != nil && sc.Unavailable != "" {
		total.warns = append(total.warns, "state.* facts are not available: "+cleanText(sc.Unavailable))
	}

	total.warns = append(total.warns, r.warnings...)
	rec.Requirements, rec.Warnings = r.requires, total.warns
	r.warnings = total.warns

	r.decide(&rec, &total, r.engineStop())

	return rec
}

// decide sets the result of the record and the refusal of the run. stop is the
// error of the engine that stops the change, or nil. An engine that did not
// answer leaves each unanswered gate in error, as a gate with a broken text. A
// fault of the engine is another case: its answer is not trusted, so no pass
// covers the write, also when the fault stops no gate in enforce mode.
func (r *gateRun) decide(rec *Record, total *unitEffect, stop error) {
	rec.Result = total.result()

	message := ""
	if stop != nil {
		message = stop.Error()
	}

	stop = r.stopKind(stop)
	r.onlyErrors = total.onlyErrs() && r.engine.fault == nil && (stop == nil || errors.Is(stop, ErrNoAnswer))
	rec.OnlyGateErrors = r.onlyErrors

	switch {
	case len(total.denies) > 0:
		r.refusal = &RefusalError{Err: ErrDenied, Record: "", Messages: total.denies, Job: nil}
	case stop != nil:
		rec.Result = ResultError
		r.refusal = &RefusalError{
			Err: stop, Record: "", Messages: []string{cleanText(message)}, Job: nil,
		}
	case len(total.errs) > 0:
		r.refusal = &RefusalError{Err: ErrRuleFailed, Record: "", Messages: total.errs, Job: nil}
	case len(total.approvals) > 0 && r.change.Point == PointChangePlanned:
		// The change waits for the requirements of the record.
	case len(total.approvals) > 0:
		// A CLI cannot wait for people, so an approval outcome refuses.
		r.refusal = &RefusalError{Err: ErrDenied, Record: "", Messages: total.approvals, Job: nil}
	default:
	}
}

// stopKind returns the kind of the refusal for the error stop of the engine, or
// nil for no error: ErrNoAnswer for an engine that did not answer, and
// ErrUnavailable for each other error.
//
// Defense in depth: engineStop returns a fault before a missing answer. The
// check of the fault stays so that a pass never covers an answer that is not
// trusted, and it does not rely on engineStop.
func (r *gateRun) stopKind(stop error) error {
	switch {
	case stop == nil:
		return nil
	case r.engine.fault == nil && errors.Is(stop, ErrNoAnswer):
		return ErrNoAnswer
	default:
		return ErrUnavailable
	}
}

// stateWriteUnits builds the facts of each unit of c, and the scopes whose
// configuration holds for the change.
func (s *Service) stateWriteUnits(ctx context.Context, c Change) ([]unitEval, []Scope, error) {
	units := make([]unitEval, 0, len(c.Units))

	var scopes []Scope

	for i := range c.Units {
		u := c.Units[i]

		coll, err := s.collectionOf(ctx, u)
		if err != nil {
			return nil, nil, err
		}

		chain, err := UnitChain(u, coll)
		if err != nil {
			return nil, nil, err
		}

		// A write is checked against facts that exist. A unit reference that
		// resolves to nothing fails closed: the gates never see "no collection,
		// no labels" for a unit that the source does not know.
		labels, err := s.labelsOfKnown(ctx, u)
		if err != nil {
			return nil, nil, err
		}

		id, err := s.stableIDOf(ctx, u)
		if err != nil {
			return nil, nil, err
		}

		facts, doc, err := stateWriteFacts(c, u, coll, labels)
		if err != nil {
			return nil, nil, err
		}

		held := slices.Concat(chain, c.Holders)
		scopes = addScopes(scopes, held)

		units = append(units, unitEval{unit: u, id: id, scopes: held, facts: facts, doc: doc, pathSets: nil})
	}

	return units, scopes, nil
}

// addScopes returns scopes with each scope of held that it lacks.
func addScopes(scopes, held []Scope) []Scope {
	for _, sc := range held {
		if !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}

	return scopes
}

// checkStateChange checks the state change of c. A change is valid for a
// rollback or an unlocked write of exactly one unit. It returns ErrInvalid or
// ErrLimit.
func checkStateChange(c Change) error {
	if c.State == nil {
		return nil
	}

	if len(c.Units) != 1 {
		return fmt.Errorf("%w: a state change needs exactly one unit, not %d", ErrInvalid, len(c.Units))
	}

	return c.State.validate(c.Operation)
}

// stateWriteFacts builds the fact document of one unit at state.write. The
// plan facts are not available: the write comes from a CLI that sends no
// plan. The state facts are available only when c holds a state change, which
// the adapter read from the current state and the new state. Without it,
// state.available is false and the other state facts are the zero value.
func stateWriteFacts(
	c Change,
	u identity.Object,
	coll collection.Name,
	labels []string,
) (Facts, map[string]any, error) {
	source := c.Source.Kind
	if source == "" {
		source = SourceAPI
	}

	var f Facts

	f.Schema = stateWriteSchema()
	f.Principal = PrincipalFacts{Kind: c.Subject.Kind, Credential: c.Subject.Credential}
	f.Source = SourceFacts{Kind: source, Ref: "", Protected: false, Commit: "", UpstreamUnit: ""}
	f.Unit = UnitFacts{Tool: u.Tool(), Collection: coll.String(), Labels: labels}
	f.Operation = OperationFacts{Kind: c.Operation}

	if c.State != nil {
		// Defense in depth: the evaluation checked the change before. The
		// facts builder checks it again, so that no other caller of this
		// function builds a fact from a change that is not valid.
		if err := checkStateChange(c); err != nil {
			return Facts{}, nil, err
		}

		f.State = c.State.facts()
	}

	raw, err := json.Marshal(f)
	if err != nil {
		return Facts{}, nil, fmt.Errorf("%w: fact document: %w", ErrInvalid, err)
	}

	if len(raw) > MaxFactDocumentBytes {
		f.Unit.Labels = nil
		f.Document = DocumentFacts{Truncated: []string{"unit.labels"}}

		if raw, err = json.Marshal(f); err != nil || len(raw) > MaxFactDocumentBytes {
			return Facts{}, nil, fmt.Errorf("%w: the fact document of %s", ErrLimit, u)
		}
	}

	var doc map[string]any
	if err = json.Unmarshal(raw, &doc); err != nil {
		return Facts{}, nil, fmt.Errorf("%w: fact document: %w", ErrInvalid, err)
	}

	return f, doc, nil
}

// recheck sets the State of each gate, as the State type says. A gate of
// state.write whose CheckedWith is the engine version and the schema version of
// this build is valid. Each other gate is checked again with the engine, and a
// diagnostic makes it invalid. A gate of another decision point is always
// checked: its schema holds the path sets of its scope, and CheckedWith does
// not name them. recheck returns the diagnostic of each invalid gate, and the
// error of the engine for each gate that it did not check. Such a gate stays
// valid, so the result says that the engine failed and not the gate. schemaFor
// gives the schema of a gate.
func (s *Service) recheck(
	ctx context.Context, gates []Gate, schemaFor func(*Gate) Schema,
) (map[PolicyID]string, map[PolicyID]error) {
	engine := s.engine.Version()
	invalid, failed := map[PolicyID]string{}, map[PolicyID]error{}

	for i := range gates {
		gates[i].State = StateValid
	}

	for i := range gates {
		g := &gates[i]

		schema := schemaFor(g)
		if g.DecisionPoint == PointStateWrite &&
			g.CheckedWith == (CheckedWith{Engine: engine, Schema: schema.Version}) {
			continue
		}

		diags, err := s.engine.Check(ctx, schema, []Policy{gatePolicy(g)})
		if err != nil {
			failed[g.PolicyID()] = fmt.Errorf("%w: check gate %s: %w", ErrUnavailable, g.PolicyID(), err)

			continue
		}

		if len(diags) > 0 {
			g.State = StateInvalid
			invalid[g.PolicyID()] = cleanText(diags[0].Message)
		}
	}

	return invalid, failed
}

// gatePolicy returns the policy that the engine takes for g.
func gatePolicy(g *Gate) Policy {
	return Policy{
		ID: g.PolicyID(), Version: g.Version, Kind: PolicyGate, Point: g.DecisionPoint,
		Condition: g.Condition, Unless: g.Unless, Text: "",
	}
}

// checkAnswerPolicies returns an error when a names a policy that is not in
// policies. Such an answer is about other gates, so nothing in it may decide.
func checkAnswerPolicies(a *Answer, policies []Policy) error {
	sent := func(id PolicyID) bool {
		return slices.ContainsFunc(policies, func(p Policy) bool { return p.ID == id })
	}

	named := slices.Concat(a.Matched, a.StateIndependent)
	for i := range a.Diagnostics {
		named = append(named, a.Diagnostics[i].Policy)
	}

	for id := range a.Unchecked {
		named = append(named, id)
	}

	for _, id := range named {
		if !sent(id) {
			return fmt.Errorf("%w: the engine answer names the policy %s, which was not asked", ErrUnavailable, id)
		}
	}

	return nil
}

// askEngine gives each unit its answer. It returns the answers in the order
// of the units, or the error of the engine, which fails the change closed. It
// asks nothing when no valid gate exists.
func (s *Service) askEngine(
	ctx context.Context, c Change, schema Schema, units []unitEval, gates []Gate,
) ([]Answer, error) {
	policies := make([]Policy, 0, len(gates))

	for i := range gates {
		if gates[i].State == StateValid {
			policies = append(policies, gatePolicy(&gates[i]))
		}
	}

	if len(policies) == 0 {
		return make([]Answer, len(units)), nil
	}

	requests := make([]Request, 0, len(units))

	for i := range units {
		f := units[i].facts
		requests = append(requests, Request{
			ID: units[i].unit.String(), Principal: c.Subject.PolicyPrincipal(), Groups: c.Subject.GroupIDs,
			Action: string(c.Point), Resource: units[i].unit, Facts: &f, Access: nil,
		})
	}

	set := PolicySet{Schema: schema, Policies: policies}

	answers, err := s.engine.Evaluate(ctx, set, requests)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	if len(answers) != len(requests) {
		return nil, fmt.Errorf(
			"%w: the engine gave %d answers for %d requests", ErrUnavailable, len(answers), len(requests),
		)
	}

	for i := range answers {
		if answers[i].RequestID != requests[i].ID {
			return nil, fmt.Errorf("%w: the engine answer %d does not echo its request", ErrUnavailable, i)
		}

		if err := checkAnswerPolicies(&answers[i], policies); err != nil {
			return nil, err
		}
	}

	return answers, nil
}

// unitResult evaluates the gates for unit i from its answer.
func (r *gateRun) unitResult(i int) (UnitResult, *unitEffect) {
	u := &r.units[i]

	digest, err := digestOf(u.doc)
	if err != nil {
		digest = ""
	}

	res := UnitResult{
		Unit: UnitRef{Object: u.unit}, UnitID: u.id, Facts: u.facts, Digest: digest, Gates: []PolicyResult{}, Cause: "",
		Result: ResultAllow,
	}
	eff := &unitEffect{denies: nil, errs: nil, approvals: nil, warns: nil, blocked: false}

	answer := r.engine.answer(i)

	for gi := range r.gates {
		g := &r.gates[gi]
		if !slices.Contains(u.scopes, g.Scope) {
			continue
		}

		pr := newPolicyResult(g)
		// Defense in depth: adapters refuse read failures too. A missing
		// input is not an engine error that a skip or a pass can ignore.
		if reason := r.missingState(u, answer, g); reason != "" {
			pr.Error = true
			pr.Diagnostic = "state facts are not available: " + cleanText(reason)
			eff.blocked = true
			eff.errs = append(eff.errs, "the gate "+pr.Policy.String()+" failed: "+pr.Diagnostic)
			res.Gates = append(res.Gates, pr)
			continue
		}
		engineErr := r.engine.errOf(i, g)
		matched := r.gateResult(&pr, g, u, answer, engineErr)

		if g.Mode == ModeEnforce {
			pr.Skipped = pr.Error && skips(g, engineErr)
			r.enforce(&pr, g, u, eff, matched)
		}

		res.Gates = append(res.Gates, pr)
	}

	res.Result = eff.result()

	return res, eff
}

// missingState applies only to a failed read. A write with no state
// comparison has no read failure. A reason alone cannot prove encryption.
// With no answer (an engine error) no gate is known to be independent of the
// state facts, so each enforced gate fails.
func (r *gateRun) missingState(u *unitEval, answer *Answer, g *Gate) string {
	sc := r.change.State
	if sc == nil || sc.Unavailable == "" || g.Mode != ModeEnforce || g.State != StateValid {
		return ""
	}
	// Defense in depth: only the TFE adapter makes a client-encrypted change,
	// and the unexported version binds it to the current state. This check
	// stays so that a change for a unit of another tool cannot skip the gate,
	// even if a new adapter or a caller makes such a change.
	if sc.Unavailable == encryptedReason && sc.encryptedVersion == sc.Current && u.unit.Tool() == "opentofu" {
		return ""
	}
	if answer != nil && slices.Contains(answer.StateIndependent, g.PolicyID()) {
		return ""
	}
	return sc.Unavailable
}

// gateResult sets the match, the error and the message of one gate for one
// unit into pr. It returns true when the engine matched the gate and the
// message then failed to render: the result shows an error, but the gate
// still matched, so its outcome must not pass with a break-glass pass.
func (r *gateRun) gateResult(pr *PolicyResult, g *Gate, u *unitEval, answer *Answer, engineErr error) bool {
	switch {
	case g.State != StateValid:
		pr.Error = true
		pr.Diagnostic = firstNonEmpty(r.invalid[pr.Policy], "the gate failed its last check and is not valid")
	case engineErr != nil:
		pr.Error, pr.Diagnostic = true, cleanText(engineErr.Error())
		pr.Unanswered = errors.Is(engineErr, ErrNoAnswer)
	case answer != nil:
		r.readAnswer(pr, answer)
	default:
	}

	if !pr.Matched {
		return false
	}

	msg, err := renderMessage(g.Message, u.doc)
	if err != nil {
		pr.Matched, pr.Error, pr.Diagnostic = false, true, cleanText(err.Error())

		return true
	}

	pr.Message = cleanText(msg)

	return false
}

// finalInstallationGate is true for a final gate of the installation, which
// only a pass with FinalGates lets a write through.
func finalInstallationGate(g *Gate) bool {
	return g.Final && g.Scope.Level() == LevelInstallation
}

// newPolicyResult returns the empty result of gate g.
func newPolicyResult(g *Gate) PolicyResult {
	return PolicyResult{
		Policy:     g.PolicyID(),
		Version:    g.Version,
		Mode:       g.Mode,
		Outcome:    g.Outcome,
		Final:      finalInstallationGate(g),
		Matched:    false,
		Error:      false,
		Unanswered: false,
		Diagnostic: "",
		Skipped:    false,
		BrokenBy:   "",
		Message:    "",
		Note:       "",
	}
}

// readAnswer sets the match and the error of pr from the answer.
func (r *gateRun) readAnswer(pr *PolicyResult, answer *Answer) {
	for _, d := range answer.Diagnostics {
		if d.Policy == pr.Policy {
			pr.Error, pr.Diagnostic = true, cleanText(d.Message)
		}
	}

	if !pr.Error && slices.Contains(answer.Matched, pr.Policy) {
		pr.Matched = true
	}

	if pr.Error || pr.Matched {
		return
	}

	pr.Note = uncheckedNote(answer.Unchecked[pr.Policy])
}

// enforce adds the effect of the enforced gate g to eff.
// matched is true when the engine matched the gate before its message failed
// to render.
func (r *gateRun) enforce(pr *PolicyResult, g *Gate, u *unitEval, eff *unitEffect, matched bool) {
	switch {
	case pr.Skipped:
		// The error counts as no match.
	case pr.Error:
		// A matched deny or approval gate is not a gate in error for a pass.
		eff.blocked = eff.blocked || (matched && g.Outcome != OutcomeWarn)
		eff.errs = append(eff.errs, "the gate "+pr.Policy.String()+" failed: "+pr.Diagnostic)
	case pr.Matched:
		r.applyOutcome(pr, u, eff)
	default:
	}
}

// applyOutcome adds the effect of the matched gate pr to eff.
func (r *gateRun) applyOutcome(pr *PolicyResult, u *unitEval, eff *unitEffect) {
	switch pr.Outcome {
	case OutcomeDeny:
		eff.denies = append(
			eff.denies,
			firstNonEmpty(pr.Message, "the gate "+pr.Policy.String()+" denies the "+r.noun()),
		)
	case OutcomeWarn:
		eff.warns = append(
			eff.warns,
			firstNonEmpty(pr.Message, "the gate "+pr.Policy.String()+" warns about the "+r.noun()),
		)
	default:
		r.requireApproval(pr, u, eff)
	}
}

// noun names what the gates decide in a message: a write at state.write, and
// a change at every other point.
func (r *gateRun) noun() string {
	if r.change.Point == PointChangePlanned {
		return "change"
	}

	return "write"
}

// addRequirement adds req, which the approval rule of scope gives, once. It
// returns false for a requirement with the name of another one that a rule of
// another scope gave: a name stands for one rule, so one of the two would be
// lost.
func (r *gateRun) addRequirement(req Requirement, scope Scope) bool {
	if held, ok := r.ruleScopes[req.Name]; ok {
		return held == scope
	}

	if r.ruleScopes == nil {
		r.ruleScopes = map[RequirementName]Scope{}
	}

	r.ruleScopes[req.Name] = scope
	r.requires = append(r.requires, req)

	return true
}

// requireApproval adds the requirement of an approval outcome. A CLI cannot
// wait for it, so at state.write the message tells the person what to do.
func (r *gateRun) requireApproval(pr *PolicyResult, u *unitEval, eff *unitEffect) {
	id, ok := pr.Outcome.Rule()
	rules := r.findRules(u, id)

	// Defense in depth: the store refuses a gate whose approval rule does
	// not resolve, and a new rule with the ID of a rule in a wider scope. This
	// check does not rely on it: a unit that joins a collection, a row from
	// another version, or a restored row can still give no rule or two.
	if !ok || len(rules) != 1 {
		pr.Error, pr.Matched = true, false
		pr.Diagnostic = ruleDiagnostic(pr.Outcome, rules)
		eff.blocked = true
		eff.errs = append(eff.errs, "the gate "+pr.Policy.String()+" failed: "+pr.Diagnostic)

		return
	}

	rule := rules[0]
	req := requirementOfRule(rule, r.policy.ruleApprovers(rule.Approvers))

	if !r.addRequirement(req, rule.Scope) {
		pr.Error, pr.Matched = true, false
		pr.Diagnostic = "two units of the change have different approval rules with the ID " + string(id)
		eff.blocked = true
		eff.errs = append(eff.errs, "the gate "+pr.Policy.String()+" failed: "+pr.Diagnostic)

		return
	}

	// A rule that nobody can meet denies at once: it does not wait for an
	// approval that never arrives.
	if req.Approvers.NamesNobody() {
		eff.denies = append(eff.denies, fmt.Sprintf(
			"%s The %s needs approval by rule %s, but no approver can meet it, "+
				"so the server denies the %s to %s.",
			firstNonEmpty(pr.Message, "The gate "+pr.Policy.String()+" matches."), r.noun(), id, r.noun(), u.unit,
		))

		return
	}

	// A rule whose count is above the most approvers that can sign denies at
	// once, for the same reason. Groups and unit owners make the count
	// unknown, so the check stays silent for them.
	if ceiling, known := req.Approvers.eligibleCeiling(); known && req.Count > ceiling {
		eff.denies = append(eff.denies, fmt.Sprintf(
			"%s The %s needs approval by rule %s, but its count %d is more than the approvers who can sign (%d), "+
				"so the server denies the %s to %s.",
			firstNonEmpty(pr.Message, "The gate "+pr.Policy.String()+" matches."), r.noun(), id, req.Count, ceiling,
			r.noun(), u.unit,
		))

		return
	}

	if r.change.Point == PointChangePlanned {
		eff.approvals = append(eff.approvals, fmt.Sprintf("%s The change to %s needs approval by rule %s.",
			firstNonEmpty(pr.Message, "The gate "+pr.Policy.String()+" matches."), u.unit, id))

		return
	}

	eff.approvals = append(eff.approvals, fmt.Sprintf(
		"%s The write needs approval by rule %s. A write from a CLI cannot wait for approval, "+
			"so the server refuses the write to %s.",
		firstNonEmpty(pr.Message, "The gate "+pr.Policy.String()+" matches."), id, u.unit,
	))
}

// findRules returns each approval rule id of the scopes of the unit. A gate
// names a rule by its ID only, so a choice between two could ask for the weaker
// approval, and the caller refuses a result that is not exactly one rule.
func (r *gateRun) findRules(u *unitEval, id ID) []ApprovalRule {
	var out []ApprovalRule

	for i := range r.cfg.ApprovalRules {
		rule := &r.cfg.ApprovalRules[i]
		if rule.ID == id && slices.Contains(u.scopes, rule.Scope) {
			out = append(out, *rule)
		}
	}

	return out
}

// ruleDiagnostic says why an approval outcome has no usable rule.
func ruleDiagnostic(outcome Outcome, rules []ApprovalRule) string {
	if len(rules) == 0 {
		return "no scope of the unit has an approval rule for the outcome " + string(outcome)
	}

	scopes := make([]string, 0, len(rules))
	for i := range rules {
		scopes = append(scopes, rules[i].Scope.String())
	}

	return fmt.Sprintf("%s each have an approval rule for the outcome %s: delete all but one of them",
		strings.Join(scopes, " and "), outcome)
}

// requirementOfRule returns the requirement that rule gives, with the
// approvers that the approver policy of the installation reads from it, and
// with no signatures.
func requirementOfRule(r ApprovalRule, approvers Approvers) Requirement {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = defaultApprovalTimeout
	}

	return Requirement{
		Name: RuleRequirement(r.ID), Version: r.Version, Approvers: approvers, Count: r.Count,
		AuthorMayApprove: r.AuthorMayApprove, FreshAuth: r.FreshAuth, TimeoutSeconds: int64(timeout.Seconds()),
		Signatures: nil, Evaluate: false,
	}
}

// errUnknownFact reports a message template that names a path that is not a
// fact.
var errUnknownFact = errors.New("the message names a path that is not a fact")

// renderMessage fills the placeholders of template with the facts of doc. A
// placeholder that names no fact gives an error, never an empty string.
func renderMessage(template string, doc map[string]any) (string, error) {
	var failed string

	out := placeholder.ReplaceAllStringFunc(template, func(m string) string {
		path := placeholder.FindStringSubmatch(m)[1]

		v, ok := lookup(doc, path)
		if !ok {
			failed = path

			return m
		}

		if factUnavailable(doc, path) {
			return "unavailable"
		}

		return factText(v)
	})

	if failed != "" {
		return "", fmt.Errorf("%w: %q", errUnknownFact, failed)
	}

	return out, nil
}

// factUnavailable returns true when path names a fact other than the flag of a
// group whose flag available is false. The zero value of such a fact is not a
// count, so a message must not show it as one.
func factUnavailable(doc map[string]any, path string) bool {
	group, field, ok := strings.Cut(path, ".")
	if !ok || !Group(group).HasAvailable() || field == "available" {
		return false
	}

	v, _ := lookup(doc, group+".available")
	available, isBool := v.(bool)

	return !isBool || !available
}

// lookup returns the value at the dotted path in doc.
func lookup(doc map[string]any, path string) (any, bool) {
	var cur any = doc

	for part := range strings.SplitSeq(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}

		if cur, ok = m[part]; !ok {
			return nil, false
		}
	}

	return cur, true
}

// factText returns the text of a fact value in a message.
func factText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			parts = append(parts, factText(e))
		}

		return strings.Join(parts, ", ")
	case float64:
		return fmt.Sprintf("%.0f", t)
	default:
		return fmt.Sprint(t)
	}
}

// checkBreakGlass checks the break-glass of c before any read of the
// configuration. It returns true when c sets one, and false when it does not.
// A pass ID that is not valid, a change of more than one unit and a holder that
// is not the stable ID of a person are a *RefusalError of the kind ErrInvalid:
// the input of the client is bad. It returns ErrUnavailable when no store is wired, so that nothing
// reads the configuration and no pass is used.
func (s *Service) checkBreakGlass(c Change) (bool, error) {
	if c.BreakGlass == "" {
		return false, nil
	}

	// Boundary check of the pass ID, by allowlist. The ID goes into the
	// decision record and into a store query, so any other text is refused
	// before any store call. Defense in depth: the HTTP adapter reads the
	// header as it is and the store reads the ID by a placeholder; this check
	// does not rely on either.
	if err := CheckPassID(c.BreakGlass); err != nil {
		return false, breakGlassRefusal(err)
	}

	if _, ok := s.breakGlass.(unwiredBreakGlassStore); ok {
		return false, fmt.Errorf(
			"%w: a break-glass for a gate in error needs a pass store, and none is wired: %w",
			ErrUnavailable, ErrPassRefused,
		)
	}

	if len(c.Units) != 1 {
		return false, breakGlassRefusal(fmt.Errorf(
			"%w: a break-glass names exactly one unit, not %d", ErrInvalid, len(c.Units),
		))
	}

	// A pass is for a person only: the issue route gives one to a person in
	// a session, and the pass names the stable ID of that person. Defense in
	// depth: the store matches the holder of the row too; this check stays
	// so that a service, an agent or a principal with no record never
	// reaches the store with a pass.
	if c.Subject.Kind != PrincipalPerson || c.Subject.PrincipalID == "" {
		return false, breakGlassRefusal(fmt.Errorf(
			"%w: only a person with a principal record can use a break-glass pass", ErrInvalid,
		))
	}

	return true, nil
}

// breakGlassKey returns the key of the pass of the run: the holder, the
// stable ID of the unit that the evaluation read, and the operation kind. A
// unit with no stable ID is a *RefusalError of the kind ErrInvalid.
func (r *gateRun) breakGlassKey() (BreakGlassKey, error) {
	u := &r.units[0]

	key, err := NewBreakGlassKey(r.change.Subject.PrincipalID, u.unit.WithUnitID(u.id), r.change.Operation)
	if err != nil {
		return noBreakGlassKey(), breakGlassRefusal(err)
	}

	return key, nil
}

// breakGlassRefusal returns the refusal of a bad break-glass input. It has no
// record: the input is refused before any evaluation.
func breakGlassRefusal(err error) error {
	return &RefusalError{
		Err: fmt.Errorf("%w: %w", err, ErrPassRefused), Record: "",
		Messages: []string{"The break-glass pass of the request is not valid, so the write is refused."},
		Job:      nil,
	}
}

// applyBreakGlass passes the gates in error of the run when the change sets
// a break-glass and the pass of the change is valid for key. It uses the pass
// last, after each other check, and only when a gate in error is the sole
// reason of the refusal. A gate that the engine did not answer for is in error
// too, and needs a pass for unanswered gates. A deny, an approval and an answer
// that the server does not trust never pass. It returns true when the store used the pass: the store then stored
// rec, which names the pass, in the transaction of the use. It returns false
// when no pass was used: the caller stores rec. The refusal of the run says
// whether the write passes.
//
// Defense in depth: this function checks the refusal, onlyErrors, the key,
// the ID, the namespace and the window of the pass itself, in the
// transaction of the use. It does not rely on the decision above it or on the
// store, because a store that skips a check must not pass a deny or a pass of
// another holder, unit or operation. The error kind check stays so that a new
// caller cannot pass an untrusted answer of the engine or a deny.
func (r *gateRun) applyBreakGlass(ctx context.Context, rec *Record, key BreakGlassKey) bool {
	if r.refusal == nil || !r.onlyErrors || !passableKind(r.refusal.Err) {
		return false
	}

	if err := r.allowBreakGlass(ctx, rec); err != nil {
		r.refuseBreakGlass(err)

		return false
	}

	passed := passedRecord(*rec, r.change.BreakGlass)
	// The time of the use is the time of the record: the store checks the
	// window of the pass at rec.At.
	check := passCheck(r.change.BreakGlass, key, rec)

	pass, err := r.svc.breakGlass.UseBreakGlassPass(ctx, key, passed, r.change.Fence, check)
	if err != nil {
		r.refuseBreakGlass(err)

		return false
	}

	// The store stored passed in the transaction of the use.
	*rec = passed

	// Defense in depth: the store calls check in the transaction. This check
	// stays so that a store that skips the call cannot pass the write with a
	// pass of another key or an expired pass. The record stays, and the
	// write is refused.
	if err = check(pass); err != nil {
		r.refuseBreakGlass(err)

		return true
	}

	r.refusal = nil
	r.warnings = passed.Warnings

	return true
}

// passableKind reports whether a pass can let a write through that err refused:
// a gate in error, or an engine that did not answer.
func passableKind(err error) bool {
	return errors.Is(err, ErrRuleFailed) || errors.Is(err, ErrNoAnswer)
}

// allowBreakGlass returns nil when the caller holds the break-glass action now:
// namespace:break-gate-error, and installation:break-gate-error for a final
// gate of the installation in error.
//
// Defense in depth: the issue of the pass checked the same actions. This check
// stays so that an administrator who removes the grant also stops the open
// passes of the person. It does not rely on the pass or on the issue.
func (r *gateRun) allowBreakGlass(ctx context.Context, rec *Record) error {
	caller := r.change.Caller
	if r.svc.authz == nil || caller == nil {
		return fmt.Errorf("%w: nothing checks the grant of a break-glass pass", ErrUnavailable)
	}

	err := r.svc.authz.Authorize(
		ctx, *caller, identity.ActionNamespaceBreakGateError, identity.NamespaceObject(rec.Namespace),
	)
	if err != nil || !hasFinalGate(rec) {
		return err
	}

	return r.svc.authz.Authorize(ctx, *caller, identity.ActionInstallationBreakGateError, identity.ServerObject())
}

// hasFinalGate reports whether a final gate of the installation is in error.
func hasFinalGate(rec *Record) bool {
	return slices.ContainsFunc(rec.GatesInError(), func(g PolicyResult) bool { return g.Final })
}

// ErrPassRefused marks the refusal of a write whose break-glass pass was not
// valid: malformed, missing, used, expired, of another write, of a person who no
// longer holds the action, or sent by a caller that is not a person. It also
// marks a pass that the server could not check. The refusal keeps its own kind.
// The audit entry of the refusal names the pass as a cause.
var ErrPassRefused = errors.New("the break-glass pass was refused")

// errPassNotFinal means that a pass that its holder got without
// installation:break-gate-error meets a final gate of the installation in
// error.
var errPassNotFinal = errors.New("the break-glass pass does not pass a final gate of the installation")

// errPassNotUnanswered means that a pass that its holder got for a write that
// the engine answered for meets a gate that nobody evaluated.
var errPassNotUnanswered = errors.New("the break-glass pass does not pass a gate that nobody evaluated")

// passCheck returns the check of a pass that a store found for the pass id and
// the key, for the write of rec at the time of rec.
func passCheck(id string, key BreakGlassKey, rec *Record) func(BreakGlassPass) error {
	ns, at := rec.Namespace, rec.At
	final, unanswered := hasFinalGate(rec), len(rec.UnansweredGates()) > 0

	return func(p BreakGlassPass) error {
		if p.ID() != id || p.Key() != key || p.Key().Namespace != ns || !p.ValidAt(at) {
			return fmt.Errorf("%w: the store found a pass that is not for this change or is not valid",
				ErrUnavailable)
		}

		// Defense in depth: the issue checked the final gates of the refused
		// write. This check stays because the gates in error of this write can
		// be other gates. It reads the gates of this evaluation, and it does
		// not rely on the issue.
		if final && !p.FinalGates() {
			return errPassNotFinal
		}

		// The person who got the pass knew the gates in error of the refused
		// write. When the engine stops after that, any gate can be in error, so
		// the write needs a new pass.
		if unanswered && !p.UnansweredGates() {
			return errPassNotUnanswered
		}

		return nil
	}
}

// refuseBreakGlass keeps the refusal of the run for a pass that is not found,
// with a message, and replaces it with a refusal of the kind ErrUnavailable
// for any other error of the pass.
func (r *gateRun) refuseBreakGlass(err error) {
	r.refusal.Err = fmt.Errorf("%w: %w", r.refusal.Err, ErrPassRefused)

	if errors.Is(err, identity.ErrDenied) {
		r.refusal.Messages = append(r.refusal.Messages,
			"The caller does not hold the action of a break-glass now, so the pass is not used.")

		return
	}

	if errors.Is(err, errPassNotFinal) {
		r.refusal.Messages = append(r.refusal.Messages,
			"The break-glass pass does not pass a final gate of the installation. "+
				"A pass for it needs "+string(identity.ActionInstallationBreakGateError)+".")

		return
	}

	if errors.Is(err, errPassNotUnanswered) {
		r.refusal.Messages = append(r.refusal.Messages,
			"The policy engine stopped after the issue of the break-glass pass. "+
				"Ask for a new pass with the decision record of this refusal.")

		return
	}

	if errors.Is(err, ErrNotFound) {
		r.refusal.Messages = append(r.refusal.Messages, "No valid break-glass pass: it is missing, used or expired.")

		return
	}

	r.refusal = &RefusalError{
		Err: fmt.Errorf("%w: %w: %w", ErrUnavailable, ErrPassRefused, err), Record: "",
		Messages: []string{"The break-glass pass could not be checked, so the write is refused."},
		Job:      nil,
	}
}

// passedRecord returns a copy of rec for a write that the pass id lets
// through a gate in error. The gate still errs, and its error stays in
// the unit results with the pass in BrokenBy. The write passes, so the result
// is a warning, which the state guard admits. rec is not changed.
func passedRecord(rec Record, id string) Record {
	out := rec
	out.Units = make([]UnitResult, len(rec.Units))

	for i := range rec.Units {
		u := rec.Units[i]
		u.Gates = slices.Clone(u.Gates)
		for j := range u.Gates {
			// A gate in evaluate mode stopped nothing, so the pass broke nothing.
			if g := &u.Gates[j]; g.Error && !g.Skipped && g.Mode == ModeEnforce {
				g.BrokenBy = id
			}
		}

		out.Units[i] = u
	}

	out.BreakGlass = id
	out.Result = ResultWarn
	out.Warnings = append(slices.Clone(rec.Warnings), "a break-glass pass let the write through a gate in error")

	if gates := rec.UnansweredGates(); len(gates) > 0 {
		out.Warnings = append(out.Warnings, "the engine did not answer, so nobody evaluated these gates: "+
			strings.ReplaceAll(gateList(gates), "\n", ", "))
	}

	return out
}
