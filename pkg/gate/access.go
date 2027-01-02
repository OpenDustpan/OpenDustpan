package gate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// unknownAuthAgeSeconds is the authentication age of a subject whose time of
// authentication is not known. It is 100 years, so a limit that asks for a
// recent authentication forbids the call: an unknown age is never recent.
const unknownAuthAgeSeconds = 100 * 365 * 24 * 3600

// accessSchema returns the version of the access schema that this package
// evaluates.
func accessSchema() SchemaVersion {
	return SchemaVersion{Subject: SchemaAccess, Major: 1, Minor: 1}
}

// recording says whether a refusal of a limit gets a decision record.
type recording int

const (
	recordRefusal recording = iota
	recordNothing
)

// limitCheck is one evaluation of the access limits of one call.
type limitCheck struct {
	subject Subject
	call    AccessCall
	// resource is the object of the call with its current name.
	resource identity.Object
	facts    AccessFacts
	limits   []AccessLimit
	answer   Answer
	// probe marks a question that refuses nothing: it gets no record.
	probe bool
}

// limitVerdict is what the answer of the engine says about the limits.
type limitVerdict struct {
	results   []PolicyResult
	messages  []string
	forbidden bool
	failed    bool
}

// limitsOf returns the collection of the object of call, empty for none, and
// the access limits of the scopes that hold the object.
func (s *Service) limitsOf(ctx context.Context, call AccessCall) (collection.Name, []AccessLimit, error) {
	var (
		coll collection.Name
		err  error
	)

	if call.Object.IsUnit() {
		if coll, err = s.collectionOf(ctx, call.Object); err != nil {
			return "", nil, fmt.Errorf("access limits of %s: %w", call.Action, err)
		}
	}

	chain, err := ObjectChain(call.Object, coll)
	if err != nil {
		return "", nil, fmt.Errorf("access limits of %s: %w", call.Action, err)
	}

	cfg, err := s.snapshot(ctx, chain)
	if err != nil {
		return "", nil, fmt.Errorf("access limits of %s: %w: %w", call.Action, ErrUnavailable, err)
	}

	return coll, cfg.AccessLimits, nil
}

// hasLimits reports whether an access limit covers the object of call.
func (s *Service) hasLimits(ctx context.Context, call AccessCall) (bool, error) {
	_, limits, err := s.limitsOf(ctx, call)

	return len(limits) > 0, err
}

// checkLimits evaluates the access limits of the scopes of the object of
// call, after the grants allowed it.
func (s *Service) checkLimits(ctx context.Context, subject Subject, call AccessCall, how recording) error {
	coll, limits, err := s.limitsOf(ctx, call)
	if err != nil {
		return err
	}

	if subject.Housekeeping {
		limits = s.namingServer(ctx, limits)
	}

	if len(limits) == 0 {
		return nil
	}

	// The unit facts are empty for an object that is not a unit.
	var labels []string

	resource := call.Object

	if call.Object.IsUnit() {
		if labels, err = s.labelsOf(ctx, call.Object); err != nil {
			return fmt.Errorf("access limits of %s: %w", call.Action, err)
		}

		if resource, err = s.currentUnit(ctx, call.Object); err != nil {
			return fmt.Errorf("access limits of %s: %w", call.Action, err)
		}
	}

	lc := limitCheck{
		subject:  subject,
		call:     call,
		probe:    how == recordNothing,
		resource: resource,
		limits:   limits,
		answer:   Answer{RequestID: "", Matched: nil, Diagnostics: nil, StateIndependent: nil, Unchecked: nil},
		facts: AccessFacts{
			Schema:         accessSchema(),
			Principal:      PrincipalFacts{Kind: subject.Kind, Credential: subject.Credential},
			AuthAgeSeconds: s.authAge(subject),
			Unit:           AccessUnitFacts{Collection: coll.String(), Labels: labels},
			Ref:            "",
			RefProtected:   false,
			EventSource:    "",
		},
	}
	if subject.Credential == CredentialJobToken && subject.Job != nil {
		lc.facts.Ref = subject.Job.Ref
		lc.facts.RefProtected = subject.Job.RefProtected
		lc.facts.EventSource = subject.Job.EventSource
	}

	if askErr := s.askLimits(ctx, &lc); askErr != nil {
		return askErr
	}

	return s.refuseLimits(ctx, &lc)
}

// namingServer returns the limits that name the credential kind of the server.
// Only they hold for the housekeeping of the server, so that a limit that
// somebody wrote for people and tokens does not stop it by surprise. A limit
// that the engine cannot read or refuses stays: the evaluation then fails
// closed, as it does for each other caller.
func (s *Service) namingServer(ctx context.Context, limits []AccessLimit) []AccessLimit {
	out := make([]AccessLimit, 0, len(limits))

	for i := range limits {
		named, err := s.engine.LimitNamesServer(ctx, limits[i].Policy)
		if err != nil || named || s.refusedByEngine(ctx, limits[i]) {
			out = append(out, limits[i])
		}
	}

	return out
}

// refusedByEngine reports whether the engine refuses the text of l, or gives no
// answer about it.
func (s *Service) refusedByEngine(ctx context.Context, l AccessLimit) bool {
	diags, err := s.engine.Check(ctx, Schema{Version: accessSchema(), PathSets: nil}, []Policy{accessLimitPolicy(l)})

	return err != nil || len(diags) > 0
}

// refusePrincipal refuses a call on an object that a limit covers, for a
// principal that the policies cannot name. Nobody can know what the limit says
// about it, so the call fails closed. It writes the same record as a refusal by
// a limit, with each limit of the object in error.
func (s *Service) refusePrincipal(ctx context.Context, call AccessCall, how recording) error {
	coll, limits, err := s.limitsOf(ctx, call)
	if err != nil {
		return err
	}

	// The record names a unit by its current reference, like each other refusal.
	resource := call.Object

	if call.Object.IsUnit() {
		if resource, err = s.currentUnit(ctx, call.Object); err != nil {
			return fmt.Errorf("access limits of %s: %w", call.Action, err)
		}
	}

	// The kind and the credential stay empty: they have no name.
	var subject Subject

	subject.ID = call.Principal.Subject

	lc := limitCheck{
		subject: subject, call: call, resource: resource, limits: limits, probe: how == recordNothing,
		answer: Answer{RequestID: "", Matched: nil, Diagnostics: nil, StateIndependent: nil, Unchecked: nil},
		facts: AccessFacts{
			Schema: accessSchema(), Principal: PrincipalFacts{Kind: "", Credential: ""},
			AuthAgeSeconds: s.authAge(subject), Unit: AccessUnitFacts{Collection: coll.String(), Labels: nil},
			Ref: "", RefProtected: false, EventSource: "",
		},
	}

	for i := range limits {
		l := &limits[i]
		lc.answer.Diagnostics = append(lc.answer.Diagnostics, Diagnostic{
			Policy: l.PolicyID(), Message: ErrPrincipalUnsupported.Error(),
		})
	}

	v := lc.verdict()
	v.messages = make([]string, 0, len(limits))

	for i := range limits {
		l := &limits[i]
		v.messages = append(v.messages, "the access limit "+l.PolicyID().String()+
			" covers this object, and the server cannot evaluate a limit for this kind of principal yet")
	}

	return s.refusal(ctx, &lc, &v, ErrLimitPrincipal, ResultError)
}

// askLimits asks the engine about the limits of lc and keeps the answer.
func (s *Service) askLimits(ctx context.Context, lc *limitCheck) error {
	policies := make([]Policy, 0, len(lc.limits))
	for i := range lc.limits {
		l := &lc.limits[i]
		policies = append(policies, Policy{
			ID: l.PolicyID(), Version: l.Version, Kind: PolicyLimit, Point: "", Condition: "", Unless: "",
			Text: l.Policy,
		})
	}

	set := PolicySet{Schema: Schema{Version: accessSchema(), PathSets: nil}, Policies: policies}
	req := Request{
		ID: lc.call.Object.String(), Principal: lc.subject.PolicyPrincipal(), Groups: lc.subject.GroupIDs,
		Action: string(lc.call.Action), Resource: lc.resource, Facts: nil, Access: &lc.facts,
	}

	answers, err := s.engine.Evaluate(ctx, set, []Request{req})
	if err != nil {
		return fmt.Errorf("access limits of %s: %w: %w", lc.call.Action, ErrUnavailable, err)
	}

	if len(answers) != 1 || answers[0].RequestID != req.ID {
		return fmt.Errorf(
			"access limits of %s: %w: the engine answer does not echo the request", lc.call.Action, ErrUnavailable,
		)
	}

	lc.answer = answers[0]

	return nil
}

// verdict reads the answer of the engine for each limit.
func (lc *limitCheck) verdict() limitVerdict {
	v := limitVerdict{results: make([]PolicyResult, 0, len(lc.limits)), messages: nil, forbidden: false, failed: false}

	for i := range lc.limits {
		l := &lc.limits[i]
		pr := PolicyResult{
			Policy:     l.PolicyID(),
			Version:    l.Version,
			Mode:       ModeEnforce,
			Outcome:    OutcomeDeny,
			Final:      false,
			Matched:    false,
			Error:      false,
			Diagnostic: "",
			Unanswered: false,
			Skipped:    false,
			BrokenBy:   "",
			Message:    "",
			Note:       "",
		}

		for _, d := range lc.answer.Diagnostics {
			if d.Policy == pr.Policy {
				pr.Error, pr.Diagnostic, v.failed = true, cleanText(d.Message), true
			}
		}

		if slices.Contains(lc.answer.Matched, pr.Policy) {
			pr.Matched, v.forbidden = true, true
			pr.Message = fmt.Sprintf("the access limit %s forbids %s", pr.Policy, lc.call.Action)
		}

		switch {
		case pr.Matched:
			v.messages = append(v.messages, pr.Message)
		case pr.Error:
			v.messages = append(v.messages, "the access limit "+pr.Policy.String()+" gave an error")
		default:
		}

		v.results = append(v.results, pr)
	}

	return v
}

// refuseLimits turns the answer of the engine into the refusal of a call. It
// returns nil when no limit matched and none gave an error.
func (s *Service) refuseLimits(ctx context.Context, lc *limitCheck) error {
	v := lc.verdict()
	if !v.forbidden && !v.failed {
		return nil
	}

	cause, result := ErrLimited, ResultDeny
	if !v.forbidden {
		cause, result = ErrRuleFailed, ResultError
	}

	return s.refusal(ctx, lc, &v, cause, result)
}

// refusal writes the decision record of a refused call and returns the refusal
// with the kind cause. A probe refuses nothing, so it writes no record.
func (s *Service) refusal(
	ctx context.Context, lc *limitCheck, v *limitVerdict, cause error, result Result,
) error {
	if lc.probe {
		return &RefusalError{Err: cause, Record: "", Messages: v.messages, Job: nil}
	}

	id, err := s.noteLimitRefusal(ctx, lc, v, result)
	if err != nil {
		// Fail closed: a refusal that cannot be recorded still refuses.
		s.log.ErrorContext(ctx, "write the access refusal record", slog.String("error", err.Error()))
	}

	return &RefusalError{Err: cause, Record: id, Messages: v.messages, Job: nil}
}

// noteLimitRefusal writes the decision record of a refused call. Refusals of
// one subject, action and limit within AccessRefusalWindow share a record.
func (s *Service) noteLimitRefusal(
	ctx context.Context,
	lc *limitCheck,
	v *limitVerdict,
	result Result,
) (RecordID, error) {
	digest, err := digestOf(lc.facts)
	if err != nil {
		return "", err
	}

	at := s.now()
	rec := Record{
		ID: NewRecordID(), Point: "", Change: ChangeRef{Kind: ChangeAccess, ID: ""},
		Namespace: recordNamespace(lc.call.Object), At: at, Subject: lc.subject.ID,
		SubjectID: lc.subject.PrincipalID, Schema: accessSchema(), PathSets: nil, Units: nil,
		Requirements: nil, Warnings: nil, AutoApply: false, Controls: nil, BreakGlass: "", Result: result,
		OnlyGateErrors: false,
		Action:         string(lc.call.Action), Access: nil, Count: 1, LastAt: at,
	}

	if lc.call.Object.IsUnit() {
		var empty Facts

		empty.Schema = accessSchema()
		rec.Units = []UnitResult{{
			Unit: UnitRef{Object: lc.resource}, UnitID: lc.resource.UnitID(),
			Facts: empty, Digest: digest, Gates: v.results, Cause: "", Result: result,
		}}
	} else {
		rec.Access = &AccessRefusal{Object: lc.call.Object.String(), Digest: digest, Limits: v.results}
	}

	// A record of the installation takes the zero fence: no namespace holds it.
	var fence namespace.Fence

	if rec.Namespace != audit.ServerScope {
		var err error

		fence, err = s.fences.Fence(ctx, rec.Namespace)

		// The call can name a namespace that does not exist, for example in its
		// create. No namespace can hold the record then, so the installation holds
		// it, and the record keeps the name in its object.
		if errors.Is(err, ErrNotFound) {
			var none namespace.Fence

			rec.Namespace, fence, err = audit.ServerScope, none, nil
		}

		if err != nil {
			return "", fmt.Errorf("fence of %s: %w", rec.Namespace, err)
		}
	}

	return s.store.Records().NoteRefusal(ctx, rec, AccessRefusalWindow, fence)
}

// recordNamespace returns the namespace of the record of a refused call on obj:
// its namespace, or audit.ServerScope for an object of the installation.
func recordNamespace(obj identity.Object) namespace.Name {
	if ns := obj.Namespace(); ns != "" {
		return ns
	}

	return audit.ServerScope
}

// authAge returns the authentication age of subject in whole seconds.
func (s *Service) authAge(subject Subject) int64 {
	if subject.AuthAt.IsZero() {
		return unknownAuthAgeSeconds
	}

	return max(int64(s.now().Sub(subject.AuthAt).Seconds()), 0)
}

// factMemoKey is the context key of the factMemo of one call.
type factMemoKey struct{}

// factMemo keeps the unit facts and the gate configuration that one call
// read, so a call that checks the limits and then the gates reads each one
// once, and both checks see the same rows. It lives for one call only, so it
// never serves a stale value to a later call. It keeps no failed read: a
// store error refuses the call, and nothing reads the value again after it.
type factMemo struct {
	mu    sync.Mutex
	units map[string]unitRead
	// configs holds the configuration of each list of scopes that the call
	// read. A call reads one or two lists, so a slice is enough.
	configs []configRead
}

// unitRead is one read of the facts of a unit. known is false for a unit
// that the source does not know.
type unitRead struct {
	info  UnitInfo
	known bool
}

// configRead is one read of the configuration of a list of scopes. The list
// compares by value, so the stable ID of a unit scope is part of the match.
type configRead struct {
	scopes []Scope
	cfg    Config
}

// withFactMemo returns ctx with a new factMemo.
func withFactMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, factMemoKey{}, &factMemo{
		mu: sync.Mutex{}, units: map[string]unitRead{}, configs: nil,
	})
}

// memoOf returns the factMemo of ctx, or nil.
func memoOf(ctx context.Context) *factMemo {
	m, ok := ctx.Value(factMemoKey{}).(*factMemo)
	if !ok {
		return nil
	}

	return m
}

// snapshot returns the configuration of scopes from the memo or from the
// store. It returns the error of the store as it is. Each caller gets its own
// copy of the lists, so a caller that changes a list does not change the
// configuration of the other check.
func (s *Service) snapshot(ctx context.Context, scopes []Scope) (Config, error) {
	m := memoOf(ctx)
	if m != nil {
		m.mu.Lock()

		for i := range m.configs {
			if slices.Equal(m.configs[i].scopes, scopes) {
				cfg := cloneConfig(m.configs[i].cfg)
				m.mu.Unlock()

				return cfg, nil
			}
		}

		m.mu.Unlock()
	}

	cfg, err := s.store.Snapshot(ctx, scopes)
	if err != nil {
		return Config{}, err
	}

	if m != nil {
		m.mu.Lock()
		m.configs = append(m.configs, configRead{scopes: slices.Clone(scopes), cfg: cloneConfig(cfg)})
		m.mu.Unlock()
	}

	return cfg, nil
}

// cloneConfig returns a copy of cfg with lists of its own.
func cloneConfig(cfg Config) Config {
	return Config{
		Gates: slices.Clone(cfg.Gates), AccessLimits: slices.Clone(cfg.AccessLimits),
		ApprovalRules: slices.Clone(cfg.ApprovalRules), OwnershipRules: slices.Clone(cfg.OwnershipRules),
		PathSets: slices.Clone(cfg.PathSets), ApprovalDefaults: slices.Clone(cfg.ApprovalDefaults),
		CarryOver: slices.Clone(cfg.CarryOver),
	}
}

// unitOf reads the facts of unit from the memo or from the source. It returns
// known false for a unit that the source does not know, and the error of the
// source wrapped with ErrUnavailable. A unit that the source does not know
// stays unknown for the call, so a lenient read of it never hides it from a
// strict read in the same call.
func (s *Service) unitOf(ctx context.Context, unit identity.Object) (unitRead, error) {
	m := memoOf(ctx)
	if m != nil {
		m.mu.Lock()
		read, ok := m.units[memoKey(unit)]
		m.mu.Unlock()

		if ok {
			return cloneUnitRead(read), nil
		}
	}

	info, err := s.units.Unit(ctx, unit)

	var read unitRead

	switch {
	case errors.Is(err, ErrNotFound):
		read = unitRead{info: UnitInfo{Current: identity.Object{}, Collection: "", Labels: []string{}}, known: false}
	case err != nil:
		return unitRead{}, fmt.Errorf("%w: facts of %s: %w", ErrUnavailable, unit, err)
	case !answersFor(info.Current, unit):
		return unitRead{}, fmt.Errorf("%w: the unit source gave another unit for %s", ErrUnavailable, unit)
	default:
		if info.Labels == nil {
			info.Labels = []string{}
		}

		read = unitRead{info: info, known: true}
	}

	if m != nil {
		m.mu.Lock()
		m.units[memoKey(unit)] = cloneUnitRead(read)
		m.mu.Unlock()
	}

	return read, nil
}

// memoKey returns the key of unit in the memo. The stable ID is part of it: a
// unit that got another name and a new unit with the old name are two units.
func memoKey(unit identity.Object) string {
	return unit.String() + "\x00" + unit.UnitID()
}

// answersFor reports whether current, the current reference that a source gave,
// is the unit that the caller named: the same namespace and tool, and the same
// stable ID. The name can then differ, because the unit can have a new name. A
// caller with no stable ID named the unit by its name, so the name must be the
// same. A current reference with no stable ID is no unit.
//
// Defense in depth: the source finds the unit by the same values. This check stays
// so that a source that gives no reference or another unit refuses the call.
func answersFor(current, unit identity.Object) bool {
	if current.UnitID() == "" || current.Namespace() != unit.Namespace() || current.Tool() != unit.Tool() {
		return false
	}

	if unit.UnitID() == "" {
		return current.UnitName() == unit.UnitName()
	}

	return current.UnitID() == unit.UnitID()
}

// currentUnit returns unit with its current name. An access limit can name a unit,
// and a caller can hold the name from before a rename. A unit that the source does
// not know keeps the name of the caller.
func (s *Service) currentUnit(ctx context.Context, unit identity.Object) (identity.Object, error) {
	read, err := s.unitOf(ctx, unit)
	if err != nil {
		return identity.Object{}, fmt.Errorf("current name of %s: %w", unit, err)
	}

	if !read.known {
		return unit, nil
	}

	return read.info.Current, nil
}

// cloneUnitRead returns a copy of r with a label list of its own.
func cloneUnitRead(r unitRead) unitRead {
	r.info.Labels = slices.Clone(r.info.Labels)

	return r
}

// collectionOf returns the collection of unit, or the empty name for a unit
// in no collection and for a unit that the source does not know.
func (s *Service) collectionOf(ctx context.Context, unit identity.Object) (collection.Name, error) {
	read, err := s.unitOf(ctx, unit)
	if err != nil {
		return "", fmt.Errorf("collection of %s: %w", unit, err)
	}

	return read.info.Collection, nil
}

// labelsOf returns the labels of unit, or none for an unknown unit.
func (s *Service) labelsOf(ctx context.Context, unit identity.Object) ([]string, error) {
	read, err := s.unitOf(ctx, unit)
	if err != nil {
		return nil, fmt.Errorf("labels of %s: %w", unit, err)
	}

	return read.info.Labels, nil
}

// labelsOfKnown returns the labels of a unit that must exist. A unit that the
// source does not know fails closed with ErrUnavailable, and never reads as a
// unit with no labels.
func (s *Service) labelsOfKnown(ctx context.Context, unit identity.Object) ([]string, error) {
	read, err := s.unitOf(ctx, unit)
	if err != nil {
		return nil, fmt.Errorf("labels of %s: %w", unit, err)
	}

	if !read.known {
		return nil, fmt.Errorf("%w: labels of %s: %w", ErrUnavailable, unit, ErrNotFound)
	}

	return read.info.Labels, nil
}

// stableIDOf returns the stable ID of unit: the ID that the source keeps for
// it, or the ID of the reference when the source gives none. It is empty when
// neither has one. A reference with the ID of another unit fails closed with
// ErrUnavailable.
func (s *Service) stableIDOf(ctx context.Context, unit identity.Object) (string, error) {
	read, err := s.unitOf(ctx, unit)
	if err != nil {
		return "", fmt.Errorf("stable ID of %s: %w", unit, err)
	}

	return oneStableID(read.info.Current, unit)
}

// oneStableID returns the stable ID of current, the reference that the source
// gave for unit, or the ID of unit when current has none.
//
// Defense in depth: answersFor refuses another ID at the read, and the source
// looks a unit up by its ID. This check relies on neither, so that no caller can
// bind a decision record or a pass to another unit.
func oneStableID(current, unit identity.Object) (string, error) {
	known, named := current.UnitID(), unit.UnitID()
	if known != "" && named != "" && known != named {
		return "", fmt.Errorf("%w: the source gave another unit for %s", ErrUnavailable, unit)
	}

	return firstNonEmpty(known, named), nil
}

// digestOf returns the SHA-256 of the JSON form of doc, in lowercase hex.
func digestOf(doc any) (string, error) {
	b, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("%w: fact document: %w", ErrInvalid, err)
	}

	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:]), nil
}

// cleanText removes the line breaks and the other control characters of s,
// so that a text from a gate or the engine is safe in a header, a log line
// and a one-line error.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}

		return r
	}, s)
}

// firstNonEmpty returns the first argument that is not empty.
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// sameNamespaceFence reports whether f belongs to ns. A record is written
// only with the fence of its own namespace.
func sameNamespaceFence(f namespace.Fence, ns namespace.Name) bool {
	return f.Namespace == ns
}
