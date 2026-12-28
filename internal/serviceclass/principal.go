// Package serviceclass holds the service classification rules and the external
// principals that they classify. An external principal is the principal of an
// account of an identity provider. A rule makes the principal of each account
// that it matches a service principal. It never gives a grant.
//
// The functions decide. The port Store keeps the rules and the principals, and
// its adapters run a decision in the transaction that stores the result.
package serviceclass

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/claimcond"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	// MaxUsernameLength is the longest external username, in bytes.
	MaxUsernameLength = session.MaxUserName
	// maxActorLength is the longest subject of an actor.
	maxActorLength = 255
)

var (
	// ErrPrincipalInvalid reports a principal that is not a valid external
	// principal.
	ErrPrincipalInvalid = errors.New("invalid external principal")
	// ErrUsernameUnknown reports a new account whose identity provider gave no
	// username. No rule can match such an account, so its kind is not known.
	ErrUsernameUnknown = errors.New("the identity provider gave no username")
)

// Fields are the values of an external principal. The subject of Record holds
// the ID of the sign-in provider and the stable ID of the account there, so a
// rename in the provider never changes which principal an account has. Username
// is the last external username that the server read, or empty when it read
// none: a rule matches it, and nothing finds a principal by it. Classification
// names the rule that made the principal a service principal, and is zero when
// no rule did. OwnerID is the ID of the person who answers for the service
// principal, or empty. SignedIn reports whether the account signed in before.
type Fields struct {
	Record         principal.Principal
	Classification Classification
	Username       string
	OwnerID        string
	SignedIn       bool
}

// Principal is an external principal. Only NewPrincipal makes one, so a row
// that no write can make never reaches a rule.
//
// Username and Classification are not in principal.Principal, so
// CreatePrincipal cannot store them without the rules.
type Principal struct {
	f Fields
}

// NewPrincipal returns the external principal with the values f. It returns
// ErrPrincipalInvalid for a principal that no account of a sign-in provider can
// have, and for a person with a classification or an owner.
func NewPrincipal(f Fields) (Principal, error) {
	var none Principal

	if err := checkRecord(f.Record); err != nil {
		return none, err
	}

	if f.Username != "" {
		if err := checkUsername(f.Username); err != nil {
			return none, err
		}
	}

	switch {
	case !principal.ValidID(f.Record.ID):
		return none, invalid("the principal has no valid ID")
	case f.OwnerID != "" && !principal.ValidID(f.OwnerID):
		return none, invalid("the owner " + ident.Echo(f.OwnerID) + " is not a principal ID")
	case !f.Classification.IsZero() && f.Record.Kind != principal.KindService:
		return none, invalid("a principal that a rule classified is not a service principal")
	case f.OwnerID != "" && f.Record.Kind != principal.KindService:
		return none, invalid("a principal with an owner is not a service principal")
	}

	return Principal{f: f}, nil
}

// Fields returns the values of the principal.
func (p Principal) Fields() Fields { return p.f }

// checkRecord returns ErrPrincipalInvalid for a principal that no account of a
// sign-in provider can have: a break-glass account, a principal of a namespace,
// a record that only the server makes, a local user, and a kind other than a
// person and a service principal.
func checkRecord(p principal.Principal) error {
	// Defense in depth: SignInPrincipal of the principal service refuses these
	// records too. This check stays so that no rule ever changes the kind of a
	// break-glass account, an agent, a local user or a record that only the
	// server makes. It does not rely on that service.
	switch {
	case p.BreakGlass:
		return invalid("a break-glass account is not an external principal")
	case p.Namespace != "":
		return invalid("a principal of a namespace is not an external principal")
	case p.Source == principal.SourceBuiltin:
		return invalid("a principal that the server makes is not an external principal")
	case p.Kind != principal.KindPerson && p.Kind != principal.KindService:
		return invalid("an external principal is a person or a service principal")
	case !IsExternalSubject(p.Subject):
		return invalid("the subject " + ident.Echo(p.Subject) + " is not of a sign-in provider")
	}

	if err := p.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrPrincipalInvalid, err)
	}

	return nil
}

// IsExternalSubject reports whether subject is of an account of a sign-in
// provider: "<provider ID>:<stable ID>", with a provider that is not the one of
// the local users or of the dev sign-in.
func IsExternalSubject(subject string) bool {
	provider, id, _ := strings.Cut(subject, ":")

	return session.ValidProviderID(provider) && provider != session.LocalProviderID &&
		provider != session.DevProviderID && id != ""
}

// checkUsername accepts each username that the check of a sign-in accepts. A
// stricter rule here would refuse the sign-in of a person who has such a name.
func checkUsername(s string) error {
	if len(s) > MaxUsernameLength || !session.IsDisplayText(s) {
		return invalid(fmt.Sprintf("the external username is longer than %d bytes or holds a hidden character",
			MaxUsernameLength))
	}

	return nil
}

func invalid(text string) error {
	return fmt.Errorf("%w: %s", ErrPrincipalInvalid, text)
}

// storedTime returns t with the precision of a stored time, in UTC. The zero
// time stays zero.
func storedTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}

	return t.UTC().Truncate(time.Millisecond)
}

// Classification records that a rule made a person a service principal: the ID
// of the rule, the time and the subject that acted. ClassifyNew and
// ClassifySignIn make one from a rule that matches. StoredClassification reads
// one back. The zero value means "not classified".
type Classification struct {
	at     time.Time
	ruleID RuleID
	by     string
}

// StoredClassification returns the classification of a stored row. A row with
// no value gives the zero value. It returns ErrRuleInvalid for a row that holds
// only some of them, or a value that is not valid.
func StoredClassification(ruleID RuleID, at time.Time, by string) (Classification, error) {
	var none Classification

	if ruleID == "" && at.IsZero() && by == "" {
		return none, nil
	}

	if err := ruleID.Validate(); err != nil {
		return none, err
	}

	if at.IsZero() {
		return none, fmt.Errorf("%w: the classification has no time", ErrRuleInvalid)
	}

	if err := validateActor(by); err != nil {
		return none, err
	}

	return Classification{at: storedTime(at), ruleID: ruleID, by: by}, nil
}

// IsZero reports whether no rule classified the principal.
func (c Classification) IsZero() bool { return c.ruleID == "" }

// RuleID returns the ID of the rule. The rule can be deleted since.
func (c Classification) RuleID() RuleID { return c.ruleID }

// At returns the time of the classification.
func (c Classification) At() time.Time { return c.at }

// By returns the subject of the caller whose sign-in the rule classified.
func (c Classification) By() string { return c.by }

// validateActor checks the subject of a creator or of a classification.
func validateActor(s string) error {
	return claimcond.CheckText(ErrRuleInvalid, "actor", s, maxActorLength)
}
