package serviceclass

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Sentinel errors of the store.
var (
	// ErrRuleNotFound reports an ID with no stored rule.
	ErrRuleNotFound = errors.New("the service classification rule does not exist")
	// ErrRuleExists reports a new rule whose ID is taken.
	ErrRuleExists = errors.New("the service classification rule exists")
	// ErrRuleStale reports a write with a revision that is not the stored one.
	ErrRuleStale = errors.New("the service classification rule changed")
	// ErrPrincipalNotFound reports an ID or a subject with no external principal
	// of the installation.
	ErrPrincipalNotFound = errors.New("the external principal does not exist")
	// ErrPrincipalUnread reports a stored principal whose external values are not
	// valid.
	ErrPrincipalUnread = errors.New("the server cannot read the external principal")
	// ErrNotClassified reports a principal that no rule classified.
	ErrNotClassified = errors.New("no rule classified the principal")
	// ErrNotClassifiable reports a principal that no rule may change: a break-
	// glass account, a temporary administrator, or a principal that is not a
	// person of the installation.
	ErrNotClassifiable = errors.New("a rule cannot classify the principal")
	// ErrOwnerInvalid reports an owner that is not an enabled person of the
	// installation.
	ErrOwnerInvalid = errors.New("the owner is not an enabled person of the installation")
	// ErrReasonInvalid reports a reason that is not 1 to audit.MaxReasonLen
	// characters on one line.
	ErrReasonInvalid = errors.New("the reason is not valid")
	// ErrFunctionMissing reports a write with no decision or no check.
	ErrFunctionMissing = errors.New("the write has no decision or no check")
)

// UnreadRule names a stored rule whose values are not valid. The store keeps
// the form of the ID and of the revision, so a caller can delete the rule.
type UnreadRule struct {
	ID       RuleID
	Revision int64
}

// RuleSet is every stored rule, in the order of the creation time, then of the
// ID: the rules, and the rules that the server cannot read.
type RuleSet struct {
	Rules  []Rule
	Unread []UnreadRule
}

// Matches is the answer of a preview and of a rule write: the persons that the
// rule matches, and the number of principals whose external values are not
// valid. A caller that shows the set must show Unreadable too.
type Matches struct {
	Set        MatchSet
	Unreadable int
}

// RuleStore keeps the classification rules. Each write runs in one transaction
// with its audit entry: both commit, or neither. The store sets the object of
// the entry and adds the changes. A write returns audit.ErrInvalidEntry for an
// entry that is not valid. No write changes an existing principal.
//
// The store does not check the permission of the caller, and it writes no entry
// for a refusal: the caller does both.
type RuleStore interface {
	// ListClassificationRules returns every rule. A rule that is not valid is in
	// Unread, and is no error.
	ListClassificationRules(ctx context.Context) (RuleSet, error)
	// GetClassificationRule returns the rule id. It returns ErrRuleNotFound, or
	// ErrRulesUnread for a rule that is not valid.
	GetClassificationRule(ctx context.Context, id RuleID) (Rule, error)
	// CreateClassificationRule stores the new rule r. In the transaction it reads
	// the existing persons and calls r.CheckExisting. It returns ErrRuleInvalid
	// for a rule that CreateRule did not make, ErrRuleExists, ErrOwnerInvalid, or
	// the *RefusedError of CheckExisting.
	CreateClassificationRule(ctx context.Context, r Rule, e audit.Entry) (Matches, error)
	// UpdateClassificationRule applies w to the stored rule id with the revision,
	// and calls CheckExisting as CreateClassificationRule does, also for the same
	// glob. It returns the new rule. It returns the errors of
	// GetClassificationRule and CreateClassificationRule, and ErrRuleStale for
	// another revision.
	UpdateClassificationRule(
		ctx context.Context, id RuleID, revision int64, w RuleWrite, e audit.Entry,
	) (Rule, Matches, error)
	// DeleteClassificationRule removes the rule id with the revision, also a rule
	// that is not valid. The principals that it classified keep their
	// classification. It returns ErrRuleNotFound, or ErrRuleStale for another
	// revision.
	DeleteClassificationRule(ctx context.Context, id RuleID, revision int64, e audit.Entry) error
	// PreviewClassificationRule returns the persons that r matches now, and
	// changes nothing. It returns ErrRuleInvalid for the zero rule.
	PreviewClassificationRule(ctx context.Context, r Rule) (Matches, error)
}

// Decide returns what the rules make of p at the sign-in try. A store runs it
// in the transaction of the sign-in, with the rules and the principal that it
// read there, and can run it again after it took the lock of the rule writes, so
// it only computes. DecideSignIn is the one that the server uses.
type Decide func(try Attempt, rules RuleSet, p Principal) (Decision, error)

// DecideSignIn is the Decide of a sign-in: ClassifySignIn, or ClassifyUnread
// when the server cannot read each rule. A new account is a person with no
// username that never signed in.
func DecideSignIn(try Attempt, rules RuleSet, p Principal) (Decision, error) {
	if len(rules.Unread) > 0 {
		return ClassifyUnread(p)
	}

	return ClassifySignIn(rules.Rules, p, try)
}

// Ended is what a classification of a person ended and left. The store ended
// the sessions and the tokens. The memberships and the grants stay. The
// triggers are those that use the rights of the person. An executor holds a
// running job, and a waiting job is each other open one. Agents are the IDs of
// the agents that the classification leaves with no active sponsor.
type Ended struct {
	Agents      []string
	Sessions    int64
	Tokens      int64
	Groups      int64
	Grants      int64
	Triggers    int64
	RunningJobs int64
	WaitingJobs int64
}

// SignInResult is the principal after a sign-in, and the decision for it. Only
// a principal of the kind principal.KindPerson may get a session. Ended is zero
// unless the sign-in classified an existing person. UsernameKept reports that
// the username changed and that the store kept the old one, because the server
// cannot read a rule.
type SignInResult struct {
	Principal    Principal
	Decision     Decision
	Ended        Ended
	UsernameKept bool
}

// ClassifyError is a refused classification. It names the rule and the
// principal for the audit entry of the refusal, and unwraps to the cause.
type ClassifyError struct {
	Err         error
	RuleID      RuleID
	PrincipalID string
}

// Error names the rule, the principal and the cause.
func (e *ClassifyError) Error() string {
	return fmt.Sprintf("rule %s cannot classify principal %s: %v", e.RuleID, e.PrincipalID, e.Err)
}

// Unwrap returns the cause.
func (e *ClassifyError) Unwrap() error { return e.Err }

// Reason is the reason of the removal of a classification. Only NewReason makes
// one. The zero value is no reason.
type Reason struct {
	text string
}

// NewReason returns the reason s. It returns ErrReasonInvalid for a text that
// is empty, that has more than audit.MaxReasonLen characters, or that holds a
// line break or another hidden character.
func NewReason(s string) (Reason, error) {
	if strings.TrimSpace(s) == "" {
		return Reason{}, fmt.Errorf("%w: missing reason", ErrReasonInvalid)
	}

	if err := audit.ValidateReason(s); err != nil {
		return Reason{}, fmt.Errorf("%w: %w", ErrReasonInvalid, err)
	}

	return Reason{text: s}, nil
}

// String returns the text of the reason.
func (r Reason) String() string { return r.text }

// Check decides whether the caller may make the principal id a person again:
// the reach of the caller must cover the reach of the principal. A store runs
// it in the transaction of the removal, before the first change, with the reads
// of that transaction. An error refuses the removal.
type Check func(ctx context.Context, r access.ReachReads, id string) error

// PrincipalStore keeps the username, the classification and the owner of the
// external principals. It is the only port that changes the kind of a stored
// principal. The transactions, the audit entries and the refusals are as in
// RuleStore. A principal is found by its ID or by its subject, never by its
// username.
type PrincipalStore interface {
	// GetExternalPrincipal returns the principal id. It returns
	// ErrPrincipalNotFound for a principal that no account of a sign-in provider
	// has, and ErrPrincipalUnread for stored values that are not valid.
	GetExternalPrincipal(ctx context.Context, id string) (Principal, error)
	// CreateOnSignIn stores the new person p with the username of try. In one
	// transaction it takes the lock of the rule writes, reads the rules and runs
	// decide. For OutcomeClassified it stores p as a service principal, so p is
	// never a person. It gives no grant. An error of decide stores nothing. It
	// returns ErrPrincipalInvalid for a principal that no account can have,
	// ErrFunctionMissing for a nil decide, and principal.ErrAlreadyExists when the
	// ID or the subject is taken: the caller then calls ClassifyOnSignIn.
	CreateOnSignIn(
		ctx context.Context, p principal.Principal, try Attempt, decide Decide, e audit.Entry,
	) (SignInResult, error)
	// ClassifyOnSignIn runs decide for the stored principal with the subject and
	// stores the username of try. The rules, the principal, the decision and the
	// write are in one transaction, which takes the lock of the rule writes when
	// it changes something. When nothing changes, it writes no entry.
	//
	// OutcomeClassified makes a person a service principal, ends the console
	// sessions, revokes the personal tokens and adds each count of Ended to the
	// entry. The sign-in factors stay. The store refuses it with a *ClassifyError
	// that wraps ErrNotClassifiable, or access.ErrLastSiteAdministrator when no
	// site administrator who can sign in would remain.
	//
	// While the server cannot read a rule, the store keeps the old username, and
	// an entry records each sign-in with another one. It returns the error of
	// decide, ErrPrincipalNotFound, ErrPrincipalUnread, ErrFunctionMissing for a
	// nil decide, and ErrNotClassifiable for a break-glass account and a temporary
	// administrator. An error changes nothing.
	ClassifyOnSignIn(
		ctx context.Context, subject string, try Attempt, decide Decide, e audit.Entry,
	) (SignInResult, error)
	// SetExternalOwner stores the person who answers for the classified principal
	// id. An empty ownerID removes the owner. It returns ErrPrincipalNotFound,
	// ErrPrincipalUnread, ErrNotClassified, or ErrOwnerInvalid.
	SetExternalOwner(ctx context.Context, id, ownerID string, e audit.Entry) error
	// RemoveClassification makes the principal id a person with no owner, and
	// keeps the username. For stored values that are not valid it removes all of
	// them. The ended sessions and the revoked tokens stay ended. It returns the
	// number of the sign-in factors that work again. It returns ErrReasonInvalid
	// for the zero reason, ErrFunctionMissing for a nil check,
	// ErrPrincipalNotFound, ErrNotClassified, or the error of check.
	RemoveClassification(
		ctx context.Context, id string, reason Reason, e audit.Entry, check Check,
	) (int64, error)
}

// ClassReader reads whether a principal has a classification.
type ClassReader interface {
	// IsClassified reports whether the principal with the ID principalID has a
	// classification. A principal that does not exist, and a principal with no
	// account, have none. A row with a part of the values counts as a
	// classification. An error means that the answer is not known.
	IsClassified(ctx context.Context, principalID string) (bool, error)
}

// Store keeps the rules and the external principals.
type Store interface {
	ClassReader
	RuleStore
	PrincipalStore
}
