// Package gatepasssvc issues the break-glass passes of the gates in error. A
// person whose state write a gate in error refused gets a pass for one write
// of the same unit and the same operation kind. The gate service uses the
// pass at the next write.
package gatepasssvc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

var (
	// ErrMissingDependency reports a Config without a required port.
	ErrMissingDependency = errors.New("missing dependency")
	// ErrSignInRequired reports a caller that is not a person in a console
	// session. An access token, an agent and a service never get a pass.
	ErrSignInRequired = errors.New("a break-glass pass needs a person with a console session: sign in to the console")
	// ErrStaleSignIn reports a console session whose sign-in is older than the
	// fresh authentication window.
	ErrStaleSignIn = errors.New("the sign-in of this console session is too old for a break-glass pass: sign in again")
	// ErrNotInError reports a record of a write that no pass can let through:
	// a gate denied the write or asked for an approval, no gate in error
	// refused it, or the record does not name the unit by its stable ID.
	ErrNotInError = errors.New("only gates in error can be passed, and they did not refuse this write alone")
	// ErrFinalGate reports a caller that may not break a final gate of the
	// installation. It comes with identity.ErrDenied.
	ErrFinalGate = errors.New("a final gate of the installation is in error: a break-glass pass for it needs " +
		string(identity.ActionInstallationBreakGateError))
)

// Records reads one decision record. gate.Records implements it.
type Records interface {
	// Get returns the record id of ns, or gate.ErrNotFound for an unknown ID
	// and for a record of another namespace.
	Get(ctx context.Context, ns namespace.Name, id gate.RecordID) (gate.Record, error)
}

// Issuer keeps a new pass. gate.BreakGlassStore implements it.
type Issuer interface {
	// IssueBreakGlassPass keeps pass and appends e in one transaction that
	// checks fence. See gate.BreakGlassStore.
	IssueBreakGlassPass(ctx context.Context, pass gate.BreakGlassPass, fence namespace.Fence, e audit.Entry) error
}

// SessionPolicy gives the session policy of the installation.
type SessionPolicy interface {
	Policy(ctx context.Context) (session.Policy, error)
}

// Config holds the ports of a Service. Each field except Sessions and Now is
// required.
type Config struct {
	Records    Records
	Passes     Issuer
	Subjects   gate.SubjectSource
	Fences     gate.FenceSource
	Authorizer identity.Authorizer
	// Sessions gives the fresh authentication window. Nil means the default
	// window.
	Sessions SessionPolicy
	// Now is the clock, and time.Now when nil.
	Now func() time.Time
}

// Service issues break-glass passes.
type Service struct {
	records  Records
	passes   Issuer
	subjects gate.SubjectSource
	fences   gate.FenceSource
	authz    identity.Authorizer
	sessions SessionPolicy
	now      func() time.Time
}

// New returns a Service, or ErrMissingDependency when a required port is nil.
func New(cfg Config) (*Service, error) {
	if cfg.Records == nil || cfg.Passes == nil || cfg.Subjects == nil || cfg.Fences == nil ||
		cfg.Authorizer == nil {
		return nil, fmt.Errorf("%w: the break-glass pass service needs each port", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &Service{
		records: cfg.Records, passes: cfg.Passes, subjects: cfg.Subjects, fences: cfg.Fences,
		authz: cfg.Authorizer, sessions: cfg.Sessions, now: now,
	}, nil
}

// Request asks for one pass.
type Request struct {
	// Principal is the caller.
	Principal identity.Principal
	// Namespace is the namespace of the decision record.
	Namespace namespace.Name
	// Record is the ID of the decision record of the refused write.
	Record string
	// Reason says why the write must go on.
	Reason string
	// Entry holds the facts of the request for the audit entry: the subject,
	// the client and the channel. The service sets the other fields.
	Entry audit.Entry
}

// Issued is a new pass with the unit that it is for.
type Issued struct {
	Pass gate.BreakGlassPass
	// Unit names the unit at the time of the refused write.
	Unit identity.Object
}

// Issue gives the caller a pass for the write that the record names, and
// writes the audit entry of the issue in the same transaction.
//
// It returns gate.ErrInvalid for a record ID, a namespace or a reason that is
// not valid, ErrSignInRequired for a caller that is not a person in a console
// session, identity.ErrDenied for a missing action, ErrStaleSignIn for an old
// sign-in, gate.ErrNotFound for a record that does not exist or that is not
// the record of a state write of the caller, ErrNotInError for a write that no
// pass can let through, gate.ErrRecordTooOld for a refusal of more than 24 hours
// ago, gate.ErrPassIssued for a refusal that already gave a pass, and the errors
// of the ports. Each error issues no
// pass.
func (s *Service) Issue(ctx context.Context, req *Request) (Issued, error) {
	var none Issued

	id, err := parse(req)
	if err != nil {
		return none, err
	}

	subject, err := s.person(ctx, req.Principal)
	if err != nil {
		return none, err
	}

	rec, err := s.ownWrite(ctx, req, id, subject)
	if err != nil {
		return none, err
	}

	pass, err := s.newPass(ctx, req, &rec, subject)
	if err != nil {
		return none, err
	}

	fence, err := s.fences.Fence(ctx, req.Namespace)
	if err != nil {
		return none, fmt.Errorf("break-glass pass: fence: %w", err)
	}

	entry := req.Entry
	entry.At = pass.IssuedAt()
	entry.Subject = subject.ID
	entry.PrincipalKind = audit.PrincipalKindPerson

	if err := s.passes.IssueBreakGlassPass(ctx, pass, fence, gate.BreakGlassIssueEntry(entry, pass, rec)); err != nil {
		return none, fmt.Errorf("break-glass pass: %w", err)
	}

	return Issued{Pass: pass, Unit: rec.Units[0].Unit.Object}, nil
}

// parse returns the record ID of req, or gate.ErrInvalid for a record ID, a
// namespace or a reason that is not valid.
//
// Defense in depth: the handler checks the path and the body too, and the
// store takes each value by a placeholder. These checks do not rely on either.
func parse(req *Request) (gate.RecordID, error) {
	id, err := gate.ParseRecordID(req.Record)
	if err != nil {
		return "", err
	}

	if _, err := namespace.ParseName(req.Namespace.String()); err != nil {
		return "", fmt.Errorf("%w: a break-glass pass names a namespace", gate.ErrInvalid)
	}

	if err := gate.CheckBreakGlassReason(req.Reason); err != nil {
		return "", err
	}

	return id, nil
}

// allowed returns nil when the caller of req holds namespace:break-gate-error
// on the namespace and has a fresh sign-in.
//
// Defense in depth: the route checks the action on the namespace of the path
// too. This check stays so that a new caller of the service cannot issue a
// pass with no grant.
func (s *Service) allowed(ctx context.Context, req *Request) error {
	err := s.authz.Authorize(
		ctx, req.Principal, identity.ActionNamespaceBreakGateError, identity.NamespaceObject(req.Namespace),
	)
	if err != nil {
		return fmt.Errorf("break-glass pass: %w", err)
	}

	return s.checkFresh(ctx)
}

// newPass returns the pass for the write of rec. A write that a final gate of
// the installation in error refused also needs
// installation:break-gate-error.
func (s *Service) newPass(
	ctx context.Context, req *Request, rec *gate.Record, subject gate.Subject,
) (gate.BreakGlassPass, error) {
	var none gate.BreakGlassPass

	if err := checkInError(rec); err != nil {
		return none, err
	}

	unit := &rec.Units[0]

	key, err := gate.NewBreakGlassKey(
		subject.PrincipalID, unit.Unit.WithUnitID(unit.UnitID), unit.Facts.Operation.Kind,
	)
	if err != nil {
		return none, fmt.Errorf("%w: %w", ErrNotInError, err)
	}

	// The store keeps milliseconds. A cut to them here makes the pass of the
	// answer the pass of the store.
	pass, err := gate.NewBreakGlassPass(req.Reason, key, rec.ID, s.now().UTC().Truncate(time.Millisecond))
	if err != nil {
		return none, err
	}

	// Defense in depth: the store checks the age in the transaction of the issue
	// too. This check does not rely on the store.
	err = gate.CheckBreakGlassRecordAge(*rec, pass.IssuedAt())
	if err != nil {
		return none, err
	}

	if len(rec.UnansweredGates()) > 0 {
		pass = pass.WithUnansweredGates()
	}

	if !slices.ContainsFunc(rec.GatesInError(), func(g gate.PolicyResult) bool { return g.Final }) {
		return pass, nil
	}

	err = s.authz.Authorize(ctx, req.Principal, identity.ActionInstallationBreakGateError, identity.ServerObject())
	if errors.Is(err, identity.ErrDenied) {
		return none, fmt.Errorf("%w: %w", ErrFinalGate, err)
	}

	if err != nil {
		return none, fmt.Errorf("break-glass pass for a final gate of the installation: %w", err)
	}

	return pass.WithFinalGates(), nil
}

// person returns the subject of p. It returns ErrSignInRequired when p is not
// a person with a principal record in a console session.
func (s *Service) person(ctx context.Context, p identity.Principal) (gate.Subject, error) {
	subject, err := s.subjects.Subject(ctx, p)
	if err != nil {
		return gate.Subject{}, fmt.Errorf("break-glass pass: %w", err)
	}

	// An access token gets no pass. The mark of the context and the credential of the principal come from
	// different code, and both must say session.
	if subject.Kind != gate.PrincipalPerson || subject.PrincipalID == "" ||
		subject.Credential != gate.CredentialSession || !sessionauth.FromSession(ctx) {
		return gate.Subject{}, ErrSignInRequired
	}

	return subject, nil
}

// checkOwnWrite returns gate.ErrNotFound unless rec is the record id of ns and
// the record of a state write of subject. The error is the same in each case,
// so a caller learns nothing about the records of others.
func checkOwnWrite(rec *gate.Record, id gate.RecordID, ns namespace.Name, subject gate.Subject) error {
	// Defense in depth: the store selects the record by the namespace and the
	// ID. This check stays so that a store with a bug cannot give a pass for a
	// record of another namespace. The person is compared by the stable ID: a
	// new person with the name of a deleted one gets no pass.
	if rec.ID != id || rec.Namespace != ns || rec.Point != gate.PointStateWrite ||
		rec.Change.Kind != gate.ChangeStateWrite || rec.SubjectID == "" || rec.SubjectID != subject.PrincipalID {
		return fmt.Errorf("%w: no state write of the caller has the record %s", gate.ErrNotFound, id)
	}

	return nil
}

// checkInError returns ErrNotInError unless gates in error alone refused the
// one write of rec. The gate service checks this again when it uses the pass.
func checkInError(rec *gate.Record) error {
	// The record says if gates in error were the only reason. The gates alone
	// cannot say it: an answer of the engine that is not trusted, a missing approval rule and
	// a message that does not render show an error in the gates too.
	if !rec.OnlyGateErrors || rec.Result != gate.ResultError || len(rec.Units) != 1 ||
		len(rec.GatesInError()) == 0 {
		return ErrNotInError
	}

	for i := range rec.Units[0].Gates {
		g := &rec.Units[0].Gates[i]
		if g.Mode == gate.ModeEnforce && g.Matched && g.Outcome != gate.OutcomeWarn {
			return ErrNotInError
		}
	}

	return nil
}

// checkFresh returns nil when the console session signed in within the fresh
// authentication window. The check is always on: the setting freshAuthEnabled
// does not turn it off, because a pass must not come from an open session that
// its person left.
func (s *Service) checkFresh(ctx context.Context) error {
	in, ok := sessionauth.SignInFrom(ctx)
	if !ok || !sessionauth.FromSession(ctx) {
		return ErrSignInRequired
	}

	window := session.DefaultFreshAuth

	if s.sessions != nil {
		policy, err := s.sessions.Policy(ctx)
		if err != nil {
			return fmt.Errorf("break-glass pass: session policy: %w", err)
		}

		window = policy.FreshAuth
	}

	// A sign-in after now has a negative age and is refused like an old one.
	if sessionauth.Fresh(s.now(), in.At, window) {
		return nil
	}

	return ErrStaleSignIn
}

// ownWrite checks the action and the sign-in of subject, and returns the
// record id of its refused state write. The checks come before the read, so
// that a caller without them learns nothing about the record.
func (s *Service) ownWrite(
	ctx context.Context, req *Request, id gate.RecordID, subject gate.Subject,
) (gate.Record, error) {
	if err := s.allowed(ctx, req); err != nil {
		return gate.Record{}, err
	}

	rec, err := s.records.Get(ctx, req.Namespace, id)
	if err != nil {
		return gate.Record{}, err
	}

	if err := checkOwnWrite(&rec, id, req.Namespace, subject); err != nil {
		return gate.Record{}, err
	}

	return rec, nil
}
