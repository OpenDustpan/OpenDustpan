// Package mfasvc is the service of the passkeys of a person: the register
// ceremony that adds a passkey, the assertion ceremonies of a sign-in, a
// second factor and a fresh step, and the removal of a passkey.
//
// The service makes each challenge from crypto/rand. For a ceremony of a known
// person it stores only the SHA-256 digest with the kind, the person and the
// session of the ceremony, and takes it back once at the end. The start of a
// passkey sign-in needs no account, so it stores nothing: the caller keeps the
// challenge in a sealed cookie, and the service writes one replay record after
// a good response. The relying party port checks each response
// against the relying party ID and the origin of the external URL. The store
// keeps each passkey and compares the signature counter.
//
// Each change and each refusal writes an audit entry. No entry holds a
// challenge, a key or a response.
package mfasvc

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Audit actions of the passkeys. They are not authorization actions.
const (
	ActionPasskeyAdded     = "passkey.added"
	ActionPasskeyRemoved   = "passkey.removed"
	ActionPasskeyRotated   = "passkey.rotated"
	ActionPasskeySuspended = "passkey.suspended"
	ActionAddRefused       = "passkey.add-refused"
	ActionRemoveRefused    = "passkey.remove-refused"
	ActionRotateRefused    = "passkey.rotate-refused"
	ActionListRefused      = "passkey.list-refused"
	ActionCeremonyRefused  = "passkey.ceremony-refused"
)

// unknownObject is the audit object of a ceremony that names no passkey that
// the service found.
const unknownObject = "passkey:unknown"

// causeKey is the key of the change that names the cause of a refusal.
const causeKey = "cause"

// Object returns the audit object of the passkey id.
func Object(id string) string {
	return "passkey:" + id
}

// Auditor appends an audit entry in the scope of the installation, for a
// refusal that changes nothing.
type Auditor interface {
	// AppendServer appends e in audit.ServerScope.
	AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// UsedResponses records the responses of the passkey sign-ins that passed, so
// that a response gives one session only. All servers of an installation share
// the records. session.TicketStore meets it.
type UsedResponses interface {
	// UseTicket records the digest d of providerID until the time until, in
	// one atomic step. It returns session.ErrReplay when a record exists.
	UseTicket(ctx context.Context, providerID string, d session.TicketDigest, at, until time.Time) error
}

// Config holds the dependencies of a Service. Every field but Now, Lanes,
// Reach, Authorizer, FreshWindow and Log is required. A nil FreshWindow is
// accepted and fails closed.
type Config struct {
	Store mfa.PasskeyStore
	// Used holds the replay records of the passkey sign-ins.
	Used UsedResponses
	// Principals reads the person of a passkey. The passkeys of break-glass
	// accounts have their own lane at a sign-in. It lists the break-glass
	// accounts, whose passkeys have their own queue.
	Principals PrincipalRecords
	RP         mfa.RelyingParty
	Audit      Auditor
	Now        func() time.Time
	// Lanes holds the places for the ends of the sign-ins. Nil means NewLanes
	// with the CPU cores that the process can use.
	Lanes *Lanes
	// Log receives the errors of the refusals whose audit entry cannot be
	// written. Nil means slog.Default().
	Log *slog.Logger
	// Authorizer decides the action of the route on the installation. Nil
	// means that only an administrator of the identity layer passes the
	// check of the action: the service fails closed.
	Authorizer identity.Authorizer
	// Reach reads the reach of the caller and of the person of a rotation.
	// Nil means that no reach can be read: every rotation is refused. This
	// fails closed.
	Reach *access.ReachConfig
	// FreshWindow returns the fresh-authentication window of the session policy:
	// the oldest console sign-in that a change of a break-glass account
	// accepts. It is the one window of the installation, which the HTTP
	// adapter reads too; no second window exists. The service reads no
	// setting that turns the step off: it calls FreshWindow.
	// Nil, or a window of 0, means that no sign-in is fresh: the service fails
	// closed.
	FreshWindow func(ctx context.Context) time.Duration
}

// ErrMissingDependency reports a Config with a required field that is nil.
var ErrMissingDependency = errors.New("mfasvc: missing dependency")

// ErrMissingActor reports a call with a nil Actor. This error keeps a new
// caller from reaching a nil dereference. Each refusal writes one denial entry
// of the refused action on a server-side base (see refuseNilActor), because
// the Actor that holds the base of the caller is missing.
//
// Defense in depth: the HTTP adapter always builds an Actor before it calls
// the service. This check stays so that a new caller cannot skip it: it stops
// the call before any store write.
var ErrMissingActor = errors.New("mfasvc: missing actor")

// Service is the service of the passkeys.
type Service struct {
	store mfa.PasskeyStore
	used  UsedResponses
	rp    mfa.RelyingParty
	audit Auditor
	now   func() time.Time
	log   *slog.Logger
	// authz decides the action of the route on the installation. Nil means
	// that only an administrator passes the check of the action.
	authz identity.Authorizer
	// reach reads the reaches that checkTargetReach compares. Nil refuses.
	reach *access.ReachConfig
	// freshWindow returns the freshness window. Nil means a window of 0.
	freshWindow func(ctx context.Context) time.Duration
	// watch counts the failed assertions for break-glass accounts. Nil
	// counts nothing.
	watch *breakGlassWatch
	// principals reads the person of a passkey and the break-glass accounts.
	principals PrincipalRecords
	// lanes holds the places for the ends of the sign-ins.
	lanes *Lanes
	// glass holds the break-glass passkeys that the process knows.
	glass *glassHints
	// failures joins the failed assertions of the break-glass accounts.
	failures *glassFailures
	// decoy is the public key for the check of a passkey that does not exist.
	decoy []byte
}

// New returns a Service. It returns ErrMissingDependency for a required
// dependency that is nil.
func New(cfg Config) (*Service, error) {
	switch {
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: store", ErrMissingDependency)
	case cfg.Used == nil:
		return nil, fmt.Errorf("%w: used responses", ErrMissingDependency)
	case cfg.Principals == nil:
		return nil, fmt.Errorf("%w: principals", ErrMissingDependency)
	case cfg.RP == nil:
		return nil, fmt.Errorf("%w: relying party", ErrMissingDependency)
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: audit", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	lanes := cfg.Lanes
	if lanes == nil {
		lanes = defaultLanes()
	}

	decoy, err := newDecoyKey()
	if err != nil {
		return nil, err
	}

	return &Service{
		store: cfg.Store, used: cfg.Used, rp: cfg.RP, audit: cfg.Audit, now: now, log: log,
		authz: cfg.Authorizer, reach: cfg.Reach, freshWindow: cfg.FreshWindow, watch: nil,
		principals: cfg.Principals, lanes: lanes, glass: newGlassHints(), failures: newGlassFailures(), decoy: decoy,
	}, nil
}

// Actor is the caller of a step: the audit entry that the HTTP adapter fills
// (subject, source address, user agent, channel, request ID), the principal
// ID and the session ID of the caller from its console session, the principal
// record of the caller, and the time of the last sign-in of its console
// session. Both IDs and the sign-in time are empty for the start and the end
// of a passkey sign-in, which has no session yet. Fresh is true when the
// caller passed a fresh step; the handler sets it from a check that the
// installation setting never turns off.
type Actor struct {
	Entry       audit.Entry
	PrincipalID string
	SessionID   string
	// Caller is the principal record of the caller. The service gives the
	// full record to the authorizer and to the grant guard. The service
	// itself reads only its subject and its administrator flag, never its
	// ID. Nil for a caller with no principal.
	Caller *identity.Principal
	// SignedInAt is the time of the last sign-in of the console session of
	// the caller. Zero for an access token, which never gives a fresh
	// sign-in.
	SignedInAt time.Time
	// Fresh is true when the caller passed a fresh step; the handler sets
	// it from a check that the installation setting never turns off.
	Fresh bool
}

// Binding names what an assertion ceremony belongs to: the person and the
// pending sign-in of a second factor. The person and the session of a fresh
// step come from the Actor. A sign-in names nothing.
type Binding struct {
	PersonID  string
	PendingID string
}

// BeginRegistration starts a register ceremony of the caller, who adds a
// passkey to its own account in its session, and returns the JSON of the
// creation options. p is the person of the caller.
func (s *Service) BeginRegistration(ctx context.Context, a Actor, p mfa.Person) ([]byte, error) {
	object := principal.Ref(p.ID)

	if a.PrincipalID == "" || a.SessionID == "" || p.ID != a.PrincipalID {
		return nil, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "not the own account in a session",
			mfa.ErrWrongPerson)
	}

	// Defense in depth: the handler checks the fresh step too; this check
	// stays so that a caller with no fresh step gets no ceremony at all.
	if !a.Fresh {
		return nil, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "no fresh step", mfa.ErrFreshStep)
	}

	keys, err := s.store.Passkeys(ctx, p.ID)
	if err != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "passkeys cannot be read", err)
	}

	// Defense in depth: the store counts the passkeys again in the
	// transaction of the add. This check stays so that a person at the limit
	// gets no ceremony at all.
	if len(keys) >= mfa.MaxPasskeys {
		return nil, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "passkey limit reached", mfa.ErrLimit)
	}

	c, err := s.newChallenge(ctx, &mfa.Challenge{
		CreatedAt: time.Time{}, ExpiresAt: time.Time{}, Kind: mfa.CeremonyRegister, PersonID: p.ID, PendingID: "",
		SessionID: a.SessionID,
	})
	if err != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "challenge cannot be stored", err)
	}

	options, err := s.rp.CreationOptions(p, c, keys)
	if err != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "creation options cannot be made", err)
	}

	return options, nil
}

// registerOfCaller reports whether the challenge c is a register ceremony of
// the caller a, for the person p and the session of the caller. A caller with
// no person or no session never matches.
func registerOfCaller(c mfa.Challenge, a Actor, p mfa.Person) bool {
	return c.Kind == mfa.CeremonyRegister && a.PrincipalID != "" && a.SessionID != "" &&
		c.PersonID == a.PrincipalID && c.SessionID == a.SessionID && p.ID == a.PrincipalID
}

// FinishRegistration ends the register ceremony of the response, checks
// it, and stores the passkey for the caller under the given name. p is the
// person of the caller.
func (s *Service) FinishRegistration(
	ctx context.Context, a Actor, p mfa.Person, name string, response []byte,
) (mfa.Passkey, error) {
	var none mfa.Passkey

	object := principal.Ref(p.ID)

	// Defense in depth: the handler checks the fresh step too, and the begin
	// call checks it as well; this check stays so that a finish call from a
	// caller with no fresh step never reaches the store.
	if !a.Fresh {
		return none, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "no fresh step", mfa.ErrFreshStep)
	}

	if err := mfa.ValidatePasskeyName(name); err != nil {
		return none, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "name not valid", err)
	}

	h, c, err := s.take(ctx, response)
	if err != nil {
		return none, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "no open register ceremony", err)
	}

	// The challenge is gone now, so a response works once. The checks below
	// tie the ceremony to the caller, the person and the session.
	//
	// Defense in depth: the store refuses a register challenge with no person
	// or no session, and the relying party checks the type of the client
	// data. This check stays so that a challenge of another kind, or a caller
	// with no person or no session, never reaches the check of a
	// registration.
	if !registerOfCaller(c, a, p) {
		return none, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "ceremony of another person or session",
			mfa.ErrWrongPerson)
	}

	reg, err := s.rp.VerifyCreation(p, h.Challenge, response)
	if err != nil {
		return none, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "response failed a check", err)
	}

	// Defense in depth: the relying party adapter requires user
	// verification of a registration. This check stays so that a passkey
	// that can sign in alone always had it.
	if !reg.UserVerified {
		return none, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "no user verification", mfa.ErrVerification)
	}

	key := mfa.Passkey{
		CreatedAt:      s.now(),
		LastUsedAt:     time.Time{},
		SuspendedAt:    time.Time{},
		ID:             ident.NewID(mfa.PasskeyIDPrefix),
		PersonID:       p.ID,
		Name:           name,
		CredentialID:   reg.CredentialID,
		PublicKey:      reg.PublicKey,
		Transports:     reg.Transports,
		AAGUID:         reg.AAGUID,
		SignCount:      reg.SignCount,
		BackupEligible: reg.BackupEligible,
	}

	e := s.entry(a.Entry, ActionPasskeyAdded, Object(key.ID), audit.KindChange, audit.OutcomeSuccess)
	e.Changes = []audit.Change{
		{Key: "name", Old: nil, New: name, Layer: "", TakesEffect: ""},
		{Key: "person", Old: nil, New: p.ID, Layer: "", TakesEffect: ""},
		{Key: "backupEligible", Old: nil, New: strconv.FormatBool(key.BackupEligible), Layer: "", TakesEffect: ""},
	}

	if err := s.store.AddPasskey(ctx, key, e); err != nil {
		return none, s.refuse(ctx, a.Entry, on(ActionAddRefused, object), "store refused the passkey", err)
	}

	s.noteGlassPasskey(ctx, key.PersonID, key.CredentialID)

	return key, nil
}

// BeginAssertion starts an assertion ceremony of the kind k and returns the
// JSON of the request options. A second factor names the person and the
// pending sign-in in b. A fresh step is of the person and the session of the
// caller. A sign-in names no person and starts with BeginSignIn, so it is
// refused here: it would store a challenge for a caller with no account.
func (s *Service) BeginAssertion(ctx context.Context, a Actor, k mfa.Ceremony, b Binding) ([]byte, error) {
	var personID, pendingID, sessionID string

	switch k {
	case mfa.CeremonySecondFactor:
		personID, pendingID = b.PersonID, b.PendingID
	case mfa.CeremonyFresh:
		personID, sessionID = a.PrincipalID, a.SessionID
	case mfa.CeremonyRegister:
		return nil, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "register is no assertion",
			mfa.ErrInvalid)
	case mfa.CeremonySignIn:
		return nil, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject),
			"a sign-in starts with no stored challenge", mfa.ErrInvalid)
	default:
		return nil, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "unknown ceremony", mfa.ErrInvalid)
	}

	allow, err := s.usable(ctx, personID)
	if err != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, principal.Ref(personID)),
			"no passkey to assert", err)
	}

	c, err := randomChallenge()
	if err != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "challenge cannot be stored", err)
	}

	options, err := s.rp.RequestOptions(k, c, allow)
	if err != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "request options cannot be made",
			err)
	}

	// Build the options before committing the challenge and its keyed result.
	at := s.now()
	challenge := mfa.Challenge{
		CreatedAt: at, ExpiresAt: mfa.ChallengeExpiry(at), Kind: k, PersonID: personID, PendingID: pendingID,
		SessionID: sessionID,
	}
	if err := s.store.CreateChallenge(ctx, challenge, mfa.DigestOf(c)); err != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "challenge cannot be stored", err)
	}

	return options, nil
}

// SignInStart is the start of a passkey sign-in: the JSON of the request
// options for the browser, and the challenge that the caller seals into the
// cookie of the browser.
type SignInStart struct {
	Options   []byte
	Challenge signinchallenge.Claims
}

// BeginSignIn starts a passkey sign-in. The options name no person. The start
// is public, so it stores nothing: the caller seals the challenge into a
// cookie, and gives it back to FinishSignIn. A failure wraps ErrNotRecorded: the
// caller records it through a limiter.
func (s *Service) BeginSignIn() (SignInStart, error) {
	var none SignInStart

	b, err := randomChallenge()
	if err != nil {
		return none, fmt.Errorf("%w: challenge cannot be made: %w", ErrNotRecorded, err)
	}

	options, err := s.rp.RequestOptions(mfa.CeremonySignIn, b, nil)
	if err != nil {
		return none, fmt.Errorf("%w: request options cannot be made: %w", ErrNotRecorded, err)
	}

	at := s.now()

	return SignInStart{
		Options: options,
		Challenge: signinchallenge.Claims{
			CreatedAt: at, ExpiresAt: mfa.ChallengeExpiry(at), Kind: string(mfa.CeremonySignIn),
			Challenge: [signinchallenge.Size]byte(b),
		},
	}, nil
}

// bound reports whether the challenge c of a ceremony of the kind k belongs
// to the caller a and the binding b: the stored person, pending sign-in and
// session of c are the ones that the kind asks for.
func bound(k mfa.Ceremony, c mfa.Challenge, a Actor, b Binding) bool {
	binds := map[mfa.Ceremony]mfa.Challenge{
		mfa.CeremonySignIn: {
			CreatedAt: time.Time{}, ExpiresAt: time.Time{}, Kind: k, PersonID: "", PendingID: "", SessionID: "",
		},
		mfa.CeremonySecondFactor: {
			CreatedAt: time.Time{}, ExpiresAt: time.Time{}, Kind: k, PersonID: b.PersonID, PendingID: b.PendingID,
			SessionID: "",
		},
		mfa.CeremonyFresh: {
			CreatedAt: time.Time{}, ExpiresAt: time.Time{}, Kind: k, PersonID: a.PrincipalID, PendingID: "",
			SessionID: a.SessionID,
		},
	}

	want, known := binds[k]
	if !known {
		return false
	}

	// Defense in depth: the store refuses a challenge of a second factor or
	// a fresh step with no person. This check stays so that an empty
	// binding never matches an empty stored value.
	if k != mfa.CeremonySignIn && (want.PersonID == "" || want.PendingID+want.SessionID == "") {
		return false
	}

	return c.Kind == k && c.PersonID == want.PersonID && c.PendingID == want.PendingID &&
		c.SessionID == want.SessionID
}

// FinishAssertion ends the assertion ceremony of the kind k of the
// response, checks it and records the use. It returns the passkey with the
// new counter and time of use. A counter that goes back suspends the
// passkey: the store writes the security entry, and the error is
// mfa.ErrCounterRegressed.
//
// The service does not read the principal of the passkey. Before it makes a
// session or gives a fresh step, the caller checks that the principal exists
// and is not disabled.
//
// A sign-in ends with FinishSignIn and is refused here, because its challenge
// is not in the store.
func (s *Service) FinishAssertion(
	ctx context.Context, a Actor, k mfa.Ceremony, b Binding, response []byte,
) (mfa.Passkey, error) {
	key, _, err := finishCeremony(ctx, ctx, s, &finishInput{
		response: response, bind: b, actor: a, kind: k, signIn: nil,
	})

	return key, err
}

// SignedIn is the result of a passkey sign-in that passed each check of the
// service: the passkey with its new counter, and whether the check saw user
// verification.
type SignedIn struct {
	Passkey      mfa.Passkey
	UserVerified bool
}

// finishInput is what the end of an assertion ceremony needs: the caller, the
// kind of the ceremony, what the ceremony binds to, and the response. signIn is
// what only a sign-in has, and nil for every other kind, whose challenge is in
// the store.
type finishInput struct {
	signIn   *signInInput
	response []byte
	bind     Binding
	actor    Actor
	kind     mfa.Ceremony
}

// openCeremony takes the challenge of the response and returns the passkey of
// the response with the head of the response. It runs the checks that need no
// signature: the kind, the person and the session of the ceremony, the owner
// of the passkey and its suspension. It is a function and not a method, so
// that the exported methods of the service stay before the unexported ones.
func openCeremony(ctx context.Context, s *Service, in *finishInput) (mfa.Passkey, mfa.ResponseHead, error) {
	var (
		none   mfa.Passkey
		noHead mfa.ResponseHead
	)

	a := in.actor

	if in.kind == mfa.CeremonySignIn {
		return none, noHead, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "no open ceremony",
			fmt.Errorf("%w: a sign-in without its start", mfa.ErrInvalid))
	}

	h, c, err := s.take(ctx, in.response)
	if err != nil {
		return none, noHead, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "no open ceremony", err)
	}

	if !bound(in.kind, c, a, in.bind) {
		return none, noHead, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject),
			"ceremony of another kind, person or session", mfa.ErrWrongPerson)
	}

	key, err := s.store.PasskeyByCredentialID(ctx, h.CredentialID)
	if err != nil {
		return none, noHead, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, unknownObject), "unknown passkey", err)
	}

	object := Object(key.ID)

	// From here the passkey is known. A refusal returns it, so that the caller
	// can count the failed assertion for the account of the passkey.
	if ownErr := owns(in.kind, c, h, key); ownErr != nil {
		return key, noHead, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, object), "passkey of another person",
			ownErr)
	}

	// Defense in depth: the store refuses the use of a suspended passkey in
	// the transaction of the use. This check stays so that the relying party
	// never checks a response of a suspended passkey.
	if !key.SuspendedAt.IsZero() {
		return key, noHead, s.refuse(ctx, a.Entry, on(ActionCeremonyRefused, object), "passkey is suspended",
			mfa.ErrSuspended)
	}

	return key, h, nil
}

// finishCeremony is FinishAssertion with the result of the relying party. A
// failure after the lookup of the passkey is counted for the account of the
// passkey, when the service watches break-glass accounts. An outage is no
// failure of the account, so it is not counted. The waits of a sign-in end with
// wait, and its work ends with ctx.
func finishCeremony(ctx, wait context.Context, s *Service, in *finishInput) (mfa.Passkey, mfa.Assertion, error) {
	var seen mfa.Passkey

	key, got, err := checkCeremony(ctx, wait, s, in, &seen)
	if err != nil && seen.ID != "" && !errors.Is(err, mfa.ErrUnavailable) {
		s.noteFailure(in.actor.Entry, &seen)
	}

	return key, got, err
}

// checkCeremony runs the checks of finishCeremony. It sets seen to the passkey
// of the response as soon as it found it, so that the caller can count a
// failure for its account.
func checkCeremony(
	ctx, wait context.Context, s *Service, in *finishInput, seen *mfa.Passkey,
) (mfa.Passkey, mfa.Assertion, error) {
	var (
		none mfa.Passkey
		zero mfa.Assertion
	)

	key, got, err := checkSignature(ctx, wait, s, in, seen)
	if err != nil {
		return none, zero, err
	}

	a, k, object := in.actor, in.kind, Object(key.ID)

	// Defense in depth: the relying party adapter requires user
	// verification of these kinds. This check stays so that a sign-in and a
	// fresh step never pass without it.
	if mfa.VerificationOf(k) == mfa.VerificationRequired && !got.UserVerified {
		return none, zero, s.refuseCeremony(ctx, in, &ceremonyRefusal{
			err: mfa.ErrVerification, object: object, cause: "no user verification",
		})
	}

	if in.signIn != nil {
		if err := s.useOnce(ctx, in.signIn.start); err != nil {
			return none, zero, s.refuseCeremony(ctx, in, &ceremonyRefusal{
				err: err, object: object, cause: useCause(err),
			})
		}
	}

	at := s.now()
	use := mfa.PasskeyUse{At: at, PasskeyID: key.ID, SignCount: got.SignCount}

	suspended := s.entry(a.Entry, ActionPasskeySuspended, object, audit.KindSecurity, audit.OutcomeDenied)
	stored, next := strconv.FormatUint(uint64(key.SignCount), 10), strconv.FormatUint(uint64(got.SignCount), 10)
	suspended.Changes = []audit.Change{{Key: "signCount", Old: &stored, New: next, Layer: "", TakesEffect: ""}}

	if err := s.store.RecordUse(ctx, use, suspended); err != nil {
		if errors.Is(err, mfa.ErrCounterRegressed) {
			// The store wrote the entry of the suspension. The failure still
			// counts for the address.
			if in.signIn != nil {
				in.signIn.spendOne(ctx)
			}

			s.log.WarnContext(ctx, "a passkey counter went back; the passkey is suspended",
				slog.String("passkey", key.ID))

			return none, zero, err
		}

		return none, zero, s.refuseCeremony(ctx, in, &ceremonyRefusal{
			err: err, object: object, cause: "store refused the use",
		})
	}

	key.SignCount = got.SignCount
	key.LastUsedAt = at

	return key, got, nil
}

// checkSignature runs the checks of the ceremony of in up to the signature, and
// returns the passkey with the result of the relying party. A sign-in has its
// own way, because its caller has not signed in.
func checkSignature(
	ctx, wait context.Context, s *Service, in *finishInput, seen *mfa.Passkey,
) (mfa.Passkey, mfa.Assertion, error) {
	if in.signIn != nil {
		return checkSignIn(ctx, wait, s, in, seen)
	}

	var (
		none mfa.Passkey
		zero mfa.Assertion
	)

	key, h, err := openCeremony(ctx, s, in)
	*seen = key

	if err != nil {
		return none, zero, err
	}

	owner := mfa.Person{ID: key.PersonID, Name: key.PersonID, DisplayName: ""}

	got, err := s.rp.VerifyAssertion(in.kind, owner, key, h.Challenge, in.response)
	if err != nil {
		return none, zero, s.refuse(ctx, in.actor.Entry, on(ActionCeremonyRefused, Object(key.ID)),
			"response failed a check", err)
	}

	return key, got, nil
}

// owns returns mfa.ErrWrongPerson unless the passkey key belongs to the
// person of the challenge c, or, for a sign-in, to the person of the user
// handle of the response.
func owns(k mfa.Ceremony, c mfa.Challenge, h mfa.ResponseHead, key mfa.Passkey) error {
	if k == mfa.CeremonySignIn {
		if !bytes.Equal(h.UserHandle, []byte(key.PersonID)) {
			return fmt.Errorf("%w: the user handle is not of the passkey", mfa.ErrWrongPerson)
		}

		return nil
	}

	if key.PersonID != c.PersonID {
		return fmt.Errorf("%w: the passkey is not of the person of the ceremony", mfa.ErrWrongPerson)
	}

	return nil
}

// Passkeys returns the passkeys of the caller.
func (s *Service) Passkeys(ctx context.Context, a Actor) ([]mfa.Passkey, error) {
	if a.PrincipalID == "" {
		return nil, s.refuse(ctx, a.Entry, on(ActionListRefused, unknownObject), "no caller", mfa.ErrWrongPerson)
	}

	keys, err := s.store.Passkeys(ctx, a.PrincipalID)
	if err != nil {
		return nil, fmt.Errorf("read the passkeys: %w", err)
	}

	return keys, nil
}

// RemovePasskey deletes the passkey id of the caller. The store refuses the
// last passkey of a local user with no password, and of a break-glass
// person.
func (s *Service) RemovePasskey(ctx context.Context, a Actor, id string) error {
	object := Object(id)

	if a.PrincipalID == "" {
		return s.refuse(ctx, a.Entry, on(ActionRemoveRefused, object), "no caller", mfa.ErrWrongPerson)
	}

	// Defense in depth: the handler checks the fresh step too; this check
	// stays so that a caller with no fresh step removes nothing.
	if !a.Fresh {
		return s.refuse(ctx, a.Entry, on(ActionRemoveRefused, object), "no fresh step", mfa.ErrFreshStep)
	}

	// Defense in depth: the HTTP adapter checks the ID of the path. This
	// check stays so that no ID that no passkey can have reaches the store
	// or the audit object.
	if !ident.Valid(id, mfa.MaxIDLength) {
		return s.refuse(ctx, a.Entry, on(ActionRemoveRefused, unknownObject), "passkey ID not valid", mfa.ErrNotFound)
	}

	e := s.entry(a.Entry, ActionPasskeyRemoved, object, audit.KindChange, audit.OutcomeSuccess)

	if err := s.store.RemovePasskey(ctx, a.PrincipalID, id, e); err != nil {
		return s.refuse(ctx, a.Entry, on(ActionRemoveRefused, object), "store refused the removal", err)
	}

	return nil
}

// AddBreakGlassPerson stores a new break-glass person and its first passkey in
// one store transaction. It accepts the add whatever the current count. The
// caller names the new person in its authorization. The service makes the ID
// of the person, checks its input and the passkey, and writes one entry that
// names both records with their stable IDs: its object is the principal
// reference and its changes name the first passkey. It calls the store once
// and never adds the passkey on its own, so a failed passkey write leaves no
// person.
func (s *Service) AddBreakGlassPerson(
	ctx context.Context, a *Actor, in principal.Input, first mfa.Passkey,
) (principal.Principal, mfa.Passkey, error) {
	if err := s.checkAddCaller(ctx, a, in.Kind); err != nil {
		return principal.Principal{}, mfa.Passkey{}, err
	}

	displayName := in.DisplayName
	if displayName == "" {
		displayName = in.Subject
	}

	at := s.now()
	id := ident.NewID(principal.IDPrefix)
	p := principal.Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          id,
		Subject:     in.Subject,
		DisplayName: displayName,
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  true,
	}

	if err := p.Validate(); err != nil {
		return principal.Principal{}, mfa.Passkey{},
			s.refuse(ctx, a.Entry, on(ActionAddRefused, principal.Ref(id)), "the person is not valid", err)
	}

	first = s.newPasskeyOf(first, id)

	// Defense in depth: the HTTP adapter, mfa.Passkey.Validate and the store
	// check the key too. This check stays so that the service refuses a key
	// that the sign-in cannot use, and it does not rely on them.
	addRefused := on(ActionAddRefused, principal.Ref(id))
	if err := s.checkPublicKey(ctx, a, addRefused, "the passkey is not valid", first.PublicKey); err != nil {
		return principal.Principal{}, mfa.Passkey{}, err
	}

	// Defense in depth: the store checks the passkey again before it inserts
	// it. This check stays so that a value that no store must hold never
	// reaches the store or an audit entry.
	if err := first.Validate(); err != nil {
		return principal.Principal{}, mfa.Passkey{},
			s.refuse(ctx, a.Entry, on(ActionAddRefused, principal.Ref(id)), "the passkey is not valid", err)
	}

	entry := s.entry(a.Entry, ActionPasskeyAdded, principal.Ref(id), audit.KindChange, audit.OutcomeSuccess)
	entry.Changes = []audit.Change{{Key: "passkey", Old: nil, New: first.ID, Layer: "", TakesEffect: ""}}

	if err := s.store.AddBreakGlassPerson(ctx, p, first, entry); err != nil {
		return principal.Principal{}, mfa.Passkey{}, s.refuse(
			ctx, a.Entry, on(ActionAddRefused, principal.Ref(id)), "store refused the add", err,
		)
	}

	s.glass.add(first.CredentialID)

	return p, first, nil
}

// RotatePasskey replaces the passkey oldID of the person personID with next,
// in one transaction: the new passkey is stored before the old one ends, so
// no commit leaves the person without a working credential. It calls the
// rotation method of the store, never an add and then a remove. The caller
// names the person in its authorization; the service checks the IDs, the
// action of the route, the fresh sign-in of the session of the caller, that
// the person is a break-glass account, and that the caller holds the actions
// that the grants of the account give. It returns mfa.ErrNotFound for a
// person that is not a break-glass account, an error that wraps
// identity.ErrDenied for a caller that fails the action or the fresh sign-in,
// and mfa.ErrOutsideReach for a caller whose reach does not cover the reach
// of the person. Each refusal writes one denial entry.
func (s *Service) RotatePasskey(ctx context.Context, a *Actor, personID, oldID string, next mfa.Passkey) error {
	if a == nil {
		return s.refuseNilActor(ctx, ActionRotateRefused)
	}
	object := Object(oldID)

	if a.PrincipalID == "" {
		return s.refuse(ctx, a.Entry, on(ActionRotateRefused, object), "no caller", mfa.ErrWrongPerson)
	}

	// Defense in depth: the HTTP adapter checks the IDs of the path and the
	// body. These checks stay so that no invalid ID reaches the store or the
	// audit object.
	if !ident.Valid(personID, mfa.MaxIDLength) || !ident.Valid(oldID, mfa.MaxIDLength) {
		return s.refuse(ctx, a.Entry, on(ActionRotateRefused, unknownObject), "ID not valid", mfa.ErrNotFound)
	}

	// The action, the fresh sign-in and the reach of the account: the route
	// checks the action, and the HTTP adapter checks the fresh sign-in; each
	// check here does not rely on them, so that a new caller of the service
	// cannot skip one. The reach check follows below: the reach of the caller
	// must cover the reach of the person, or the rotation would hand the caller
	// the account.
	if err := s.checkManagePrincipals(ctx, a, ActionRotateRefused, object); err != nil {
		return err
	}

	if err := s.checkFreshSignIn(ctx, a, ActionRotateRefused, object); err != nil {
		return err
	}

	// Defense in depth: the HTTP handler rotates only the passkey of a
	// break-glass account, and the store checks the locked principal row
	// again. This check does not rely on them. It stays so that a new caller
	// cannot skip it and rotate the passkey of another person.
	if err := s.checkBreakGlassPerson(ctx, a, ActionRotateRefused, personID); err != nil {
		return err
	}

	if err := s.checkTargetReach(ctx, a, object, personID); err != nil {
		return err
	}

	next = s.newPasskeyOf(next, personID)

	// Defense in depth: the HTTP adapter, mfa.Passkey.Validate and the store
	// check the key too. This check stays so that the service refuses a key
	// that the sign-in cannot use, and it does not rely on them.
	rotateRefused := on(ActionRotateRefused, object)
	if err := s.checkPublicKey(ctx, a, rotateRefused, "the new passkey is not valid", next.PublicKey); err != nil {
		return err
	}

	// Defense in depth: the store checks the passkey again before it inserts
	// it. This check stays so that a value that no store must hold never
	// reaches the store or the audit entry.
	if err := next.Validate(); err != nil {
		return s.refuse(ctx, a.Entry, on(ActionRotateRefused, object), "the new passkey is not valid", err)
	}

	old, newID := oldID, next.ID
	e := s.entry(a.Entry, ActionPasskeyRotated, Object(next.ID), audit.KindChange, audit.OutcomeSuccess)
	e.Changes = []audit.Change{
		{Key: "oldPasskey", Old: &old, New: "", Layer: "", TakesEffect: ""},
		{Key: "newPasskey", Old: nil, New: newID, Layer: "", TakesEffect: ""},
	}

	if err := s.store.RotatePasskey(ctx, personID, oldID, next, e); err != nil {
		return s.refuse(ctx, a.Entry, on(ActionRotateRefused, object), "store refused the rotation", err)
	}

	s.glass.add(next.CredentialID)

	return nil
}

// badKeyCause is the cause of the refusal entry of a public key that is not a
// COSE key of an accepted algorithm.
const badKeyCause = "the public key is not a COSE key of an accepted algorithm"

// newPasskeyOf returns p as a new passkey of the person personID: the time of
// the add is now, it has no use and no suspension, and it gets a new ID when
// it has none.
func (s *Service) newPasskeyOf(p mfa.Passkey, personID string) mfa.Passkey {
	p.PersonID = personID
	p.CreatedAt = s.now()
	p.LastUsedAt = time.Time{}
	p.SuspendedAt = time.Time{}

	if p.ID == "" {
		p.ID = ident.NewID(mfa.PasskeyIDPrefix)
	}

	return p
}

// checkPublicKey refuses the public key of a new passkey, for the target
// tg. A key with no bytes or more than mfa.MaxPublicKeyBytes gets the refusal
// with sizeCause, the cause of the check of the whole passkey. A key that is
// not a COSE key of an algorithm of mfa.AcceptedAlgorithms gets the refusal
// with badKeyCause. Each refusal writes one denial entry and wraps
// mfa.ErrInvalid.
func (s *Service) checkPublicKey(ctx context.Context, a *Actor, tg target, sizeCause string, key []byte) error {
	if len(key) == 0 || len(key) > mfa.MaxPublicKeyBytes {
		return s.refuse(ctx, a.Entry, tg, sizeCause, fmt.Errorf("%w: public key has %d bytes, want 1 to %d",
			mfa.ErrInvalid, len(key), mfa.MaxPublicKeyBytes))
	}

	if err := mfa.ValidatePublicKey(key); err != nil {
		return s.refuse(ctx, a.Entry, tg, badKeyCause, err)
	}

	return nil
}

// checkAddCaller checks the caller and the kind of the add of a break-glass
// person. Each refusal writes one entry of ActionAddRefused.
func (s *Service) checkAddCaller(ctx context.Context, a *Actor, kind principal.Kind) error {
	if a == nil {
		return s.refuseNilActor(ctx, ActionAddRefused)
	}

	if a.PrincipalID == "" {
		return s.refuse(ctx, a.Entry, on(ActionAddRefused, unknownObject), "no caller", mfa.ErrWrongPerson)
	}

	// Defense in depth: the route checks the action and the HTTP adapter checks
	// the fresh sign-in. Each check here does not rely on them, so that a new
	// caller of the service cannot add a break-glass account with a passkey of
	// its choice. The add makes the account, so there is no grant of it to reach.
	if err := s.checkManagePrincipals(ctx, a, ActionAddRefused, unknownObject); err != nil {
		return err
	}

	if err := s.checkFreshSignIn(ctx, a, ActionAddRefused, unknownObject); err != nil {
		return err
	}

	// Defense in depth: the HTTP adapter sends a person only. This check stays
	// so that no caller makes another kind of principal a break-glass account.
	if kind != "" && kind != principal.KindPerson {
		return s.refuse(
			ctx, a.Entry, on(ActionAddRefused, unknownObject), "a break-glass account is a person",
			fmt.Errorf("%w: a break-glass account is a person, not a %s", principal.ErrBreakGlassKind, kind),
		)
	}

	return nil
}

// checkManagePrincipals refuses a caller that does not hold
// server:manage-principals on the installation. The refusal entry has the
// action refused. With no Authorizer wired, only an administrator of the
// identity layer passes. A caller with no principal record refuses. This
// fails closed.
func (s *Service) checkManagePrincipals(ctx context.Context, a *Actor, refused, object string) error {
	// Defense in depth: the HTTP handler always sets the caller of a change of
	// a break-glass account. This check stays so that a new caller with no
	// principal record is refused and never reaches the authorizer.
	if a.Caller == nil {
		return s.refuse(ctx, a.Entry, on(refused, object), "the caller does not hold the action",
			fmt.Errorf("%w: the caller has no principal record", identity.ErrDenied))
	}

	if s.authz == nil {
		// Defense in depth: the Config keeps the Authorizer optional, so a
		// Service can be built without one. This check stays so that such a
		// Service lets only an administrator rotate a break-glass passkey.
		if a.Caller.Admin {
			return nil
		}

		return s.refuse(ctx, a.Entry, on(refused, object), "the caller does not hold the action",
			fmt.Errorf("%w: only an administrator changes a break-glass account "+
				"when the service cannot check the action", identity.ErrDenied))
	}

	err := s.authz.Authorize(ctx, *a.Caller, identity.ActionServerManagePrincipals, identity.ServerObject())
	if err != nil {
		return s.refuse(ctx, a.Entry, on(refused, object), "the caller does not hold the action",
			fmt.Errorf("%w: %s does not hold %s on the installation: %w",
				identity.ErrDenied, a.Caller.Subject, identity.ActionServerManagePrincipals, err))
	}

	return nil
}

// checkFreshSignIn refuses a caller whose console session has no sign-in in
// the window: a zero time, a sign-in older than the window, and a sign-in
// after now all refuse, and so does an actor whose fresh step did not count
// (Actor.Fresh), for example a sign-in with a recovery code. The HTTP adapter checks the same session; this check
// does not rely on it. The window is the fresh-authentication window of the session
// policy, passed through Config.FreshWindow; no second window exists. With no
// window wired, or a window of 0, no sign-in is fresh: this fails closed. The
// refusal entry has the action refused.
func (s *Service) checkFreshSignIn(ctx context.Context, a *Actor, refused, object string) error {
	var window time.Duration
	if s.freshWindow != nil {
		window = s.freshWindow(ctx)
	}

	if a.Fresh && sessionauth.Fresh(s.now(), a.SignedInAt, window) {
		return nil
	}

	return s.refuse(ctx, a.Entry, on(refused, object), "no fresh sign-in",
		fmt.Errorf("%w: the sign-in of the console session of the caller is missing or older than %s",
			identity.ErrDenied, window))
}

// checkTargetReach returns nil only when the reach of the caller covers the
// reach of the person personID, as Service.checkReach of the local user
// service does for a reset. A rotation hands the caller the account at its
// next sign-in, so the caller must already hold what the person holds. An
// empty ID, a caller with no principal, no reach config and a reach that
// cannot be read refuse with mfa.ErrOutsideReach. Each refusal writes one
// denial entry through refuse. If that write fails, the error still holds
// mfa.ErrOutsideReach, so the rotation is refused.
func (s *Service) checkTargetReach(ctx context.Context, a *Actor, object, personID string) error {
	const cause = "the reach of the caller does not cover the reach of the person"

	err := s.coverReach(ctx, a.PrincipalID, personID)
	if err == nil {
		return nil
	}

	return s.refuse(ctx, a.Entry, on(ActionRotateRefused, object), cause, err)
}

// coverReach compares the reach of the principal holder with the reach of the
// principal target. It wraps each failure in mfa.ErrOutsideReach.
func (s *Service) coverReach(ctx context.Context, holder, target string) error {
	// Defense in depth: RotatePasskey and the HTTP adapter refuse an empty ID
	// and a caller with no principal. These checks stay so that a new caller
	// cannot reach a reach read with an empty ID, and they do not rely on them.
	// No exported method reaches this check alone, because RotatePasskey
	// refuses both empty IDs first, so its test calls coverReach directly.
	if holder == "" || target == "" {
		return fmt.Errorf("%w: the caller or the person has no principal ID", mfa.ErrOutsideReach)
	}

	if s.reach == nil {
		return fmt.Errorf("%w: the service has no reach config", mfa.ErrOutsideReach)
	}

	callerReach, err := access.ReachOf(ctx, *s.reach, holder)
	if err != nil {
		return fmt.Errorf("%w: read the reach of the caller: %w", mfa.ErrOutsideReach, err)
	}

	personReach, err := access.TargetReachOf(ctx, *s.reach, target)
	if err != nil {
		return fmt.Errorf("%w: read the reach of the person: %w", mfa.ErrOutsideReach, err)
	}

	missing, err := callerReach.Missing(ctx, personReach)
	if err != nil {
		return fmt.Errorf("%w: compare the reaches: %w", mfa.ErrOutsideReach, err)
	}

	if len(missing) > 0 {
		return access.WithBreakGlassHint(ctx, mfa.ErrOutsideReach, callerReach, personReach, missing)
	}

	return nil
}

// entry returns the entry of base of the action on object at the time of the
// service, with the kind and the outcome.
func (s *Service) entry(base audit.Entry, action, object string, kind audit.Kind, outcome audit.Outcome) audit.Entry {
	e := base
	e.At = s.now()
	e.Namespace = audit.ServerScope
	e.Kind = kind
	e.Outcome = outcome
	e.Action = action
	e.Object = object

	return e
}

// target is the action and the object of an audit entry.
type target struct {
	action string
	object string
}

// on returns the target of action on object.
func on(action, object string) target {
	return target{action: action, object: object}
}

// denyTimeout is the longest time that the append of a refusal takes.
const denyTimeout = 5 * time.Second

// finishTimeout is the longest time that the checks of the end of a sign-in
// take. It applies also to a client that waits.
const finishTimeout = 10 * time.Second

// refuse appends the entry of a refusal of the target with the cause, and
// returns err. A refusal that shows a check of a response or of the owner of
// a ceremony is a security entry. A refused append joins its error to err:
// the refusal changed nothing, and the caller still refuses.
func (s *Service) refuse(ctx context.Context, base audit.Entry, tg target, cause string, err error) error {
	outcome := audit.OutcomeDenied
	if errors.Is(err, mfa.ErrUnavailable) {
		outcome = audit.OutcomeFailure
	}

	kind := audit.KindChange
	if errors.Is(err, mfa.ErrVerification) || errors.Is(err, mfa.ErrWrongPerson) ||
		errors.Is(err, mfa.ErrSuspended) {
		kind = audit.KindSecurity
	}

	e := s.entry(base, tg.action, tg.object, kind, outcome)
	e.Changes = []audit.Change{{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	// A client that goes away cannot stop the entry of its own refusal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denyTimeout)
	defer cancel()

	if errors.Is(err, access.ErrLastSiteAdministrator) {
		// The provider and the settings routes write the same reason, so one
		// search finds each refusal of the rule.
		e.Reason = errcode.AccessLastSiteAdministrator
	}

	if _, appendErr := s.audit.AppendServer(ctx, e); appendErr != nil {
		s.log.ErrorContext(ctx, "append the audit entry of a passkey refusal", slog.String("action", tg.action),
			slog.String("error", appendErr.Error()))

		return errors.Join(err, fmt.Errorf("append the audit entry of a refusal: %w", appendErr))
	}

	return err
}

// refuseNilActor appends the denial entry of a call with a nil Actor for the
// refused action, and returns ErrMissingActor. With no Actor there is no
// caller and no request data, so the entry has the subject of the server and
// the API channel. A refused append is joined to ErrMissingActor, so the
// caller still refuses.
func (s *Service) refuseNilActor(ctx context.Context, refused string) error {
	base := audit.Entry{
		At: time.Time{}, Namespace: audit.ServerScope, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: "", Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeDenied,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "",
		JobID: "", Reason: "", Origin: nil,
	}

	return s.refuse(ctx, base, on(refused, unknownObject), "no actor", ErrMissingActor)
}

// newChallenge stores a new challenge for the kind, the person, the pending
// sign-in and the session of want, and returns its bytes. It sets
// the times of the challenge.
func (s *Service) newChallenge(ctx context.Context, want *mfa.Challenge) ([]byte, error) {
	b, err := randomChallenge()
	if err != nil {
		return nil, err
	}

	at := s.now()
	c := *want
	c.CreatedAt, c.ExpiresAt = at, mfa.ChallengeExpiry(at)

	if err := s.store.CreateChallenge(ctx, c, mfa.DigestOf(b)); err != nil {
		return nil, fmt.Errorf("store the challenge: %w", err)
	}

	return b, nil
}

// randomChallenge returns the bytes of a new challenge.
func randomChallenge() ([]byte, error) {
	b := make([]byte, mfa.ChallengeBytes)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("%w: random bytes: %w", mfa.ErrUnavailable, err)
	}

	return b, nil
}

// replayMargin is how long a replay record lives after the end of its
// challenge. It is far above the difference between the clocks of two servers,
// so no server deletes a record while another one still accepts the cookie.
const replayMargin = mfa.ChallengeLifetime

// useOnce writes the replay record of the sign-in start. It returns
// mfa.ErrVerification for a start that a response used before, and
// mfa.ErrUnavailable for a record that cannot be written: without it, nothing
// proves that the response is new.
func (s *Service) useOnce(ctx context.Context, start *signinchallenge.Claims) error {
	d := session.TicketDigest(mfa.DigestOf(start.Challenge[:]))

	err := s.used.UseTicket(ctx, signinchallenge.Records, d, s.now(), start.ExpiresAt.Add(replayMargin))

	switch {
	case err == nil:
		return nil
	case errors.Is(err, session.ErrReplay):
		return fmt.Errorf("%w: %w", mfa.ErrVerification, err)
	default:
		return fmt.Errorf("%w: record the used response: %w", mfa.ErrUnavailable, err)
	}
}

// useCause returns the cause of the refusal entry of an error of useOnce.
func useCause(err error) string {
	if errors.Is(err, session.ErrReplay) {
		return "response used before"
	}

	return "use of the response cannot be recorded"
}

// matchSignIn reads the head of response and compares its challenge with the
// challenge of start. The head that it returns holds the challenge of start,
// so the relying party checks the response against the sealed value and never
// against a value of the request.
func (s *Service) matchSignIn(
	start *signinchallenge.Claims, response []byte,
) (mfa.ResponseHead, mfa.Challenge, error) {
	var (
		noHead mfa.ResponseHead
		none   mfa.Challenge
	)

	h, err := s.head(response)
	if err != nil {
		return noHead, none, err
	}

	// Defense in depth: the open of the cookie checks the expiry too. This
	// check stays so that a caller that keeps a start cannot use it after its
	// end, and it also refuses a start with a longer life than a ceremony has.
	if !s.now().Before(start.ExpiresAt) || start.ExpiresAt.After(mfa.ChallengeExpiry(start.CreatedAt)) {
		return noHead, none, fmt.Errorf("%w: the challenge expired", mfa.ErrNotFound)
	}

	if subtle.ConstantTimeCompare(h.Challenge, start.Challenge[:]) != 1 {
		return noHead, none, fmt.Errorf("%w: the response has the challenge of another start", mfa.ErrNotFound)
	}

	h.Challenge = start.Challenge[:]

	return h, mfa.Challenge{
		CreatedAt: start.CreatedAt, ExpiresAt: start.ExpiresAt, Kind: mfa.Ceremony(start.Kind),
		PersonID: "", PendingID: "", SessionID: "",
	}, nil
}

// take reads the head of response and takes its challenge from the store,
// so that the challenge works once, also when a later check fails.
func (s *Service) take(ctx context.Context, response []byte) (mfa.ResponseHead, mfa.Challenge, error) {
	h, err := s.head(response)
	if err != nil {
		return mfa.ResponseHead{}, mfa.Challenge{}, err
	}

	c, err := s.store.TakeChallenge(ctx, mfa.DigestOf(h.Challenge), s.now())
	if err != nil {
		return mfa.ResponseHead{}, mfa.Challenge{}, fmt.Errorf("take the challenge: %w", err)
	}

	return h, c, nil
}

// head reads the head of response.
func (s *Service) head(response []byte) (mfa.ResponseHead, error) {
	// Defense in depth: the HTTP adapter limits the body, and the relying
	// party adapter checks the size too. This check stays so that no parser
	// reads a larger response from a new caller.
	if len(response) == 0 || len(response) > mfa.MaxResponseBytes {
		return mfa.ResponseHead{}, fmt.Errorf("%w: the response has %d bytes", mfa.ErrInvalid, len(response))
	}

	h, err := s.rp.Head(response)
	if err != nil {
		return mfa.ResponseHead{}, fmt.Errorf("read the response: %w", err)
	}

	return h, nil
}

// usable returns the passkeys of the person that are not suspended, or
// mfa.ErrNotFound when none is.
func (s *Service) usable(ctx context.Context, personID string) ([]mfa.Passkey, error) {
	if personID == "" {
		return nil, fmt.Errorf("%w: the ceremony names no person", mfa.ErrInvalid)
	}

	keys, err := s.store.Passkeys(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("read the passkeys: %w", err)
	}

	out := make([]mfa.Passkey, 0, len(keys))

	for i := range keys {
		if keys[i].SuspendedAt.IsZero() {
			out = append(out, keys[i])
		}
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("%w: the person has no passkey that is not suspended", mfa.ErrNotFound)
	}

	return out, nil
}

// checkBreakGlassPerson refuses a person that the add or the rotation of
// another account's passkey must not change: an unknown principal, a
// principal that is not a person of the installation, and a person that is
// not a break-glass account. It answers mfa.ErrUnavailable when the store
// cannot read the principal. The refusal entry has the action refusal.
func (s *Service) checkBreakGlassPerson(ctx context.Context, a *Actor, refusal, personID string) error {
	object := Object(personID)

	reader, ok := s.store.(PrincipalReader)
	if !ok {
		return s.refuse(ctx, a.Entry, on(refusal, object), "the store cannot read the principal",
			mfa.ErrUnavailable)
	}

	person, err := reader.GetPrincipal(ctx, personID)
	if err != nil && !errors.Is(err, principal.ErrNotFound) {
		return s.refuse(ctx, a.Entry, on(refusal, object), "the principal cannot be read",
			mfa.ErrUnavailable)
	}

	if err != nil || !person.BreakGlass || person.Kind != principal.KindPerson || person.Namespace != "" {
		return s.refuse(ctx, a.Entry, on(refusal, object), "the person is not a break-glass account",
			mfa.ErrNotFound)
	}

	return nil
}
