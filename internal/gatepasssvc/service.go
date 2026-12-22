// Package gatepasssvc issues the break-glass passes of the gates in error. A
// gate in error at state.write refuses the write of a person. The person asks
// for a pass on the decision record of that refusal, and the next write of the
// same person, unit and operation kind goes through the gate once, within the
// window of the pass.
//
// The gate service uses a pass; this package only issues one.
package gatepasssvc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Errors of an issue. Each other error is one of package gate, package
// identity or package namespace.
var (
	// ErrMissingDependency reports a Config with no value for a port.
	ErrMissingDependency = errors.New("missing dependency")
	// ErrNotFresh reports a request with no fresh authentication.
	ErrNotFresh = errors.New("a break-glass pass needs a fresh authentication")
	// ErrNotPerson reports a caller that is not a person in a session.
	ErrNotPerson = fmt.Errorf("%w: only a person in a session gets a break-glass pass", identity.ErrDenied)
	// ErrNotHolder reports a record of the write of another principal.
	ErrNotHolder = fmt.Errorf(
		"%w: the decision record is of a write of another principal", identity.ErrDenied,
	)
	// ErrFinalDenied reports a record with a final gate of the installation in
	// error, and a caller without the action for it.
	ErrFinalDenied = fmt.Errorf(
		"%w: a final gate of the installation is in error, and it needs %s on the installation",
		identity.ErrDenied, identity.ActionInstallationBreakGateError,
	)
	// ErrNoRecord reports a record that the namespace does not hold.
	ErrNoRecord = fmt.Errorf("%w: the namespace has no decision record with this ID", gate.ErrNotFound)
	// ErrUnitGone reports a record whose unit the server does not know any more.
	ErrUnitGone = fmt.Errorf("%w: the unit of the decision record is not in the namespace", gate.ErrInvalid)
	// ErrNoGateInError reports a record that no gate in error refused. A pass
	// passes no deny, no requirement and no other decision point.
	ErrNoGateInError = fmt.Errorf(
		"%w: only a state write that a gate in error refused can get a break-glass pass", gate.ErrInvalid,
	)
)

// Config holds the ports of a Service. Each one is required.
type Config struct {
	Records gate.Records
	// Gates reads the stored gates, to see whether a gate is final now.
	Gates    gate.Objects[gate.Gate]
	Passes   gate.BreakGlassStore
	Subjects gate.SubjectSource
	Units    gate.UnitSource
	Fences   gate.FenceSource
	// Authorizer checks the actions of the caller at the point of use.
	Authorizer identity.Authorizer
	Now        func() time.Time
}

// Service issues break-glass passes.
type Service struct {
	cfg Config
}

// New returns a Service. It returns ErrMissingDependency for a Config with a
// nil port.
func New(cfg Config) (*Service, error) {
	if cfg.Records == nil || cfg.Gates == nil || cfg.Passes == nil || cfg.Subjects == nil || cfg.Units == nil ||
		cfg.Fences == nil || cfg.Authorizer == nil || cfg.Now == nil {
		return nil, fmt.Errorf("%w: the break-glass pass service needs each port", ErrMissingDependency)
	}

	return &Service{cfg: cfg}, nil
}

// Request asks for a pass.
type Request struct {
	Caller    identity.Principal
	Namespace namespace.Name
	// Record is the ID of the decision record that refused the write.
	Record string
	Reason string
	// Fresh is true when the caller authenticated again within the window of
	// the installation. The adapter checks it with the session of the request.
	Fresh bool
	// Entry holds the facts of the request: the client, the channel, the
	// session and the request ID. The Service sets every other field.
	Entry audit.Entry
}

// Issue stores a new pass for the unit and the operation kind of the decision
// record, for the caller, with its audit entry of the kind override in one
// transaction. It returns:
//   - ErrNotFresh for a request with no fresh authentication;
//   - gate.ErrInvalid for an ID that is not a record ID and for a reason that
//     is empty, too long or holds a control or hidden character;
//   - identity.ErrDenied for a caller without the action
//     namespace:break-gate-error on the namespace, and ErrNotPerson,
//     ErrNotHolder and ErrFinalDenied, which wrap it;
//   - ErrNoRecord for a record that the namespace does not hold;
//   - ErrNoGateInError for a record that no gate in error refused, and
//     ErrUnitGone for a record whose unit is gone;
//   - gate.ErrUnavailable, and the errors of the namespace fence, when the
//     pass cannot be stored.
func (s *Service) Issue(ctx context.Context, r *Request) (gate.BreakGlassPass, error) {
	var none gate.BreakGlassPass

	// Defense in depth: the HTTP handler checks the session and its fresh step
	// before the body. This check stays so that a new caller cannot issue a pass
	// with no fresh authentication. It does not rely on the handler.
	if !r.Fresh {
		return none, ErrNotFresh
	}

	// Defense in depth: the route table checks the same action, and records the
	// denial. This check stays so that a new caller of the service cannot skip
	// it. It does not rely on the route table.
	obj := identity.NamespaceObject(r.Namespace)
	if err := s.cfg.Authorizer.Authorize(ctx, r.Caller, identity.ActionNamespaceBreakGateError, obj); err != nil {
		return none, fmt.Errorf("break-glass pass: %w", err)
	}

	holder, err := s.holder(ctx, r.Caller)
	if err != nil {
		return none, err
	}

	rec, broken, err := s.refusedWrite(ctx, r, holder)
	if err != nil {
		return none, err
	}

	final, err := s.finalAllowed(ctx, r.Caller, broken)
	if err != nil {
		return none, err
	}

	key, err := s.key(ctx, holder, &rec.Units[0])
	if err != nil {
		return none, err
	}

	pass, err := gate.NewBreakGlassPass(r.Reason, key, rec.ID, s.cfg.Now().UTC())
	if err != nil {
		return none, err
	}

	if final {
		pass = pass.WithFinalGates()
	}

	fence, err := s.cfg.Fences.Fence(ctx, r.Namespace)
	if err != nil {
		return none, fmt.Errorf("break-glass pass: fence: %w", err)
	}

	if err := s.cfg.Passes.IssueBreakGlassPass(ctx, pass, fence, issueEntry(r, &rec, pass, broken)); err != nil {
		return none, fmt.Errorf("break-glass pass: %w", err)
	}

	return pass, nil
}

// holder returns the subject of p, a person in a session with a principal
// record. Every other caller is ErrNotPerson: an agent, a service, a job and
// each access token, also the token of a person.
func (s *Service) holder(ctx context.Context, p identity.Principal) (gate.Subject, error) {
	subject, err := s.cfg.Subjects.Subject(ctx, p)
	if err != nil {
		return subject, fmt.Errorf("break-glass pass: %w", err)
	}

	if subject.Kind != gate.PrincipalPerson || subject.Credential != gate.CredentialSession ||
		subject.PrincipalID == "" {
		return subject, ErrNotPerson
	}

	return subject, nil
}

// refusedWrite returns the decision record of r and its gates in error. The
// record is of a state write of holder that a gate in error refused.
func (s *Service) refusedWrite(
	ctx context.Context, r *Request, holder gate.Subject,
) (gate.Record, []gate.PolicyID, error) {
	rec, err := s.record(ctx, r)
	if err != nil {
		return rec, nil, err
	}

	// The pass is for the same principal as the refused write.
	if rec.Subject != holder.ID {
		return rec, nil, ErrNotHolder
	}

	broken := rec.GatesInError()
	if rec.Point != gate.PointStateWrite || rec.Result != gate.ResultError || len(rec.Units) != 1 || len(broken) == 0 {
		return rec, nil, ErrNoGateInError
	}

	return rec, broken, nil
}

// record returns the decision record of r.
func (s *Service) record(ctx context.Context, r *Request) (gate.Record, error) {
	var none gate.Record

	id, err := gate.ParseRecordID(r.Record)
	if err != nil {
		return none, err
	}

	if r.Namespace == audit.ServerScope {
		return none, fmt.Errorf("%w: a record of the installation has no break-glass pass", gate.ErrInvalid)
	}

	rec, err := s.cfg.Records.Get(ctx, r.Namespace, id)
	if errors.Is(err, gate.ErrNotFound) {
		return none, ErrNoRecord
	}

	if err != nil {
		return none, fmt.Errorf("break-glass pass: %w", err)
	}

	// Defense in depth: the store selects the record by its namespace and its
	// ID. This check stays so that a store with a bug cannot give a record of
	// another namespace, whose gates the caller may not pass. It does not rely
	// on the store.
	if rec.Namespace != r.Namespace || rec.ID != id {
		return none, ErrNoRecord
	}

	return rec, nil
}

// finalAllowed returns true when broken holds a final gate of the installation
// and p may pass it, and false when broken holds none. It returns
// ErrFinalDenied when p may not pass it. A gate that is not in the store any
// more reads as final, so the stricter action holds for it.
func (s *Service) finalAllowed(ctx context.Context, p identity.Principal, broken []gate.PolicyID) (bool, error) {
	for _, id := range broken {
		if id.Scope.Level() != gate.LevelInstallation {
			continue
		}

		g, err := s.cfg.Gates.Get(ctx, id.Scope, id.ID)
		if err != nil && !errors.Is(err, gate.ErrNotFound) {
			return false, fmt.Errorf("break-glass pass: read the gate %s: %w", id, err)
		}

		if err == nil && !g.Final {
			continue
		}

		err = s.cfg.Authorizer.Authorize(ctx, p, identity.ActionInstallationBreakGateError, identity.ServerObject())
		if errors.Is(err, identity.ErrDenied) {
			return false, ErrFinalDenied
		}

		if err != nil {
			return false, fmt.Errorf("break-glass pass: %w", err)
		}

		return true, nil
	}

	return false, nil
}

// key returns the key of the pass: holder, the stable ID that the unit of the
// record has now, and the operation kind of the refused write.
func (s *Service) key(ctx context.Context, holder gate.Subject, u *gate.UnitResult) (gate.BreakGlassKey, error) {
	var none gate.BreakGlassKey

	info, err := s.cfg.Units.Unit(ctx, u.Unit.Object)
	if errors.Is(err, gate.ErrNotFound) {
		return none, ErrUnitGone
	}

	if err != nil {
		return none, fmt.Errorf("break-glass pass: unit %s: %w", u.Unit.Object, err)
	}

	return gate.NewBreakGlassKey(holder.PrincipalID, u.Unit.WithUnitID(info.ID), u.Facts.Operation.Kind)
}

// issueEntry returns the audit entry of the issue of pass: the kind override,
// the reason, and the pass, the record and each gate in error as changes. The
// session of the request stays in the changes of r.Entry.
func issueEntry(
	r *Request, rec *gate.Record, pass gate.BreakGlassPass, broken []gate.PolicyID,
) audit.Entry {
	key := pass.Key()

	e := r.Entry
	e.At, e.Namespace = pass.IssuedAt(), key.Namespace
	e.Action, e.Kind, e.Outcome = gate.BreakGateErrorAction, audit.KindOverride, audit.OutcomeSuccess
	e.Object, e.ObjectID = rec.Units[0].Unit.String(), key.UnitID
	e.Reason = entryText(pass.Reason())
	e.Changes = append(slices.Clone(e.Changes),
		change("pass.id", pass.ID()),
		change("record.id", string(rec.ID)),
		change("operation.kind", string(key.Kind)),
		change("gates.in-error", gate.PolicyIDsText(broken)),
	)

	return e
}

// change returns the change that records the value of key.
func change(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

// entryText returns s as one line of plain text for an audit entry: each byte
// that is not valid UTF-8 and each control or hidden character becomes a
// space, and the text ends at the limit of a reason.
//
// Defense in depth: the constructor of the pass refuses such a reason, and the
// audit log checks each entry. This step stays so that a text of another source
// cannot add a line to the entry or hide a part of it. It does not rely on
// either check.
func entryText(s string) string {
	out := []rune(strings.Map(func(c rune) rune {
		if ident.IsHiddenRune(c) {
			return ' '
		}

		return c
	}, strings.ToValidUTF8(s, " ")))

	return string(out[:min(len(out), audit.MaxReasonLen)])
}
