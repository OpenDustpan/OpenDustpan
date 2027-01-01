package mfasvc

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Audit actions of the enrollment codes. They are not authorization actions.
const (
	ActionEnrollmentCodeIssued  = "enrollment-code.issued"
	ActionEnrollmentCodeUsed    = "enrollment-code.used"
	ActionEnrollmentCodeRevoked = stepup.ActionEnrollmentCodeRevoked
	ActionEnrollmentCodeExpired = "enrollment-code.expired"
	ActionEnrollmentCodeRefused = "enrollment-code.refused"
)

// enrollmentCodeBytes is the count of random bytes of a code: 128 bits.
const enrollmentCodeBytes = 16

// enrollmentIDPrefix is the prefix of the ID of an enrollment code.
const enrollmentIDPrefix = "enc-"

// EnrollmentCodesConfig holds the dependencies of EnrollmentCodes. Now and Log
// may be nil. A nil Authorizer, Reach or FreshWindow fails closed, as in
// Config.
type EnrollmentCodesConfig struct {
	Store mfa.EnrollmentCodeStore
	Audit Auditor
	// Locks holds the count of wrong factors of each person. A wrong
	// enrollment code counts there too.
	Locks       FactorLocks
	Now         func() time.Time
	Log         *slog.Logger
	Authorizer  identity.Authorizer
	Reach       *access.ReachConfig
	FreshWindow func(ctx context.Context) time.Duration
	// Life returns the life of a new code. An error refuses the issue.
	Life func(ctx context.Context) (time.Duration, error)
}

// EnrollmentCodes issues, shows, revokes and takes the enrollment codes. A code
// is the proof that lets a person with no factor enroll the first one, because
// a stolen session does not hold it.
type EnrollmentCodes struct {
	guards

	store mfa.EnrollmentCodeStore
	locks factorCounter
	life  func(ctx context.Context) (time.Duration, error)
}

const (
	depAudit = "audit"
	depLocks = "locks"
)

// NewEnrollmentCodes returns an EnrollmentCodes. It returns
// ErrMissingDependency for a required dependency that is nil.
func NewEnrollmentCodes(cfg EnrollmentCodesConfig) (*EnrollmentCodes, error) {
	for name, missing := range map[string]bool{
		"enrollment code store": cfg.Store == nil, depAudit: cfg.Audit == nil, depLocks: cfg.Locks == nil,
		"life of the codes": cfg.Life == nil,
	} {
		if missing {
			return nil, fmt.Errorf("%w: %s", ErrMissingDependency, name)
		}
	}

	now, log := cfg.Now, cfg.Log
	if now == nil {
		now = time.Now
	}

	if log == nil {
		log = slog.Default()
	}

	return &EnrollmentCodes{
		audit: cfg.Audit, now: now, log: log, authz: cfg.Authorizer, reach: cfg.Reach, freshWindow: cfg.FreshWindow,
		store: cfg.Store, locks: factorCounter{locks: cfg.Locks, now: now}, life: cfg.Life,
	}, nil
}

// IssueInput is the request for an enrollment code of the person PersonID.
// The server keeps Reason in the audit log.
type IssueInput struct {
	PersonID string
	Reason   string
}

// IssuedCode is a new enrollment code. Text is the code: it is a secret, and
// the server cannot show it again.
type IssuedCode struct {
	mfa.EnrollmentCode

	Text string
}

// Issue makes a code for the person of in, and ends the earlier code of the
// person. The caller needs the action, a fresh step, a reason and a reach that
// covers the person, and cannot issue a code for their own account. It returns
// mfa.ErrInvalid for a wrong reason or life and for a principal that is not a
// person that exists, mfa.ErrOutsideReach, and an error that wraps
// identity.ErrDenied. Each refusal writes one denial entry.
func (s *EnrollmentCodes) Issue(ctx context.Context, a *Actor, in IssueInput) (IssuedCode, error) {
	var none IssuedCode

	if err := s.checkCaller(ctx, a, in.PersonID); err != nil {
		return none, err
	}

	refused := on(ActionEnrollmentCodeRefused, principal.Ref(in.PersonID))

	// Defense in depth: the handler refuses a request with no console session.
	// This check stays so that a caller with no principal record, whose own
	// account the check below cannot know, issues no code.
	if a.PrincipalID == "" {
		return none, s.refuse(ctx, a.Entry, refused, "no caller", mfa.ErrWrongPerson)
	}

	// Defense in depth: the handler checks the fresh step too. This check does
	// not rely on it, and no setting turns it off.
	if !a.Fresh {
		return none, s.refuse(ctx, a.Entry, refused, "no fresh step",
			fmt.Errorf("%w: an enrollment code needs a fresh step of the issuer", identity.ErrDenied))
	}

	// Defense in depth: mfa.EnrollmentCode.Validate and the store refuse the own
	// account too.
	if a.PrincipalID == in.PersonID {
		return none, s.refuse(ctx, a.Entry, refused, "the caller asked for a code for their own account",
			fmt.Errorf("%w: another administrator must issue the code", identity.ErrDenied))
	}

	if err := s.checkTargetReach(ctx, a, refused.action, refused.object, in.PersonID); err != nil {
		return none, err
	}

	if err := s.checkEnrollable(ctx, a, refused, in.PersonID); err != nil {
		return none, err
	}

	life, err := s.life(ctx)
	if err != nil {
		return none, s.refuse(ctx, a.Entry, refused, "the life of a code cannot be read",
			fmt.Errorf("%w: read the life of an enrollment code: %w", mfa.ErrUnavailable, err))
	}

	at := s.now().UTC().Truncate(time.Millisecond)
	code := mfa.EnrollmentCode{
		CreatedAt: at, ExpiresAt: at.Add(life), ID: ident.NewID(enrollmentIDPrefix), PersonID: in.PersonID,
		CreatedBy: a.PrincipalID, Reason: in.Reason,
	}

	if err = code.Validate(); err != nil {
		return none, s.refuse(ctx, a.Entry, refused, "the request is not valid", err)
	}

	text := newEnrollmentText()
	e := s.codeEntry(a.Entry, ActionEnrollmentCodeIssued, &code, audit.OutcomeSuccess)
	e.Reason = in.Reason
	e.Changes = append(e.Changes,
		audit.Change{Key: "expiresAt", Old: nil, New: code.ExpiresAt.Format(time.RFC3339), Layer: "", TakesEffect: ""})

	err = s.store.IssueEnrollmentCode(ctx, code, mfa.DigestOf([]byte(text)), func(old mfa.EnrollmentCode) audit.Entry {
		return s.endEntry(a.Entry, ActionEnrollmentCodeRevoked, &old, "a new code replaced it")
	}, &mfa.EnrollmentEntries{
		Success: e, Denial: s.denialOf(a.Entry, in.PersonID, "the store refused the code"),
	})
	if err != nil {
		return none, fmt.Errorf("issue an enrollment code: %w", err)
	}

	return IssuedCode{Text: groupCode(text), EnrollmentCode: code}, nil
}

// Status returns the open code of the person personID with no text, or
// mfa.ErrNotFound. A code that expired is not open.
func (s *EnrollmentCodes) Status(ctx context.Context, a *Actor, personID string) (mfa.EnrollmentCode, error) {
	var none mfa.EnrollmentCode

	if err := s.checkCaller(ctx, a, personID); err != nil {
		return none, err
	}

	code, err := s.store.EnrollmentCodeOf(ctx, personID)
	if err != nil {
		return none, fmt.Errorf("read the enrollment code: %w", err)
	}

	if !s.now().Before(code.ExpiresAt) {
		return none, fmt.Errorf("%w: the enrollment code expired", mfa.ErrNotFound)
	}

	return code, nil
}

// Revoke ends the code id of the person personID. It takes access away, so it
// needs the action and no fresh step.
func (s *EnrollmentCodes) Revoke(ctx context.Context, a *Actor, personID, id string) error {
	if err := s.checkCaller(ctx, a, personID); err != nil {
		return err
	}

	if !ident.Valid(id, mfa.MaxIDLength) {
		return s.refuse(ctx, a.Entry, on(ActionEnrollmentCodeRefused, principal.Ref(personID)), "ID not valid",
			mfa.ErrNotFound)
	}

	code := mfa.EnrollmentCode{
		CreatedAt: time.Time{}, ExpiresAt: time.Time{}, ID: id, PersonID: personID, CreatedBy: "", Reason: "",
	}

	err := s.store.RevokeEnrollmentCode(ctx, personID, id, &mfa.EnrollmentEntries{
		Success: s.endEntry(a.Entry, ActionEnrollmentCodeRevoked, &code, "revoked by an administrator"),
		Denial:  s.denialOf(a.Entry, personID, "no such code"),
	})
	if err != nil {
		return fmt.Errorf("revoke the enrollment code: %w", err)
	}

	return nil
}

// Use takes the code text of the caller a. A code works once. The attempt
// counts in the factor lock of the person before the check, so that parallel
// guesses get no more checks than the limit. A right code clears nothing: only
// a full sign-in clears the count. Each refusal returns ErrSecondFactorFailed
// after one denial entry, or mfa.ErrUnavailable.
//
// The caller must call it before the change that the code allows: a failure
// after it costs the person the code and never gives a factor for free.
func (s *EnrollmentCodes) Use(ctx context.Context, a *Actor, text string) error {
	if a == nil {
		return s.refuseNilActor(ctx, ActionEnrollmentCodeRefused)
	}

	if a.PrincipalID == "" {
		return s.refuse(ctx, a.Entry, on(ActionEnrollmentCodeRefused, unknownPerson), "no caller", mfa.ErrWrongPerson)
	}

	refused := on(ActionEnrollmentCodeRefused, principal.Ref(a.PrincipalID))

	err := s.locks.add(ctx, a.Entry, a.PrincipalID)

	switch {
	case err == nil:
	case errors.Is(err, authgate.ErrNameLocked):
		return s.refuse(ctx, a.Entry, refused, "the factors of the person are locked", ErrSecondFactorFailed)
	default:
		return s.refuse(ctx, a.Entry, refused, "the factor lock cannot be written",
			fmt.Errorf("%w: count the enrollment code: %w", mfa.ErrUnavailable, err))
	}

	plain, ok := parseEnrollmentText(text)
	if !ok {
		return s.refuse(ctx, a.Entry, refused, "wrong enrollment code", ErrSecondFactorFailed)
	}

	e := s.entry(
		a.Entry, ActionEnrollmentCodeUsed, principal.Ref(a.PrincipalID), audit.KindSecurity, audit.OutcomeSuccess,
	)

	err = s.store.UseEnrollmentCode(ctx, a.PrincipalID, mfa.DigestOf([]byte(plain)), s.now(), &mfa.EnrollmentEntries{
		Success: e, Denial: s.denialOf(a.Entry, a.PrincipalID, "wrong code"),
	})

	switch {
	case err == nil:
		return nil
	case errors.Is(err, mfa.ErrNotFound), errors.Is(err, mfa.ErrInvalid):
		// The store wrote the denial in its transaction.
		return ErrSecondFactorFailed
	default:
		return s.refuse(ctx, a.Entry, refused, "the enrollment code cannot be checked",
			fmt.Errorf("%w: use the enrollment code: %w", mfa.ErrUnavailable, err))
	}
}

// Prune deletes the codes that expired, and writes one entry for each one. It
// returns their count.
func (s *EnrollmentCodes) Prune(ctx context.Context) (int64, error) {
	var total int64

	for {
		n, err := s.store.PruneEnrollmentCodes(ctx, s.now(), func(old mfa.EnrollmentCode) audit.Entry {
			return s.endEntry(serverEntry(), ActionEnrollmentCodeExpired, &old, "the life of the code ended")
		})
		if err != nil {
			return total, fmt.Errorf("prune the enrollment codes: %w", err)
		}

		total += n

		if n < mfa.EnrollmentPruneBatch {
			return total, nil
		}
	}
}

// checkCaller runs the checks of an administrator that changes or reads the
// code of a person. Defense in depth: the route checks the action too. This
// check does not rely on it, so that a new caller of the service cannot skip
// it.
func (s *EnrollmentCodes) checkCaller(ctx context.Context, a *Actor, personID string) error {
	if a == nil {
		return s.refuseNilActor(ctx, ActionEnrollmentCodeRefused)
	}

	if !ident.Valid(personID, mfa.MaxIDLength) {
		return s.refuse(
			ctx, a.Entry, on(ActionEnrollmentCodeRefused, unknownPerson), "ID not valid", mfa.ErrNotFound,
		)
	}

	return s.checkAction(
		ctx, a, identity.ActionPrincipalIssueEnrollmentCode, ActionEnrollmentCodeRefused, principal.Ref(personID),
	)
}

// checkEnrollable refuses a principal that needs no enrollment code: a disabled
// person, a break-glass account, which signs in with its passkey only, and the
// demo person, whose password is public.
//
// Defense in depth: the store refuses them too. This check does not rely on it.
func (s *EnrollmentCodes) checkEnrollable(ctx context.Context, a *Actor, refused target, personID string) error {
	// checkTargetReach refused a service with no reach config.
	p, err := s.reach.Principals.GetPrincipal(ctx, personID)

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return s.refuse(ctx, a.Entry, refused, "no such person", fmt.Errorf("%w: %w", mfa.ErrInvalid, err))
	case err != nil:
		return s.refuse(ctx, a.Entry, refused, "the person cannot be read",
			fmt.Errorf("%w: read the person: %w", mfa.ErrUnavailable, err))
	case !p.DisabledAt.IsZero():
		return s.refuse(ctx, a.Entry, refused, "the person is disabled",
			fmt.Errorf("%w: the person is disabled", mfa.ErrInvalid))
	case p.BreakGlass:
		return s.refuse(ctx, a.Entry, refused, "the person is a break-glass account",
			fmt.Errorf("%w: a break-glass account has a passkey only", mfa.ErrInvalid))
	case p.Subject == principal.DemoSubject:
		return s.refuse(ctx, a.Entry, refused, "the person is the demo person",
			fmt.Errorf("%w: the demo person has no second factor", mfa.ErrInvalid))
	default:
		return nil
	}
}

// codeEntry returns the entry of action on the code c of a person.
func (s *EnrollmentCodes) codeEntry(
	base audit.Entry, action string, c *mfa.EnrollmentCode, outcome audit.Outcome,
) audit.Entry {
	e := s.entry(base, action, principal.Ref(c.PersonID), audit.KindSecurity, outcome)
	e.Changes = []audit.Change{{Key: "enrollmentCode", Old: nil, New: c.ID, Layer: "", TakesEffect: ""}}

	return e
}

// endEntry returns the entry of the end of the code c with the cause.
func (s *EnrollmentCodes) endEntry(base audit.Entry, action string, c *mfa.EnrollmentCode, cause string) audit.Entry {
	e := s.codeEntry(base, action, c, audit.OutcomeSuccess)
	e.Changes = append(e.Changes, audit.Change{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""})

	return e
}

// denialOf returns the entry that a store appends for its refusal.
func (s *EnrollmentCodes) denialOf(base audit.Entry, personID, cause string) audit.Entry {
	e := s.entry(
		base, ActionEnrollmentCodeRefused, principal.Ref(personID), audit.KindSecurity, audit.OutcomeDenied,
	)
	e.Changes = []audit.Change{{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	return e
}

// serverEntry returns the base of an entry that the server makes on its own.
func serverEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: audit.ServerScope, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: "", Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "",
		JobID: "", Reason: "", Origin: nil,
	}
}

// codeText is the alphabet of the codes: base32 with no padding.
func codeText() *base32.Encoding { return base32.StdEncoding.WithPadding(base32.NoPadding) }

// newEnrollmentText returns a new code of 128 random bits.
func newEnrollmentText() string {
	b := make([]byte, enrollmentCodeBytes)
	// Read never returns an error: it ends the program when the system gives no
	// random data.
	_, _ = rand.Read(b)

	return codeText().EncodeToString(b)
}

// codeGroup is the count of characters of one group of a code.
const codeGroup = 4

// groupCode returns text in groups that a person can read and type.
func groupCode(text string) string {
	var b strings.Builder

	for i, r := range text {
		if i > 0 && i%codeGroup == 0 {
			b.WriteByte('-')
		}

		b.WriteRune(r)
	}

	return b.String()
}

// parseEnrollmentText returns the code of text with no group signs and in
// upper case. It reports false for a text that no code has.
func parseEnrollmentText(text string) (string, bool) {
	const longest = 64
	if len(text) > longest {
		return "", false
	}

	plain := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(text), "-", ""))

	b, err := codeText().DecodeString(plain)
	if err != nil || len(b) != enrollmentCodeBytes || codeText().EncodeToString(b) != plain {
		return "", false
	}

	return plain, true
}
