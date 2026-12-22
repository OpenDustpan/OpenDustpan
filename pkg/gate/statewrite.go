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

	subject, err := s.subjects.Subject(ctx, w.Principal)
	if err != nil {
		return Decision{}, fmt.Errorf("state.write: %w", err)
	}

	d, err := s.guardSubjectWrite(ctx, w, subject)
	if err != nil {
		return Decision{}, withJobClaim(err, subject.Job)
	}

	return d, nil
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
	if !subject.BreakGlassAccount {
		call := AccessCall{Principal: w.Principal, Action: w.Action, Object: w.Unit}

		if limitErr := s.checkLimits(ctx, subject, call); limitErr != nil {
			return Decision{}, limitErr
		}
	}

	// The fence is read for each credential: a write with a job token that the
	// job model allows writes a decision record too.
	fence, err := s.fences.Fence(ctx, w.Unit.Namespace())
	if err != nil {
		return Decision{}, fmt.Errorf("state.write: fence: %w", err)
	}

	return s.Evaluate(ctx, Change{
		Point: PointStateWrite, Namespace: w.Unit.Namespace(), Ref: ChangeRef{Kind: ChangeStateWrite, ID: ""},
		Subject: subject, Source: w.Source, Author: subject.ID, Operation: w.Operation,
		Units: []identity.Object{w.Unit}, Holders: nil, PlanLock: w.PlanLock, BreakGlass: w.BreakGlass, Fence: fence,
		State: w.State,
	})
}

// unitEval holds what the evaluation of one unit needs.
type unitEval struct {
	unit identity.Object
	// scopes holds the scopes whose configuration holds for the unit: its
	// chain and the holders of the change.
	scopes []Scope
	facts  Facts
	doc    map[string]any
}

// stateWriteRun is one evaluation of state.write.
type stateWriteRun struct {
	svc       *Service
	change    Change
	units     []unitEval
	cfg       Config
	gates     []Gate
	invalid   map[PolicyID]string
	answers   []Answer
	engineErr error
	requires  []Requirement
	warnings  []string
	result    Result
	refusal   *RefusalError
	policy    ApproverPolicy
	// onlyErrors is true when the gates in error are the only reason of the
	// refusal: no deny, no approval and no engine failure.
	onlyErrors bool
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

// evaluateStateWrite evaluates the gates of state.write for each unit of c
// and writes the decision record. policy is the approver policy of the
// installation, read once for the call.
func (s *Service) evaluateStateWrite(ctx context.Context, c Change, policy ApproverPolicy) (Decision, error) {
	passKey, setsPass, err := s.breakGlassKey(ctx, c)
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

	rec := run.record()

	// A used pass stores the record in the transaction of the use, so a pass
	// is never used with no record. Every other record is stored here.
	stored := setsPass && run.applyBreakGlass(ctx, &rec, passKey)

	if !stored {
		if err = s.store.Records().Put(ctx, rec, c.Fence); err != nil {
			// The record ID is known, but the record is not stored. The refusal
			// names the ID so that the person can tell support which write failed.
			return Decision{}, &RefusalError{
				Err:      fmt.Errorf("%w: write the decision record: %w", ErrUnavailable, err),
				Record:   rec.ID,
				Messages: []string{"The decision record could not be written, so the write is refused."},
				Job:      nil,
			}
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
	}, nil
}

// newStateWriteRun reads the configuration and asks the engine.
func (s *Service) newStateWriteRun(ctx context.Context, c Change, policy ApproverPolicy) (*stateWriteRun, error) {
	units, scopes, err := s.stateWriteUnits(ctx, c)
	if err != nil {
		return nil, err
	}

	cfg, err := s.snapshot(ctx, scopes)
	if err != nil {
		return nil, fmt.Errorf("%w: gate configuration: %w", ErrUnavailable, err)
	}

	run := &stateWriteRun{
		svc:       s,
		change:    c,
		units:     units,
		cfg:       cfg,
		invalid:   nil,
		answers:   nil,
		engineErr: nil,
		gates: slices.DeleteFunc(
			slices.Clone(cfg.Gates),
			func(g Gate) bool { return g.DecisionPoint != PointStateWrite },
		),
		requires: nil,
		warnings: nil,
		result:   ResultAllow,
		refusal:  nil,
		policy:   policy,

		onlyErrors: false,
	}

	run.invalid, run.engineErr = s.recheck(ctx, run.gates)
	if run.engineErr == nil {
		run.answers, run.engineErr = s.askEngine(ctx, c, units, run.gates)
	}

	return run, nil
}

// record builds the decision record of the run and decides the result.
func (r *stateWriteRun) record() Record {
	at := r.svc.now()
	id := NewRecordID()

	rec := Record{
		ID: id, Point: PointStateWrite, Change: ChangeRef{Kind: ChangeStateWrite, ID: string(id)},
		Namespace: r.change.Namespace, At: at, Subject: r.change.Subject.ID, Schema: stateWriteSchema(),
		PathSets: nil, Units: make([]UnitResult, 0, len(r.units)), Requirements: nil, Warnings: nil,
		AutoApply: false, Controls: nil, BreakGlass: "", Result: ResultAllow, Action: "", Count: 1, LastAt: at,
	}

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

	rec.Requirements, rec.Warnings = r.requires, total.warns
	r.warnings = total.warns

	r.decide(&rec, &total, r.engineErr != nil && hasEnforcedGate(r.gates))

	return rec
}

// decide sets the result of the record and the refusal of the run.
func (r *stateWriteRun) decide(rec *Record, total *unitEffect, engineDown bool) {
	rec.Result = total.result()
	r.onlyErrors = len(total.denies) == 0 && !engineDown && len(total.approvals) == 0 && !total.blocked &&
		len(total.errs) > 0

	switch {
	case len(total.denies) > 0:
		r.refusal = &RefusalError{Err: ErrDenied, Record: "", Messages: total.denies, Job: nil}
	case engineDown:
		rec.Result = ResultError
		r.refusal = &RefusalError{
			Err: ErrUnavailable, Record: "", Messages: []string{cleanText(r.engineErr.Error())}, Job: nil,
		}
	case len(total.errs) > 0:
		r.refusal = &RefusalError{Err: ErrRuleFailed, Record: "", Messages: total.errs, Job: nil}
	case len(total.approvals) > 0:
		// A CLI cannot wait for people, so an approval outcome refuses.
		r.refusal = &RefusalError{Err: ErrDenied, Record: "", Messages: total.approvals, Job: nil}
	default:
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

		facts, doc, err := stateWriteFacts(c, u, coll, labels)
		if err != nil {
			return nil, nil, err
		}

		held := slices.Concat(chain, c.Holders)
		for _, sc := range held {
			if !slices.Contains(scopes, sc) {
				scopes = append(scopes, sc)
			}
		}

		units = append(units, unitEval{unit: u, scopes: held, facts: facts, doc: doc})
	}

	return units, scopes, nil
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
	source := c.Source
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

// recheck sets the State of each gate, as the State type says. A gate whose
// CheckedWith is the engine version and the schema version of this build is
// valid. Each other gate is checked again with the engine, and a diagnostic
// makes it invalid. It returns the diagnostic of each invalid gate, or the
// error of an engine that cannot check.
func (s *Service) recheck(ctx context.Context, gates []Gate) (map[PolicyID]string, error) {
	current := CheckedWith{Engine: s.engine.Version(), Schema: stateWriteSchema()}
	invalid := map[PolicyID]string{}

	for i := range gates {
		g := &gates[i]
		g.State = StateValid

		if g.CheckedWith == current {
			continue
		}

		diags, err := s.engine.Check(ctx, Schema{Version: stateWriteSchema(), PathSets: nil}, []Policy{gatePolicy(g)})
		if err != nil {
			return nil, fmt.Errorf("%w: check gate %s: %w", ErrUnavailable, g.PolicyID(), err)
		}

		if len(diags) > 0 {
			g.State = StateInvalid
			invalid[g.PolicyID()] = cleanText(diags[0].Message)
		}
	}

	return invalid, nil
}

// gatePolicy returns the policy that the engine takes for g.
func gatePolicy(g *Gate) Policy {
	return Policy{
		ID: g.PolicyID(), Version: g.Version, Kind: PolicyGate, Point: g.DecisionPoint,
		Condition: g.Condition, Unless: g.Unless, Text: "",
	}
}

// askEngine gives each unit its answer. It returns the answers in the order
// of the units, or the error of the engine, which fails the write closed. It
// asks nothing when no valid gate exists.
func (s *Service) askEngine(ctx context.Context, c Change, units []unitEval, gates []Gate) ([]Answer, error) {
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
			Action: string(PointStateWrite), Resource: units[i].unit, Facts: &f, Access: nil,
		})
	}

	set := PolicySet{Schema: Schema{Version: stateWriteSchema(), PathSets: nil}, Policies: policies}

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
	}

	return answers, nil
}

// hasEnforcedGate reports whether a valid gate in enforce mode exists. An
// engine that does not answer matters only then.
func hasEnforcedGate(gates []Gate) bool {
	return slices.ContainsFunc(gates, func(g Gate) bool { return g.Mode == ModeEnforce && g.State == StateValid })
}

// unitResult evaluates the gates for unit i from its answer.
func (r *stateWriteRun) unitResult(i int) (UnitResult, *unitEffect) {
	u := &r.units[i]

	digest, err := digestOf(u.doc)
	if err != nil {
		digest = ""
	}

	res := UnitResult{
		Unit: UnitRef{Object: u.unit}, Facts: u.facts, Digest: digest, Gates: []PolicyResult{}, Result: ResultAllow,
	}
	eff := &unitEffect{denies: nil, errs: nil, approvals: nil, warns: nil, blocked: false}

	var answer *Answer
	if r.engineErr == nil {
		answer = &r.answers[i]
	}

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
		matched := r.gateResult(&pr, g, u, answer)

		if g.Mode == ModeEnforce {
			r.enforce(&pr, g, u, eff, matched)
		}

		res.Gates = append(res.Gates, pr)
	}

	res.Result = eff.result()
	if r.engineErr != nil && hasEnforcedGate(r.gates) {
		res.Result = ResultError
	}

	return res, eff
}

// missingState applies only to a failed read. A write with no state
// comparison has no read failure. A reason alone cannot prove encryption.
// With no answer (an engine error) no gate is known to be independent of the
// state facts, so each enforced gate fails.
func (r *stateWriteRun) missingState(u *unitEval, answer *Answer, g *Gate) string {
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
func (r *stateWriteRun) gateResult(pr *PolicyResult, g *Gate, u *unitEval, answer *Answer) bool {
	switch {
	case g.State != StateValid:
		pr.Error = true
		pr.Diagnostic = firstNonEmpty(r.invalid[pr.Policy], "the gate failed its last check and is not valid")
	case r.engineErr != nil:
		pr.Error, pr.Diagnostic = true, cleanText(r.engineErr.Error())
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

// newPolicyResult returns the empty result of gate g.
func newPolicyResult(g *Gate) PolicyResult {
	return PolicyResult{
		Policy: g.PolicyID(), Version: g.Version, Mode: g.Mode, Outcome: g.Outcome, Matched: false,
		Error: false, Diagnostic: "", Skipped: false, BrokenBy: "", Message: "",
	}
}

// readAnswer sets the match and the error of pr from the answer.
func (r *stateWriteRun) readAnswer(pr *PolicyResult, answer *Answer) {
	for _, d := range answer.Diagnostics {
		if d.Policy == pr.Policy {
			pr.Error, pr.Diagnostic = true, cleanText(d.Message)
		}
	}

	if !pr.Error && slices.Contains(answer.Matched, pr.Policy) {
		pr.Matched = true
	}
}

// enforce adds the effect of the enforced gate g to eff.
// matched is true when the engine matched the gate before its message failed
// to render.
func (r *stateWriteRun) enforce(pr *PolicyResult, g *Gate, u *unitEval, eff *unitEffect, matched bool) {
	switch {
	case pr.Error && g.OnError == OnErrorSkip:
		pr.Skipped = true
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
func (r *stateWriteRun) applyOutcome(pr *PolicyResult, u *unitEval, eff *unitEffect) {
	switch pr.Outcome {
	case OutcomeDeny:
		eff.denies = append(eff.denies, firstNonEmpty(pr.Message, "the gate "+pr.Policy.String()+" denies the write"))
	case OutcomeWarn:
		eff.warns = append(
			eff.warns,
			firstNonEmpty(pr.Message, "the gate "+pr.Policy.String()+" warns about the write"),
		)
	default:
		r.requireApproval(pr, u, eff)
	}
}

// requireApproval adds the requirement of an approval outcome. A CLI cannot
// wait for it, so the message tells the person what to do.
func (r *stateWriteRun) requireApproval(pr *PolicyResult, u *unitEval, eff *unitEffect) {
	id, ok := pr.Outcome.Rule()
	rule, found := r.findRule(u, id)

	// Defense in depth: the store refuses a gate whose approval rule does
	// not resolve. This check stays so that a row from another version, or
	// a restored row, still fails closed.
	if !ok || !found {
		pr.Error, pr.Matched = true, false
		pr.Diagnostic = "the approval rule " + string(pr.Outcome) + " does not exist for the unit"
		eff.blocked = true
		eff.errs = append(eff.errs, "the gate "+pr.Policy.String()+" failed: "+pr.Diagnostic)

		return
	}

	req := requirementOfRule(*rule, r.policy.ruleApprovers(rule.Approvers))

	if !slices.ContainsFunc(r.requires, func(x Requirement) bool { return x.Name == req.Name }) {
		r.requires = append(r.requires, req)
	}

	// A rule that nobody can meet denies at once: it does not wait for an
	// approval that never arrives.
	if req.Approvers.NamesNobody() {
		eff.denies = append(eff.denies, fmt.Sprintf(
			"%s The write needs approval by rule %s, but no approver can meet it, "+
				"so the server denies the write to %s.",
			firstNonEmpty(pr.Message, "The gate "+pr.Policy.String()+" matches."), id, u.unit,
		))

		return
	}

	eff.approvals = append(eff.approvals, fmt.Sprintf(
		"%s The write needs approval by rule %s. A write from a CLI cannot wait for approval, "+
			"so the server refuses the write to %s.",
		firstNonEmpty(pr.Message, "The gate "+pr.Policy.String()+" matches."), id, u.unit,
	))
}

// findRule returns the approval rule id of the scopes of the unit.
func (r *stateWriteRun) findRule(u *unitEval, id ID) (*ApprovalRule, bool) {
	for i := range r.cfg.ApprovalRules {
		if rule := &r.cfg.ApprovalRules[i]; rule.ID == id && slices.Contains(u.scopes, rule.Scope) {
			return rule, true
		}
	}

	return nil, false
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

		if stateFactUnavailable(doc, path) {
			return "unavailable"
		}

		return factText(v)
	})

	if failed != "" {
		return "", fmt.Errorf("%w: %q", errUnknownFact, failed)
	}

	return out, nil
}

// stateFactUnavailable returns true when path names a state fact other than
// state.available and the server read no state. The zero value of such a fact
// is not a count, so a message must not show it as one.
func stateFactUnavailable(doc map[string]any, path string) bool {
	group, field, ok := strings.Cut(path, ".")
	if !ok || Group(group) != GroupState || field == "available" {
		return false
	}

	v, _ := lookup(doc, string(GroupState)+".available")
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

// breakGlassKey checks the break-glass of c and returns the key of its pass
// and true, or false when c sets no break-glass. A pass ID that is not valid,
// a change of more than one unit and a holder that is not the stable ID of a
// person are a *RefusalError of the kind ErrInvalid: the input of the client
// is bad. It returns ErrUnavailable when no store is wired, so that nothing
// reads the configuration and no pass is used. A change that names its unit by
// name, as each tool adapter does, gets the stable ID from the unit source.
func (s *Service) breakGlassKey(ctx context.Context, c Change) (BreakGlassKey, bool, error) {
	if c.BreakGlass == "" {
		return noBreakGlassKey(), false, nil
	}

	// Boundary check of the pass ID, by allowlist. The ID goes into the
	// decision record and into a store query, so any other text is refused
	// before any store call. Defense in depth: the HTTP adapter reads the
	// header as it is and the store reads the ID by a placeholder; this check
	// does not rely on either.
	if err := CheckPassID(c.BreakGlass); err != nil {
		return noBreakGlassKey(), false, breakGlassRefusal(err)
	}

	if _, ok := s.breakGlass.(unwiredBreakGlassStore); ok {
		return noBreakGlassKey(), false, fmt.Errorf(
			"%w: a break-glass for a gate in error needs a pass store, and none is wired", ErrUnavailable,
		)
	}

	if len(c.Units) != 1 {
		return noBreakGlassKey(), false, breakGlassRefusal(fmt.Errorf(
			"%w: a break-glass names exactly one unit, not %d", ErrInvalid, len(c.Units),
		))
	}

	// A pass is for a person only: the issue route gives one to a person in
	// a session, and the pass names the stable ID of that person. Defense in
	// depth: the store matches the holder of the row too; this check stays
	// so that a service, an agent or a principal with no record never
	// reaches the store with a pass.
	if c.Subject.Kind != PrincipalPerson || c.Subject.PrincipalID == "" {
		return noBreakGlassKey(), false, breakGlassRefusal(fmt.Errorf(
			"%w: only a person with a principal record can use a break-glass pass", ErrInvalid,
		))
	}

	unit, err := s.stableUnit(ctx, c.Units[0])
	if err != nil {
		return noBreakGlassKey(), false, err
	}

	key, err := NewBreakGlassKey(c.Subject.PrincipalID, unit, c.Operation)
	if err != nil {
		return noBreakGlassKey(), false, breakGlassRefusal(err)
	}

	return key, true, nil
}

// stableUnit returns unit with its stable ID. A unit that the source does not
// know, or knows with no ID, is a *RefusalError of the kind ErrInvalid: no pass
// is for such a unit.
func (s *Service) stableUnit(ctx context.Context, unit identity.Object) (identity.Object, error) {
	if unit.UnitID() != "" {
		return unit, nil
	}

	read, err := s.unitOf(ctx, unit)
	if err != nil {
		return identity.Object{}, fmt.Errorf("stable ID of %s: %w", unit, err)
	}

	// An unknown unit has no ID in the read.
	if read.info.ID == "" {
		return identity.Object{}, breakGlassRefusal(fmt.Errorf(
			"%w: a break-glass pass is for a unit with a stable ID, and %s has none", ErrInvalid, unit,
		))
	}

	return unit.WithUnitID(read.info.ID), nil
}

// breakGlassRefusal returns the refusal of a bad break-glass input. It has no
// record: the input is refused before any evaluation.
func breakGlassRefusal(err error) error {
	return &RefusalError{
		Err: err, Record: "",
		Messages: []string{"The break-glass pass of the request is not valid, so the write is refused."},
		Job:      nil,
	}
}

// applyBreakGlass passes the gates in error of the run when the change sets
// a break-glass and the pass of the change is valid for key. It uses the pass
// last, after each other check, and only when a gate in error is the sole
// reason of the refusal. A deny, an approval and an engine failure never
// pass. It returns true when the store used the pass: the store then stored
// rec, which names the pass, in the transaction of the use. It returns false
// when no pass was used: the caller stores rec. The refusal of the run says
// whether the write passes.
//
// Defense in depth: this function checks the refusal, onlyErrors, the key,
// the ID, the namespace and the window of the pass itself, in the
// transaction of the use. It does not rely on the decision above it or on the
// store, because a store that skips a check must not pass a deny or a pass of
// another holder, unit or operation. The error kind check stays so that a new
// caller cannot pass an engine failure or a deny.
func (r *stateWriteRun) applyBreakGlass(ctx context.Context, rec *Record, key BreakGlassKey) bool {
	if r.refusal == nil || !r.onlyErrors || !errors.Is(r.refusal.Err, ErrRuleFailed) {
		return false
	}

	passed := passedRecord(*rec, r.change.BreakGlass)
	// The time of the use is the time of the record: the store checks the
	// window of the pass at rec.At.
	check := r.passCheck(key, rec)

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

// finalInError is true when rec holds a final gate of the installation in
// error. Only a pass that passes such a gate lets the write through.
func (r *stateWriteRun) finalInError(rec *Record) bool {
	return slices.ContainsFunc(rec.GatesInError(), func(id PolicyID) bool {
		// A gate that the configuration of the run does not hold is read as a
		// final gate: the write then needs the stricter pass.
		i := slices.IndexFunc(r.gates, func(g Gate) bool { return g.PolicyID() == id })

		return id.Scope.Level() == LevelInstallation && (i < 0 || r.gates[i].Final)
	})
}

// GatesInError returns the gates in enforce mode whose error stops the write
// of r: the gates that a break-glass pass passes. Each gate is there once.
func (r *Record) GatesInError() []PolicyID {
	var out []PolicyID

	for i := range r.Units {
		for j := range r.Units[i].Gates {
			g := &r.Units[i].Gates[j]
			if g.Mode == ModeEnforce && g.Error && !g.Skipped && !slices.Contains(out, g.Policy) {
				out = append(out, g.Policy)
			}
		}
	}

	return out
}

// passCheck returns the check of a pass that a store found for the pass of the
// change, for key, at the time of the use, which is the time of rec.
func (r *stateWriteRun) passCheck(key BreakGlassKey, rec *Record) func(BreakGlassPass) error {
	id, ns, at, final := r.change.BreakGlass, rec.Namespace, rec.At, r.finalInError(rec)

	return func(p BreakGlassPass) error {
		if p.ID() != id || p.Key() != key || p.Key().Namespace != ns || !p.ValidAt(at) {
			return fmt.Errorf("%w: the store found a pass that is not for this change or is not valid",
				ErrUnavailable)
		}

		// The issue checks the action for the final gates that were in error
		// then. Defense in depth: this check reads the gates of this write, so
		// a final gate that errs only now does not pass with a pass that never
		// met that action. It does not rely on the issue.
		if final && !p.PassesFinal() {
			return fmt.Errorf("%w: the pass does not pass a final gate of the installation", ErrFinal)
		}

		return nil
	}
}

// refuseBreakGlass keeps the refusal of the run for a pass that is not found,
// with a message, and replaces it with a refusal of the kind ErrUnavailable
// for any other error of the pass.
func (r *stateWriteRun) refuseBreakGlass(err error) {
	if errors.Is(err, ErrNotFound) {
		r.refusal.Messages = append(r.refusal.Messages, "No valid break-glass pass: it is missing, used or expired.")

		return
	}

	if errors.Is(err, ErrFinal) {
		r.refusal.Messages = append(r.refusal.Messages,
			"The break-glass pass does not pass a final gate of the installation. The pass is not used.")

		return
	}

	r.refusal = &RefusalError{
		Err: fmt.Errorf("%w: break-glass pass: %w", ErrUnavailable, err), Record: "",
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
			if u.Gates[j].Error && !u.Gates[j].Skipped {
				u.Gates[j].BrokenBy = id
			}
		}

		out.Units[i] = u
	}

	out.BreakGlass = id
	out.Result = ResultWarn
	out.Warnings = append(slices.Clone(rec.Warnings), "a break-glass pass let the write through a gate in error")

	return out
}
