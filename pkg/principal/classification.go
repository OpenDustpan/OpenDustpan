package principal

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/claimcond"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Limits of the classification rules.
const (
	// MaxClassificationRules is the most rules of the installation, and of
	// each namespace.
	MaxClassificationRules = 100
	// MaxGlobLength is the longest glob, in bytes.
	MaxGlobLength = 64
)

// Sentinel errors of the classification rules. Each error of a rule that is
// not valid wraps ErrClassificationInvalid too.
var (
	// ErrClassificationInvalid reports a classification rule, or a field of
	// a rule write, that is not valid.
	ErrClassificationInvalid = errors.New("invalid service classification rule")
	// ErrGlobInvalid reports a glob that is not 1 to MaxGlobLength bytes of
	// ASCII letters, digits, '-', '_', '.', '@' and '*', or that holds no
	// byte other than '*'.
	ErrGlobInvalid = errors.New("the glob is not valid")
	// ErrRuleScopeMissing reports a rule with no scope.
	ErrRuleScopeMissing = errors.New("the rule names no scope")
	// ErrMatcherInvalid reports a matcher that is not valid, other than a
	// glob.
	ErrMatcherInvalid = errors.New("the matcher is not valid")
	// ErrRuleLimit reports a scope that holds MaxClassificationRules rules.
	ErrRuleLimit = errors.New("the scope holds the maximum number of service classification rules")
	// ErrRuleStale reports a write with a revision that is not the stored
	// one.
	ErrRuleStale = errors.New("the service classification rule changed since it was read")
)

// classificationRulePrefix starts each rule ID.
const classificationRulePrefix = "scr-"

// ClassificationRuleID is the stable, opaque ID of a rule. Never parse it.
type ClassificationRuleID string

// NewClassificationRuleID returns a new rule ID.
func NewClassificationRuleID() ClassificationRuleID {
	return ClassificationRuleID(ident.NewID(classificationRulePrefix))
}

// Validate returns ErrClassificationInvalid when id has not the form of a
// rule ID.
func (id ClassificationRuleID) Validate() error {
	s := string(id)
	if len(s) == len(classificationRulePrefix) || safeID(classificationRulePrefix, s) != s {
		return fmt.Errorf("%w: the ID %s is not a rule ID", ErrClassificationInvalid, ident.Echo(s))
	}

	return nil
}

// ClassificationRuleRef returns the audit object of the rule id:
// "service-classification-rule:<id>". An id that is not a rule ID gives
// "service-classification-rule:invalid", so request text never reaches the
// audit log.
func ClassificationRuleRef(id ClassificationRuleID) string {
	return "service-classification-rule:" + safeID(classificationRulePrefix, string(id))
}

// ClassificationScope names where a rule applies: the installation or one
// namespace. The zero value names no scope, and no rule holds it.
type ClassificationScope struct {
	ns  namespace.Name
	set bool
}

// InstallationScope returns the scope of the rules of the installation. Such
// a rule classifies the principals of the installation, and each new account
// of a namespace.
func InstallationScope() ClassificationScope { return ClassificationScope{ns: "", set: true} }

// NamespaceScope returns the scope of the rules of the namespace ns. Such a
// rule classifies the principals of that namespace only. It returns
// ErrRuleScopeMissing for a name that is not valid.
func NamespaceScope(ns namespace.Name) (ClassificationScope, error) {
	if _, err := namespace.ParseName(ns.String()); err != nil {
		return ClassificationScope{}, scopeMissing()
	}

	return ClassificationScope{ns: ns, set: true}, nil
}

// Namespace returns the namespace of the scope, or "" for the installation.
func (s ClassificationScope) Namespace() namespace.Name { return s.ns }

// Validate returns ErrRuleScopeMissing for the zero value.
func (s ClassificationScope) Validate() error {
	if !s.set {
		return scopeMissing()
	}

	return nil
}

func scopeMissing() error {
	return fmt.Errorf("%w: %w", ErrClassificationInvalid, ErrRuleScopeMissing)
}

// MatcherKind names what a rule compares.
type MatcherKind string

// Kinds of matcher.
const (
	// MatcherClaim compares one string claim of the token of the account.
	MatcherClaim MatcherKind = "claim"
	// MatcherGlob compares the external username.
	MatcherGlob MatcherKind = "glob"
	// MatcherLDAPGroup compares the stable ID of an LDAP group.
	MatcherLDAPGroup MatcherKind = "ldap-group"
	// MatcherLDAPUnit compares the stable ID of an LDAP OU.
	MatcherLDAPUnit MatcherKind = "ldap-ou"
)

// Matcher says which accounts a rule classifies. Only GlobMatcher,
// ClaimMatcher and LDAPMatcher make one. The zero value matches nothing, and
// no rule holds it.
type Matcher struct {
	kind   MatcherKind
	text   string
	values []string
}

// GlobMatcher returns the matcher of the glob pattern on the external
// username. A '*' matches zero or more bytes. The comparison is of exact
// bytes, with no case folding and no Unicode normalization. It returns
// ErrGlobInvalid for a pattern that is not valid.
func GlobMatcher(pattern string) (Matcher, error) {
	if len(pattern) > MaxGlobLength || strings.Trim(pattern, "*") == "" ||
		slices.ContainsFunc([]byte(pattern), func(c byte) bool { return !globByte(c) }) {
		return Matcher{}, fmt.Errorf("%w: %w: %s: use 1 to %d ASCII letters, digits, '-', '_', '.', '@' and '*', "+
			"with at least one character that is not '*'", ErrClassificationInvalid, ErrGlobInvalid,
			ident.Echo(pattern), MaxGlobLength)
	}

	return Matcher{kind: MatcherGlob, text: pattern, values: nil}, nil
}

// globByte reports whether c can be in a glob.
func globByte(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9') || strings.IndexByte("-_.@*", c) >= 0
}

// ClaimMatcher returns the matcher of a condition on a claim: the claim is a
// JSON string that is exactly one of values. It has the limits of a condition
// of a trust rule. It returns ErrMatcherInvalid for a condition that is not
// valid, for example on a claim that the token exchange checks itself.
func ClaimMatcher(claim string, values []string) (Matcher, error) {
	if err := claimcond.Check(ErrMatcherInvalid, claim, values); err != nil {
		return Matcher{}, fmt.Errorf("%w: %w", ErrClassificationInvalid, err)
	}

	return Matcher{kind: MatcherClaim, text: claim, values: slices.Clone(values)}, nil
}

// LDAPMatcher returns the matcher of an LDAP group (MatcherLDAPGroup) or OU
// (MatcherLDAPUnit) by its stable ID: the text of an entryUUID or an
// objectGUID, in lowercase. It returns ErrMatcherInvalid for another kind and
// for an ID of another form, such as a distinguished name.
func LDAPMatcher(kind MatcherKind, id string) (Matcher, error) {
	if kind != MatcherLDAPGroup && kind != MatcherLDAPUnit {
		return Matcher{}, matcherInvalid("the kind " + ident.Echo(string(kind)) + " is not an LDAP group or OU")
	}

	if !lowerUUID(id) {
		return Matcher{}, matcherInvalid("the ID " + ident.Echo(id) + " is not a UUID in lowercase")
	}

	return Matcher{kind: kind, text: id, values: nil}, nil
}

func matcherInvalid(text string) error {
	return fmt.Errorf("%w: %w: %s", ErrClassificationInvalid, ErrMatcherInvalid, text)
}

// lowerUUID reports whether s is the text of a UUID in lowercase.
func lowerUUID(s string) bool {
	const form = "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"

	if len(s) != len(form) {
		return false
	}

	for i := range len(s) {
		c := s[i]
		if form[i] == '-' {
			if c != '-' {
				return false
			}

			continue
		}

		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

// Kind returns the kind of the matcher.
func (m Matcher) Kind() MatcherKind { return m.kind }

// Text returns the glob, the name of the claim, or the stable ID of the LDAP
// entry.
func (m Matcher) Text() string { return m.text }

// Values returns a copy of the values of a claim condition, and nil for
// another kind.
func (m Matcher) Values() []string { return slices.Clone(m.values) }

// Matches reports whether m matches the account a. A claim or an LDAP matcher
// never matches an account whose claims or directory entries the caller does
// not know.
func (m Matcher) Matches(a ExternalAccount) bool {
	switch m.kind {
	case MatcherGlob:
		return globMatches(m.text, a.Username)
	case MatcherClaim:
		v, ok := a.Claims[m.text]

		return ok && slices.Contains(m.values, v)
	case MatcherLDAPGroup:
		return slices.Contains(a.DirectoryGroups, m.text)
	case MatcherLDAPUnit:
		return slices.Contains(a.DirectoryUnits, m.text)
	default:
		return false
	}
}

// globMatches reports whether pattern matches all of s, byte for byte. The
// time is at most the product of the two lengths, whatever the pattern is.
func globMatches(pattern, s string) bool {
	p, i := 0, 0
	star, mark := -1, 0

	for i < len(s) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case p < len(pattern) && pattern[p] == s[i]:
			p++
			i++
		case star >= 0:
			mark++
			p, i = star+1, mark
		default:
			return false
		}
	}

	return strings.Trim(pattern[p:], "*") == ""
}

// ClassificationRuleFields are the values of a rule. OwnerID is the ID of the
// person who answers for the rule, or empty. Existing is the value of the
// last write. Revision counts the writes, starting at 1.
type ClassificationRuleFields struct {
	CreatedAt time.Time
	UpdatedAt time.Time
	Matcher   Matcher
	Scope     ClassificationScope
	ID        ClassificationRuleID
	OwnerID   string
	CreatedBy string
	Existing  ExistingPrincipals
	Revision  int64
}

// ClassificationRule is a stored rule that makes the accounts that it matches
// service principals. It only classifies: it never gives a grant. Only
// NewClassificationRule makes one, so a rule with no scope, or with a matcher
// that matches every account, cannot exist.
type ClassificationRule struct {
	f ClassificationRuleFields
}

// NewClassificationRule returns the rule with the values f. The stores read a
// row through it too. It returns an error that wraps ErrClassificationInvalid
// for a value that is not valid.
func NewClassificationRule(f ClassificationRuleFields) (ClassificationRule, error) {
	var none ClassificationRule

	if err := f.Scope.Validate(); err != nil {
		return none, err
	}

	// The constructors of the matcher are the only source of a kind.
	if f.Matcher.kind == "" {
		return none, matcherInvalid("the rule has no matcher")
	}

	if err := f.ID.Validate(); err != nil {
		return none, err
	}

	if err := validateActor(f.CreatedBy); err != nil {
		return none, err
	}

	if _, err := ParseExistingPrincipals(string(f.Existing)); err != nil || f.Existing == "" {
		return none, fmt.Errorf("%w: the rule names no value of existingPrincipals", ErrClassificationInvalid)
	}

	switch {
	case f.OwnerID != "" && !ValidID(f.OwnerID):
		return none, fmt.Errorf("%w: the owner %s is not a principal ID", ErrClassificationInvalid,
			ident.Echo(f.OwnerID))
	case f.CreatedAt.IsZero() || f.UpdatedAt.Before(f.CreatedAt):
		return none, fmt.Errorf("%w: the times are not valid", ErrClassificationInvalid)
	case f.Revision < 1:
		return none, fmt.Errorf("%w: the revision %d is less than 1", ErrClassificationInvalid, f.Revision)
	}

	f.CreatedAt, f.UpdatedAt = f.CreatedAt.UTC(), f.UpdatedAt.UTC()

	return ClassificationRule{f: f}, nil
}

// Fields returns the values of the rule.
func (r ClassificationRule) Fields() ClassificationRuleFields { return r.f }

// ID returns the ID of the rule.
func (r ClassificationRule) ID() ClassificationRuleID { return r.f.ID }

// Scope returns the scope of the rule.
func (r ClassificationRule) Scope() ClassificationScope { return r.f.Scope }

// Matcher returns the matcher of the rule.
func (r ClassificationRule) Matcher() Matcher { return r.f.Matcher }

// Classify returns the classification of the account a by the rule at the
// time at, on the request of the subject by. The bool is false, and the
// classification zero, when the rule does not match or when a value is not
// valid.
func Classify(rule ClassificationRule, a ExternalAccount, at time.Time, by string) (Classification, bool) {
	var none Classification

	if !rule.f.Matcher.Matches(a) {
		return none, false
	}

	c, err := StoredClassification(rule.f.ID, at, by)
	if err != nil {
		return none, false
	}

	return c, !c.IsZero()
}

// ClassifyNew returns the classification of the new account a by the first of
// rules that matches. The order of rules decides which rule the
// classification names. Every rule gives the same kind.
func ClassifyNew(rules []ClassificationRule, a ExternalAccount, at time.Time, by string) (Classification, bool) {
	for i := range rules {
		if c, ok := Classify(rules[i], a, at, by); ok {
			return c, true
		}
	}

	var none Classification

	return none, false
}

// ClassifyRename returns the classification of the account a that had the
// username old: by the first glob rule that matches the new username and did
// not match the old one. A rename between two names of one pattern is not a
// rename into it, so a principal that an administrator made a person again
// stays a person. A rename never removes a classification.
func ClassifyRename(
	rules []ClassificationRule, old string, a ExternalAccount, at time.Time, by string,
) (Classification, bool) {
	before := a
	before.Username = old

	for i := range rules {
		m := rules[i].f.Matcher
		if m.kind != MatcherGlob || m.Matches(before) {
			continue
		}

		if c, ok := Classify(rules[i], a, at, by); ok {
			return c, true
		}
	}

	var none Classification

	return none, false
}
