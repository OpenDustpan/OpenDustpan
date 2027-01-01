package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Errors of a request of a break-glass session.
var (
	// ErrRequestUnrecorded reports a request of a break-glass session whose
	// audit entry the server could not write. The request does no work. An
	// error that wraps it also wraps namespace.ErrUnavailable, so an adapter
	// that does not know it still answers 503.
	ErrRequestUnrecorded = errors.New("the server could not record this request of the break-glass session")
	// ErrNoSignInReason reports a break-glass session whose stored record has
	// no valid reason. It comes with ErrUnauthenticated.
	ErrNoSignInReason = errors.New("the break-glass session has no valid sign-in reason")

	errNoRequestRecorder = errors.New("the recorder of the break-glass requests needs its three functions")
)

// Keys of the changes that name the request in the entry of a request. The
// caller of Authenticate sets both.
const (
	// ChangeMethod is the key of the HTTP method.
	ChangeMethod = "method"
	// ChangeRoute is the key of the pattern of the route, with no value of the
	// request in it, for example "GET /api/server/session".
	ChangeRoute = "route"
)

// Bounds of the method and the route of a request, in bytes.
const (
	maxRequestMethodLength = 32
	maxRequestRouteLength  = 512
)

// SetRequestRecorder sets the functions that record the requests of the
// break-glass sessions, in audit.ServerScope.
//
// record writes the entry of a request that a session authenticated, before the
// request does any work. An error refuses the request. record logs the cause:
// the caller of Authenticate gets only ErrRequestUnrecorded.
//
// refused records the entry of a request whose session was refused. The request
// is refused whatever refused does. A client can repeat a refused request for
// ever, so refused bounds the entries and counts the others.
//
// unnamed records in the log that a request was refused because its entry does
// not name the method and the route, for example on a route with no pattern. The
// session can be valid, ended or expired. Each route of the server has a method
// in its pattern, so no route causes it now.
//
// Without the functions, each request of a break-glass session except the
// sign-out is refused with ErrRequestUnrecorded.
func (s *Sessions) SetRequestRecorder(
	record func(ctx context.Context, e audit.Entry) error, refused func(ctx context.Context, e audit.Entry),
	unnamed func(ctx context.Context),
) error {
	if record == nil || refused == nil || unnamed == nil {
		return errNoRequestRecorder
	}

	s.recordRequest, s.recordRefused, s.requestUnnamed = record, refused, unnamed

	return nil
}

// BreakGlassReason returns the reason that the person typed at the sign-in of
// the break-glass session s, and false when s holds none that the audit log
// accepts.
func (s Session) BreakGlassReason() (string, bool) {
	// Defense in depth: the sign-in and Validate check the reason before a
	// store keeps it. This check stays so that a row of a restore or of another
	// version never acts with a missing or hostile reason; it does not rely on
	// them.
	if strings.TrimSpace(s.SignInReason) == "" || audit.ValidateReason(s.SignInReason) != nil {
		return "", false
	}

	return s.SignInReason, true
}

// namesRequest reports whether e names its request with a method and a route
// that an entry may hold, and with nothing else.
func namesRequest(e *audit.Entry) bool {
	if len(e.Changes) != 2 || e.Changes[0].Key != ChangeMethod || e.Changes[1].Key != ChangeRoute {
		return false
	}

	method, route := e.Changes[0].New, e.Changes[1].New

	return method != "" && len(method) <= maxRequestMethodLength && route != "" &&
		len(route) <= maxRequestRouteLength && plainText(method) && plainText(route)
}

// plainText reports whether s is UTF-8 with no control or hidden character.
func plainText(s string) bool {
	return utf8.ValidString(s) && !ident.HasHidden(s)
}

// admitRequest is the admission of a request that acts. A session of a
// break-glass account gets its entry of the request e, and m is marked as
// recorded. Every other session goes on with no entry. It returns an error that
// wraps ErrUnauthenticated for a session with no valid reason, and one that
// wraps ErrRequestUnrecorded when the entry was not written.
func (s *Sessions) admitRequest(ctx context.Context, m *Match, e *audit.Entry, now time.Time) error {
	if !m.Owner.BreakGlass {
		return nil
	}

	reason, ok := m.Session.BreakGlassReason()
	if !ok {
		s.refuseRequest(ctx, m, e, now, "no sign-in reason")

		return fmt.Errorf("%w: %w", ErrUnauthenticated, ErrNoSignInReason)
	}

	if s.recordRequest == nil {
		return unrecorded()
	}

	if !namesRequest(e) {
		s.requestUnnamed(ctx)

		return unrecorded()
	}

	if err := s.recordRequest(ctx, requestEntry(m, e, now, audit.OutcomeSuccess, reason)); err != nil {
		return unrecorded()
	}

	m.RequestRecorded = true

	return nil
}

// refuseRequest records the refusal of the session m for the request e, when m
// is of a break-glass account. cause is fixed text. With a nil e it records nothing.
func (s *Sessions) refuseRequest(ctx context.Context, m *Match, e *audit.Entry, now time.Time, cause string) {
	if e == nil || !m.Owner.BreakGlass || s.recordRefused == nil {
		return
	}

	// The audit log would refuse the entry or hold a hostile name, so this
	// request gets a log line in place of the entry.
	if !namesRequest(e) {
		s.requestUnnamed(ctx)

		return
	}

	// A reason that the audit log refuses would lose the entry, so the entry
	// then holds none.
	reason, _ := m.Session.BreakGlassReason()

	refused := requestEntry(m, e, now, audit.OutcomeDenied, reason)
	refused.Changes = append(refused.Changes, audit.Change{
		Key: "cause", Old: nil, New: cause, Layer: "", TakesEffect: "",
	})

	s.recordRefused(ctx, refused)
}

// unrecorded returns the refusal of a request with no entry. It holds no text
// of the store.
func unrecorded() error {
	return fmt.Errorf("%w: %w", ErrRequestUnrecorded, namespace.ErrUnavailable)
}

// requestEntry returns the entry of the request in of the session m.
func requestEntry(m *Match, in *audit.Entry, now time.Time, outcome audit.Outcome, reason string) audit.Entry {
	e := entry(*in, now, FullRef(m.Owner.ID, m.Session.ID))
	e.Subject = m.Owner.Subject
	e.PrincipalKind = audit.PrincipalKindPerson
	e.Action = ActionBreakGlassRequest
	e.Outcome = outcome
	e.Reason = reason
	e.Changes = slices.Clone(in.Changes)

	return e
}

// refusalOf returns why the session m cannot authenticate at now under
// limits, as fixed text for the audit entry and as the error, or "" and nil.
func (s *Sessions) refusalOf(m *Match, now time.Time, limits Limits) (string, error) {
	status := m.Session.StatusAt(now, limits)
	if status == StatusEnded {
		return "session " + string(status), fmt.Errorf("%w: %s", ErrUnauthenticated, status)
	}

	if m.Owner.Kind != principal.KindPerson || !m.Owner.DisabledAt.IsZero() {
		return "principal cannot sign in", fmt.Errorf("%w: the principal cannot sign in", ErrUnauthenticated)
	}

	// A password write, a reset or another change of the credentials adds 1
	// to the session generation of the person, so each session of the person
	// that carries an older generation ends here. A generation of 0 is a
	// session from before the generation existed: no principal has it, so it
	// fails closed too.
	if m.Session.Generation == 0 || m.Session.Generation != m.Generation {
		return "session generation " + strconv.FormatUint(m.Session.Generation, 10) + " is not current",
			fmt.Errorf("%w: %w", ErrUnauthenticated, ErrGenerationChanged)
	}

	if s.inactivity != nil && s.inactivity.AccountInactive(m.Owner, m.Accounts, now) {
		return "account inactive", fmt.Errorf("%w: the user account is inactive", ErrUnauthenticated)
	}

	// The time limits come last, so that a session with another cause to end
	// never says that only time ended it.
	if status != StatusActive {
		return "session " + string(status), EndedByTimeError{Subject: m.Owner.Subject, Status: status}
	}

	return "", nil
}
