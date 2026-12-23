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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	// MaxDirectoryEntries is the most LDAP groups, and the most OUs, of an
	// account.
	MaxDirectoryEntries = 10000
	// maxActorLength is the longest subject of an actor.
	maxActorLength = 255
)

// sourceDirectory is the kind of a source that is an LDAP directory.
const sourceDirectory = "ldap"

// ErrAccountInvalid reports an external account that fails validation.
var ErrAccountInvalid = errors.New("invalid external account")

// Key names one account of an identity system outside the installation: the
// source, for example "gitlab:gitlab.example.com" or "ldap:corp", and the
// stable ID of the account in that source, for example the GitLab user ID or
// the entryUUID. It never holds a name that a person can change. The key is
// unique among the principals of one home: the same account can have one
// principal of the installation and one of each namespace. Only NewKey makes
// one, so a source without an ID cannot exist. The zero value names no
// account.
type Key struct {
	source string
	id     string
}

// NewKey returns the key of the account id in source. The source is a kind, a
// colon and a name, all in lowercase, so one source has one spelling. The
// source and the ID hold printable ASCII only, with no space. The ID of an LDAP
// account is a UUID in lowercase. It returns ErrAccountInvalid for other
// input, and never changes the input to make it valid.
func NewKey(source, id string) (Key, error) {
	// A source with no colon gives an empty name.
	kind, name, _ := strings.Cut(source, ":")
	if !ident.ValidSlug(kind, MaxSourceLength) || name == "" || len(source) > MaxSourceLength ||
		!printableASCII(source) || strings.ToLower(source) != source {
		return Key{}, accountInvalid("the source " + ident.Echo(source) +
			" is not a kind, a colon and a name in lowercase")
	}

	if id == "" || len(id) > MaxIDLength || !printableASCII(id) {
		return Key{}, accountInvalid("the external ID " + ident.Echo(id) +
			" is not 1 to 255 printable ASCII characters with no space")
	}

	if kind == sourceDirectory && !lowerUUID(id) {
		return Key{}, accountInvalid("the external ID " + ident.Echo(id) + " is not a UUID in lowercase")
	}

	return Key{source: source, id: id}, nil
}

// Source returns the source of the account.
func (k Key) Source() string { return k.source }

// ID returns the stable ID of the account in its source.
func (k Key) ID() string { return k.id }

// IsZero reports whether k names no account.
func (k Key) IsZero() bool { return k == Key{source: "", id: ""} }

// isDirectory reports whether the source of k is an LDAP directory.
func (k Key) isDirectory() bool { return strings.HasPrefix(k.source, sourceDirectory+":") }

// printableASCII reports whether each byte of s is a printable ASCII
// character other than the space.
func printableASCII(s string) bool {
	return !slices.ContainsFunc([]byte(s), func(c byte) bool { return c <= ' ' || c > '~' })
}

func accountInvalid(text string) error {
	return fmt.Errorf("%w: %s", ErrAccountInvalid, text)
}

// facts says what the server read of an account. A rule that needs a fact that
// the server did not read gives an error and never "no match": an account that
// no rule classified is a person.
type facts int

const (
	// factsNone is the value of the zero Account, which no constructor made.
	factsNone facts = iota
	// factsStored is a stored account: the key and the username only.
	factsStored
	// factsToken is an account with the claims of a verified token.
	factsToken
	// factsDirectory is an account with its LDAP groups and OUs.
	factsDirectory
)

// AccountName names an external account. Home is the namespace of the
// principal of the account, and is empty for the installation: it decides
// which rules apply. Username is the name of the account in its source now.
type AccountName struct {
	Home     namespace.Name
	Username string
	Key      Key
}

func (n AccountName) validate() error {
	if n.Key.IsZero() {
		return accountInvalid("the account has no external ID")
	}

	if n.Home != "" {
		if _, err := namespace.ParseName(n.Home.String()); err != nil {
			return accountInvalid("the home " + ident.Echo(n.Home.String()) + " is not a namespace")
		}
	}

	return claimcond.CheckText(ErrAccountInvalid, "external username", n.Username, MaxUsernameLength)
}

// Account is an external account as its source gave it at one time. Only
// NewTokenAccount and NewDirectoryAccount make one, and each refuses an account
// whose facts the server did not read. No rule can classify the zero value: it
// gives an error.
type Account struct {
	claims map[string]json.RawMessage
	groups []string
	units  []string
	name   AccountName
	facts  facts
}

// NewTokenAccount returns the account of a verified token with all of its
// claims. It returns ErrAccountInvalid for a name that is not valid, for an
// account of an LDAP directory, and for nil claims, which say that the caller
// did not read them.
func NewTokenAccount(name AccountName, claims map[string]json.RawMessage) (Account, error) {
	if err := name.validate(); err != nil {
		return Account{}, err
	}

	if name.Key.isDirectory() {
		return Account{}, accountInvalid("an account of an LDAP directory has groups and OUs, and no claims")
	}

	if claims == nil {
		return Account{}, accountInvalid("the claims of the account were not read")
	}

	return Account{claims: maps.Clone(claims), groups: nil, units: nil, name: name, facts: factsToken}, nil
}

// NewDirectoryAccount returns the account of an LDAP entry with the stable IDs
// of all its groups and of all the OUs above it. It returns ErrAccountInvalid
// for a name that is not valid, for an account of another kind of source, for
// an ID that is not a UUID in lowercase, and for a nil list, which says that
// the caller did not read it. An empty list says that the entry has none.
func NewDirectoryAccount(name AccountName, groups, units []string) (Account, error) {
	if err := name.validate(); err != nil {
		return Account{}, err
	}

	if !name.Key.isDirectory() {
		return Account{}, accountInvalid("only an account of an LDAP directory has groups and OUs")
	}

	for _, ids := range [][]string{groups, units} {
		if ids == nil {
			return Account{}, accountInvalid("the groups or the OUs of the account were not read")
		}

		if len(ids) > MaxDirectoryEntries {
			return Account{}, accountInvalid("the account has too many groups or OUs")
		}

		if i := slices.IndexFunc(ids, func(id string) bool { return !lowerUUID(id) }); i >= 0 {
			return Account{}, accountInvalid("the group or OU " + ident.Echo(ids[i]) + " is not a UUID in lowercase")
		}
	}

	return Account{
		claims: nil, groups: slices.Clone(groups), units: slices.Clone(units), name: name, facts: factsDirectory,
	}, nil
}

// Name returns the key, the home and the username of the account.
func (a Account) Name() AccountName { return a.name }

// StoredFields are the values of a stored principal that belongs to an
// external account. Key names the account and never changes. Username is the
// last username that the server read from the source: a rule matches it, and
// nothing finds a principal by it. Classification names the rule that made the
// principal a service principal, and is zero when no rule did. DeclassifiedAt
// is the time when an administrator last made the principal a person again, and
// is zero when none did. OwnerID is the ID of the person who answers for the
// principal, or empty.
type StoredFields struct {
	Record         principal.Principal
	Classification Classification
	DeclassifiedAt time.Time
	Username       string
	OwnerID        string
	Key            Key
}

// StoredPrincipal is a stored principal that belongs to an external account.
// Only NewStoredPrincipal makes one, so a row that no write can make never
// reaches a rule.
//
// The external fields are not in principal.Principal, so CreatePrincipal cannot
// store an external account without the rules.
type StoredPrincipal struct {
	f StoredFields
}

// NewStoredPrincipal returns the stored principal with the values f. It returns
// ErrAccountInvalid for a principal that no external account can have, and for
// a classification that does not agree with the kind of the principal.
func NewStoredPrincipal(f StoredFields) (StoredPrincipal, error) {
	var none StoredPrincipal

	name := AccountName{Home: f.Record.Namespace, Username: f.Username, Key: f.Key}
	if err := name.validate(); err != nil {
		return none, err
	}

	if err := checkRecord(f.Record); err != nil {
		return none, err
	}

	switch {
	case !principal.ValidID(f.Record.ID):
		return none, accountInvalid("the principal has no valid ID")
	case f.Record.CreatedAt.IsZero():
		return none, accountInvalid("the principal has no time of its creation")
	case f.OwnerID != "" && !principal.ValidID(f.OwnerID):
		return none, accountInvalid("the owner " + ident.Echo(f.OwnerID) + " is not a principal ID")
	case !f.Classification.IsZero() && f.Record.Kind != principal.KindService:
		return none, accountInvalid("a principal that a rule classified is not a service principal")
	case f.Classification.previous == principal.KindPerson && f.Record.Namespace != "":
		return none, accountInvalid("a principal of a namespace was never a person")
	}

	f.Record.CreatedAt = storedTime(f.Record.CreatedAt)
	f.DeclassifiedAt = storedTime(f.DeclassifiedAt)

	return StoredPrincipal{f: f}, nil
}

// Fields returns the values of the principal.
func (p StoredPrincipal) Fields() StoredFields { return p.f }

// account returns what the store knows of the external account of p.
func (p StoredPrincipal) account() Account {
	return Account{
		claims: nil, groups: nil, units: nil,
		name:  AccountName{Home: p.f.Record.Namespace, Username: p.f.Username, Key: p.f.Key},
		facts: factsStored,
	}
}

// checkRecord returns ErrAccountInvalid for a principal that no external
// account can have: a break-glass account, a record that only the server makes,
// and a kind other than a person and a service principal.
func checkRecord(p principal.Principal) error {
	// Defense in depth: insertPrincipal of each store and Validate refuse
	// some of these records too. This check stays so that no external
	// account becomes an agent, a break-glass account or a record that only
	// the server makes. It does not rely on those checks.
	switch {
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

// checkNew checks the principal p for the new account a: the account is one
// that a constructor made and has the home of p, and p can have an external
// account.
func checkNew(p principal.Principal, a Account) error {
	if a.facts == factsNone {
		return accountInvalid("the account has no external ID")
	}

	if p.Namespace != a.name.Home {
		return accountInvalid("the principal and the account have different homes")
	}

	return checkRecord(p)
}

// storedTime returns t with the precision of a stored time, in UTC. The zero
// time stays zero.
func storedTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}

	return t.UTC().Truncate(time.Millisecond)
}

// WriteTime returns the time of a write that must be later than each time of
// earlier: now, or 1 ms after the latest of them. A store calls it in the
// transaction of a write of a rule with the time of the last such write and the
// time when an administrator last made a principal of the home a person again.
// It calls it in the transaction that makes a principal a person again with the
// times of the rules. So the order of the times is the order of the writes, also
// when the clocks of two servers differ.
func WriteTime(now time.Time, earlier ...time.Time) time.Time {
	at := storedTime(now)

	for _, t := range earlier {
		if t = storedTime(t); !at.After(t) {
			at = t.Add(time.Millisecond)
		}
	}

	return at
}

// Classification records that a rule made a principal a service principal: the
// ID of the rule, the time, the subject that acted, and the kind that the
// principal had before. ClassifyNew, ClassifySignIn and Reclassify make one
// from a rule that matches. StoredClassification reads one back. The zero value
// means "not classified".
type Classification struct {
	at       time.Time
	ruleID   RuleID
	by       string
	previous principal.Kind
}

// StoredClassification returns the classification of a stored row. A row with
// no value gives the zero value. It returns ErrRuleInvalid for a row that holds
// only some of them, or a value that is not valid. The previous kind is a
// person or a service principal.
func StoredClassification(
	ruleID RuleID, at time.Time, by string, previous principal.Kind,
) (Classification, error) {
	var none Classification

	if ruleID == "" && at.IsZero() && by == "" && previous == "" {
		return none, nil
	}

	if err := ruleID.Validate(); err != nil {
		return none, err
	}

	if at.IsZero() {
		return none, fmt.Errorf("%w: the classification has no time", ErrRuleInvalid)
	}

	if previous != principal.KindPerson && previous != principal.KindService {
		return none, fmt.Errorf("%w: the previous kind is not a person or a service principal", ErrRuleInvalid)
	}

	if err := validateActor(by); err != nil {
		return none, err
	}

	return Classification{at: storedTime(at), ruleID: ruleID, by: by, previous: previous}, nil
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

// Previous returns the kind that the principal had before. A delete of the
// classification gives this kind back, so a service principal that a rule only
// labeled never becomes a person.
func (c Classification) Previous() principal.Kind { return c.previous }

// validateActor checks the subject of a creator or of a classification.
func validateActor(s string) error {
	return claimcond.CheckText(ErrRuleInvalid, "actor", s, maxActorLength)
}
