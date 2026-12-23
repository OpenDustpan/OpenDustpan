// Package serviceclass holds the principals of external accounts and the
// service classification rules. An external account is an account of an
// identity system outside the installation, for example a GitLab user. A rule
// makes each account that it matches a service principal. It never gives a
// grant.
//
// The package has no store: its functions decide, and their caller keeps the
// result.
package serviceclass

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/claimcond"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Limits of an external account, in bytes.
const (
	// MaxIDLength is the longest ID of an account in its source.
	MaxIDLength = 255
	// MaxSourceLength is the longest name of a source.
	MaxSourceLength = 255
	// MaxUsernameLength is the longest username of an account.
	MaxUsernameLength = 255
	// maxActorLength is the longest subject of an actor.
	maxActorLength = 255
)

// ErrAccountInvalid reports an external account that fails validation.
var ErrAccountInvalid = errors.New("invalid external account")

// Key names one account of an identity system outside the installation: the
// source, for example "gitlab:gitlab.example.com" or "ldap:corp", and the
// stable ID of the account in that source, for example the GitLab user ID or
// the entryUUID. It never holds a name that a person can change. The key is
// unique among the principals of one home: the same
// account can have one principal of the installation and one of each namespace.
// Only NewKey makes one, so a source without an ID
// cannot exist. The zero value names no account.
type Key struct {
	source string
	id     string
}

// NewKey returns the key of the account id in source. The source is a
// lowercase kind, a colon and a name. The source and the ID hold printable
// ASCII only, with no space. It returns ErrAccountInvalid for other
// input, and never changes the input to make it valid.
func NewKey(source, id string) (Key, error) {
	// A source with no colon gives an empty name.
	kind, name, _ := strings.Cut(source, ":")
	if !ident.ValidSlug(kind, MaxSourceLength) || name == "" ||
		len(source) > MaxSourceLength || !printableASCII(source) {
		return Key{}, accountInvalid("the source " + ident.Echo(source) +
			" is not a lowercase kind, a colon and a name")
	}

	if id == "" || len(id) > MaxIDLength || !printableASCII(id) {
		return Key{}, accountInvalid("the external ID " + ident.Echo(id) +
			" is not 1 to 255 printable ASCII characters with no space")
	}

	return Key{source: source, id: id}, nil
}

// Source returns the source of the account.
func (k Key) Source() string { return k.source }

// ID returns the stable ID of the account in its source.
func (k Key) ID() string { return k.id }

// IsZero reports whether k names no account.
func (k Key) IsZero() bool { return k == Key{source: "", id: ""} }

// printableASCII reports whether each byte of s is a printable ASCII
// character other than the space.
func printableASCII(s string) bool {
	return !slices.ContainsFunc([]byte(s), func(c byte) bool { return c <= ' ' || c > '~' })
}

func accountInvalid(text string) error {
	return fmt.Errorf("%w: %s", ErrAccountInvalid, text)
}

// Account is what the server knows of an external account at one
// time. Home is the namespace of the principal of the account, and is empty
// for the installation: it decides which rules apply. Claims holds the string claims of a verified token.
// DirectoryGroups
// and DirectoryUnits hold the stable IDs of the LDAP groups and OUs of the
// account. A stored principal keeps the key and the username only, so the
// other fields are empty for it.
type Account struct {
	Claims          map[string]string
	DirectoryGroups []string
	DirectoryUnits  []string
	Home            namespace.Name
	Username        string
	Key             Key
}

// Validate returns ErrAccountInvalid for an account with no key or
// with a username that is not usable: 1 to MaxUsernameLength bytes of
// UTF-8 with no hidden character and no white space at the ends.
func (a Account) Validate() error {
	if a.Key.IsZero() {
		return accountInvalid("the account has no external ID")
	}

	return claimcond.CheckText(ErrAccountInvalid, "external username", a.Username, MaxUsernameLength)
}

// Principal is a stored principal that belongs to an external
// account. Key names the account and never changes. Username is the last
// username that the server read from the source: a rule matches it, and
// nothing finds a principal by it. Classification names the rule that made
// the principal a service principal, and is zero when no rule did.
// DeclassifiedAt is the time when an administrator last made the principal a
// person again, and is zero when none did. OwnerID is the ID of the person who
// answers for the principal, or empty.
//
// The external fields are not in principal.Principal, so CreatePrincipal cannot store
// an external account without the rules.
type Principal struct {
	Record         principal.Principal
	Classification Classification
	DeclassifiedAt time.Time
	Username       string
	OwnerID        string
	Key            Key
}

// Account returns what the store knows of the external account of p.
func (p Principal) Account() Account {
	return Account{
		Claims: nil, DirectoryGroups: nil, DirectoryUnits: nil, Home: p.Record.Namespace,
		Username: p.Username, Key: p.Key,
	}
}

// ValidateNew checks the principal p for the new account a: the
// account is usable and has the home of p, and p is a person or a service
// principal that is not a break-glass account and that has no server-made
// source.
func ValidateNew(p principal.Principal, a Account) error {
	if err := a.Validate(); err != nil {
		return err
	}

	// Defense in depth: insertPrincipal of each store and Validate refuse
	// some of these records too. This check stays so that no external
	// account becomes an agent, a break-glass account or a record that only
	// the server makes. It does not rely on those checks.
	switch {
	case p.Namespace != a.Home:
		return accountInvalid("the principal and the account have different homes")
	case p.BreakGlass:
		return accountInvalid("a break-glass account has no external account")
	case p.Source == principal.SourceBuiltin:
		return accountInvalid("a principal that the server makes has no external account")
	case p.Kind != principal.KindPerson && p.Kind != principal.KindService:
		return accountInvalid("the principal of an external account is a person or a service principal")
	}

	if err := p.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrAccountInvalid, err)
	}

	return nil
}

// Classification records that a rule made a principal a service principal:
// the ID of the rule, the time, and the subject that acted. Classify makes
// one from a rule that matches. StoredClassification reads one back. The
// zero value means "not classified".
type Classification struct {
	at     time.Time
	ruleID RuleID
	by     string
}

// StoredClassification returns the classification of a stored row. A row with
// no rule, no time and no actor gives the zero value. It returns
// ErrRuleInvalid for a row that holds only some of them, or a value
// that is not valid.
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

	return Classification{at: at.UTC(), ruleID: ruleID, by: by}, nil
}

// IsZero reports whether no rule classified the principal.
func (c Classification) IsZero() bool { return c.ruleID == "" }

// RuleID returns the ID of the rule. The rule can be deleted since.
func (c Classification) RuleID() RuleID { return c.ruleID }

// At returns the time of the classification.
func (c Classification) At() time.Time { return c.at }

// By returns the subject that acted: the administrator who wrote the rule, or
// the caller whose request read the account.
func (c Classification) By() string { return c.by }

// validateActor checks the subject of a creator or of a classification.
func validateActor(s string) error {
	return claimcond.CheckText(ErrRuleInvalid, "actor", s, maxActorLength)
}
