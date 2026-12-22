package principal

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
)

// Limits of an external account, in bytes.
const (
	// MaxExternalIDLength is the longest ID of an account in its source.
	MaxExternalIDLength = 255
	// MaxExternalSourceLength is the longest name of a source.
	MaxExternalSourceLength = 255
	// MaxExternalUsernameLength is the longest username of an account.
	MaxExternalUsernameLength = 255
)

// Sentinel errors of the external principals.
var (
	// ErrExternalAccountInvalid reports an external account that fails
	// validation. The error wraps ErrInvalid too.
	ErrExternalAccountInvalid = errors.New("invalid external account")
	// ErrOwnerInvalid reports an owner that is not a person of the
	// installation that exists and is not disabled.
	ErrOwnerInvalid = errors.New("the owner must be a person of the installation that is not disabled")
	// ErrNotClassified reports a principal that no classification rule
	// classified.
	ErrNotClassified = errors.New("the principal has no classification")
	// ErrPersonRecords reports a principal that a rule cannot make a service
	// principal, because it has a record that only a person can have.
	ErrPersonRecords = errors.New(
		"the principal sponsors an agent or has a password, a passkey or a second factor: remove these first",
	)
)

// ExternalKey names one account of an identity system outside the
// installation: the source, for example "gitlab:gitlab.example.com" or
// "ldap:corp", and the stable ID of the account in that source, for example
// the GitLab user ID or the entryUUID. It never holds a name that a person
// can change. Only NewExternalKey makes one, so a source without an ID
// cannot exist. The zero value names no account.
type ExternalKey struct {
	source string
	id     string
}

// NewExternalKey returns the key of the account id in source. The source is a
// lowercase kind, a colon and a name. The source and the ID hold printable
// ASCII only, with no space. It returns ErrExternalAccountInvalid for other
// input, and never changes the input to make it valid.
func NewExternalKey(source, id string) (ExternalKey, error) {
	kind, name, found := strings.Cut(source, ":")
	if !found || !ident.ValidSlug(kind, MaxExternalSourceLength) || name == "" ||
		len(source) > MaxExternalSourceLength || !printableASCII(source) {
		return ExternalKey{}, externalInvalid("the source " + ident.Echo(source) +
			" is not a lowercase kind, a colon and a name")
	}

	if id == "" || len(id) > MaxExternalIDLength || !printableASCII(id) {
		return ExternalKey{}, externalInvalid("the external ID " + ident.Echo(id) +
			" is not 1 to 255 printable ASCII characters with no space")
	}

	return ExternalKey{source: source, id: id}, nil
}

// Source returns the source of the account.
func (k ExternalKey) Source() string { return k.source }

// ID returns the stable ID of the account in its source.
func (k ExternalKey) ID() string { return k.id }

// IsZero reports whether k names no account.
func (k ExternalKey) IsZero() bool { return k == ExternalKey{source: "", id: ""} }

// printableASCII reports whether each byte of s is a printable ASCII
// character other than the space.
func printableASCII(s string) bool {
	return !slices.ContainsFunc([]byte(s), func(c byte) bool { return c <= ' ' || c > '~' })
}

func externalInvalid(text string) error {
	return fmt.Errorf("%w: %w: %s", ErrInvalid, ErrExternalAccountInvalid, text)
}

// ExternalAccount is what the server knows of an external account at one
// time. Claims holds the string claims of a verified token. DirectoryGroups
// and DirectoryUnits hold the stable IDs of the LDAP groups and OUs of the
// account. A stored principal keeps the key and the username only, so the
// other fields are empty for it.
type ExternalAccount struct {
	Claims          map[string]string
	DirectoryGroups []string
	DirectoryUnits  []string
	Username        string
	Key             ExternalKey
}

// Validate returns ErrExternalAccountInvalid for an account with no key or
// with a username that is not usable: 1 to MaxExternalUsernameLength bytes of
// UTF-8 with no hidden character and no white space at the ends.
func (a ExternalAccount) Validate() error {
	if a.Key.IsZero() {
		return externalInvalid("the account has no external ID")
	}

	if a.Username == "" {
		return externalInvalid("the account has no username")
	}

	if err := validateText("external username", a.Username, MaxExternalUsernameLength); err != nil {
		return fmt.Errorf("%w: %w", ErrExternalAccountInvalid, err)
	}

	return nil
}

// ExternalPrincipal is a stored principal that belongs to an external
// account. Key names the account and never changes. Username is the last
// username that the server read from the source: a rule matches it, and
// nothing finds a principal by it. Classification names the rule that made
// the principal a service principal, and is zero when no rule did. OwnerID is
// the ID of the person who answers for the principal, or empty.
//
// The external fields are not in Principal, so CreatePrincipal cannot store
// an external account without the rules.
type ExternalPrincipal struct {
	Principal      Principal
	Classification Classification
	Username       string
	OwnerID        string
	Key            ExternalKey
}

// Account returns what the store knows of the external account of p.
func (p ExternalPrincipal) Account() ExternalAccount {
	return ExternalAccount{
		Claims: nil, DirectoryGroups: nil, DirectoryUnits: nil, Username: p.Username, Key: p.Key,
	}
}

// ValidateNewExternal checks the principal p for the new account a: the
// account is usable, and p is a person or a service principal that is not a
// break-glass account and that has no server-made source.
func ValidateNewExternal(p Principal, a ExternalAccount) error {
	if err := a.Validate(); err != nil {
		return err
	}

	// Defense in depth: insertPrincipal of each store and Validate refuse
	// some of these records too. This check stays so that no external
	// account becomes an agent, a break-glass account or a record that only
	// the server makes. It does not rely on those checks.
	switch {
	case p.BreakGlass:
		return externalInvalid("a break-glass account has no external account")
	case p.Source == SourceBuiltin:
		return externalInvalid("a principal that the server makes has no external account")
	case p.Kind != KindPerson && p.Kind != KindService:
		return externalInvalid("the principal of an external account is a person or a service principal")
	}

	return p.validateNamespace()
}

// Classification records that a rule made a principal a service principal:
// the ID of the rule, the time, and the subject that acted. Classify makes
// one from a rule that matches. StoredClassification reads one back. The
// zero value means "not classified".
type Classification struct {
	at     time.Time
	ruleID ClassificationRuleID
	by     string
}

// StoredClassification returns the classification of a stored row. A row with
// no rule, no time and no actor gives the zero value. It returns
// ErrClassificationInvalid for a row that holds only some of them, or a value
// that is not valid.
func StoredClassification(ruleID ClassificationRuleID, at time.Time, by string) (Classification, error) {
	var none Classification

	if ruleID == "" && at.IsZero() && by == "" {
		return none, nil
	}

	if err := ruleID.Validate(); err != nil {
		return none, err
	}

	if at.IsZero() {
		return none, fmt.Errorf("%w: the classification has no time", ErrClassificationInvalid)
	}

	if err := validateActor(by); err != nil {
		return none, err
	}

	return Classification{at: at.UTC(), ruleID: ruleID, by: by}, nil
}

// IsZero reports whether no rule classified the principal.
func (c Classification) IsZero() bool { return c.ruleID == "" }

// RuleID returns the ID of the rule. The rule can be deleted since.
func (c Classification) RuleID() ClassificationRuleID { return c.ruleID }

// At returns the time of the classification.
func (c Classification) At() time.Time { return c.at }

// By returns the subject that acted: the administrator who wrote the rule, or
// the caller whose request read the account.
func (c Classification) By() string { return c.by }

// validateActor checks the subject of a creator or of a classification.
func validateActor(s string) error {
	if s == "" {
		return fmt.Errorf("%w: no actor", ErrClassificationInvalid)
	}

	if err := validateText("actor", s, maxSubjectLength); err != nil {
		return fmt.Errorf("%w: %w", ErrClassificationInvalid, err)
	}

	return nil
}
