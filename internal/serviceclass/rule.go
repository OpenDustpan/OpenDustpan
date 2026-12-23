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

// MaxGlobLength is the longest glob, in bytes.
const MaxGlobLength = 64

// Sentinel errors of the classification rules. Each error of a rule that is
// not valid wraps ErrRuleInvalid too.
var (
	// ErrRuleInvalid reports a classification rule, or a field of
	// a rule write, that is not valid.
	ErrRuleInvalid = errors.New("invalid service classification rule")
	// ErrGlobInvalid reports a glob that is not 1 to MaxGlobLength bytes of
	// ASCII letters, digits, '-', '_', '.', '@' and '*', or that holds no
	// byte other than '*'.
	ErrGlobInvalid = errors.New("the glob is not valid")
	// ErrRuleScopeMissing reports a rule with no scope.
	ErrRuleScopeMissing = errors.New("the rule names no scope")
	// ErrMatcherInvalid reports a matcher that is not valid, other than a
	// glob.
	ErrMatcherInvalid = errors.New("the matcher is not valid")
)

const (
	// rulePrefix starts each rule ID.
	rulePrefix = "scr-"
	// maxRuleIDLength is the longest rule ID, in bytes.
	maxRuleIDLength = 64
)

// RuleID is the stable, opaque ID of a rule. Never parse it.
type RuleID string

// NewRuleID returns a new rule ID.
func NewRuleID() RuleID {
	return RuleID(ident.NewID(rulePrefix))
}

// Validate returns ErrRuleInvalid when id has not the form of a
// rule ID.
func (id RuleID) Validate() error {
	s := string(id)
	if len(s) <= len(rulePrefix) || !strings.HasPrefix(s, rulePrefix) || !ident.Valid(s, maxRuleIDLength) {
		return fmt.Errorf("%w: the ID %s is not a rule ID", ErrRuleInvalid, ident.Echo(s))
	}

	return nil
}

// RuleRef returns the audit object of the rule id:
// "service-classification-rule:<id>". An id that is not a rule ID gives
// "service-classification-rule:invalid", so request text never reaches the
// audit log.
func RuleRef(id RuleID) string {
	if id.Validate() != nil {
		return "service-classification-rule:invalid"
	}

	return "service-classification-rule:" + string(id)
}

// Scope names where a rule applies: the installation or one
// namespace. The zero value names no scope, and no rule holds it.
type Scope struct {
	ns  namespace.Name
	set bool
}

// InstallationScope returns the scope of the rules of the installation. Such
// a rule classifies the principals of the installation, and each new account
// of a namespace.
func InstallationScope() Scope { return Scope{ns: "", set: true} }

// NamespaceScope returns the scope of the rules of the namespace ns. Such a
// rule classifies the principals of that namespace only. It returns
// ErrRuleScopeMissing for a name that is not valid.
func NamespaceScope(ns namespace.Name) (Scope, error) {
	if _, err := namespace.ParseName(ns.String()); err != nil {
		return Scope{}, scopeMissing()
	}

	return Scope{ns: ns, set: true}, nil
}

// Namespace returns the namespace of the scope, or "" for the installation.
func (s Scope) Namespace() namespace.Name { return s.ns }

// Covers reports whether a rule of the scope applies to an account whose
// principal has the home home. A rule of the installation applies to every
// home, and a rule of a namespace to its own home only.
func (s Scope) Covers(home namespace.Name) bool {
	return s.set && (s.ns == "" || s.ns == home)
}

// Validate returns ErrRuleScopeMissing for the zero value.
func (s Scope) Validate() error {
	if !s.set {
		return scopeMissing()
	}

	return nil
}

func scopeMissing() error {
	return fmt.Errorf("%w: %w", ErrRuleInvalid, ErrRuleScopeMissing)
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
			"with at least one character that is not '*'", ErrRuleInvalid, ErrGlobInvalid,
			ident.Echo(pattern), MaxGlobLength)
	}

	return Matcher{kind: MatcherGlob, text: pattern, values: nil}, nil
}

// globByte reports whether c can be in a glob.
func globByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		strings.IndexByte("-_.@*", c) >= 0
}

// ClaimMatcher returns the matcher of a condition on a claim: the claim is a
// JSON string that is exactly one of values. It has the limits of a condition
// of a trust rule. It returns ErrMatcherInvalid for a condition that is not
// valid, for example on a claim that the token exchange checks itself.
func ClaimMatcher(claim string, values []string) (Matcher, error) {
	if err := claimcond.CheckName(ErrMatcherInvalid, claim); err != nil {
		return Matcher{}, fmt.Errorf("%w: %w", ErrRuleInvalid, err)
	}

	if err := claimcond.CheckValues(ErrMatcherInvalid, claim, values); err != nil {
		return Matcher{}, fmt.Errorf("%w: %w", ErrRuleInvalid, err)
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
	return fmt.Errorf("%w: %w: %s", ErrRuleInvalid, ErrMatcherInvalid, text)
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

// NeedsSignIn reports whether m compares a value that the server knows only
// while the account signs in or exchanges a token: a claim, an LDAP group or
// an OU. The server stores the username only, so it cannot say which stored
// principals such a matcher matches.
func (m Matcher) NeedsSignIn() bool { return m.kind != MatcherGlob }

// Matches reports whether m matches the account a. A claim or an LDAP matcher
// never matches an account whose claims or directory entries the caller does
// not know.
func (m Matcher) Matches(a Account) bool {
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

// RuleFields are the values of a rule. OwnerID is the ID of the
// person who answers for the rule, or empty. Existing is the value of the
// last write. Revision counts the writes, starting at 1.
type RuleFields struct {
	CreatedAt time.Time
	UpdatedAt time.Time
	Matcher   Matcher
	Scope     Scope
	ID        RuleID
	OwnerID   string
	CreatedBy string
	Existing  ExistingPrincipals
	Revision  int64
}

// Rule is a stored rule that makes the accounts that it matches
// service principals. It only classifies: it never gives a grant. Only
// NewRule makes one, so a rule with no scope, or with a matcher
// that matches every account, cannot exist.
type Rule struct {
	f RuleFields
}

// NewRule returns the rule with the values f. The stores read a
// row through it too. It returns an error that wraps ErrRuleInvalid
// for a value that is not valid.
func NewRule(f RuleFields) (Rule, error) {
	var none Rule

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
		return none, fmt.Errorf("%w: the rule names no value of existingPrincipals", ErrRuleInvalid)
	}

	switch {
	case f.OwnerID != "" && !principal.ValidID(f.OwnerID):
		return none, fmt.Errorf("%w: the owner %s is not a principal ID", ErrRuleInvalid,
			ident.Echo(f.OwnerID))
	case f.CreatedAt.IsZero() || f.UpdatedAt.Before(f.CreatedAt):
		return none, fmt.Errorf("%w: the times are not valid", ErrRuleInvalid)
	case f.Revision < 1:
		return none, fmt.Errorf("%w: the revision %d is less than 1", ErrRuleInvalid, f.Revision)
	}

	f.CreatedAt, f.UpdatedAt = f.CreatedAt.UTC(), f.UpdatedAt.UTC()

	return Rule{f: f}, nil
}

// Fields returns the values of the rule.
func (r Rule) Fields() RuleFields { return r.f }

// ID returns the ID of the rule.
func (r Rule) ID() RuleID { return r.f.ID }

// Scope returns the scope of the rule.
func (r Rule) Scope() Scope { return r.f.Scope }

// Matcher returns the matcher of the rule.
func (r Rule) Matcher() Matcher { return r.f.Matcher }

// Classify returns the classification of the account a by the rule at the
// time at, on the request of the subject by. The result is zero when the rule
// does not match, or when its scope does not cover the home of the account. It
// returns ErrRuleInvalid when the rule matches and a value is not
// valid. The caller must then refuse the account: an account that no rule
// classified is a person.
func Classify(rule Rule, a Account, at time.Time, by string) (Classification, error) {
	var none Classification

	if !rule.f.Scope.Covers(a.Home) || !rule.f.Matcher.Matches(a) {
		return none, nil
	}

	return StoredClassification(rule.f.ID, at, by)
}

// ClassifyNew returns the classification of the new account a by the first of
// rules that matches, as Classify does. The order of rules decides which rule
// the classification names. Every rule gives the same kind.
func ClassifyNew(rules []Rule, a Account, at time.Time, by string) (Classification, error) {
	return classifyFirst(rules, a, at, by, func(Rule) bool { return true })
}

// ClassifySignIn returns the classification that the principal p gets when its
// account signs in or exchanges a token as a: by the first of rules that
// matches a and that applies to p. The result is zero for a principal that has
// a classification, because it keeps that one. A sign-in never removes a
// classification.
//
// A glob rule applies when the username changed into the glob. A rename
// between two names of one glob is not such a change, so a principal that an
// administrator made a person again stays a person.
//
// A rule that NeedsSignIn applies to a principal that is not older than the
// last write of the rule, and to each principal when that write had the value
// ExistingApply. It does not apply to a principal that an administrator made a
// person again after that write.
func ClassifySignIn(
	rules []Rule, p Principal, a Account, at time.Time, by string,
) (Classification, error) {
	var none Classification

	if p.Key != a.Key || p.Record.Namespace != a.Home {
		return none, fmt.Errorf("%w: the account is not the account of the principal", ErrRuleInvalid)
	}

	if !p.Classification.IsZero() {
		return none, nil
	}

	return classifyFirst(rules, a, at, by, func(r Rule) bool { return r.appliesTo(p) })
}

// appliesTo reports whether r can classify the stored principal p at a
// sign-in, as ClassifySignIn describes.
func (r Rule) appliesTo(p Principal) bool {
	if !r.f.Matcher.NeedsSignIn() {
		return !r.f.Matcher.Matches(p.Account())
	}

	if p.DeclassifiedAt.After(r.f.UpdatedAt) {
		return false
	}

	return r.f.Existing == ExistingApply || !p.Record.CreatedAt.Before(r.f.UpdatedAt)
}

// classifyFirst returns the classification by the first of rules that applies
// and that matches a.
func classifyFirst(
	rules []Rule, a Account, at time.Time, by string, applies func(Rule) bool,
) (Classification, error) {
	var none Classification

	for i := range rules {
		if !applies(rules[i]) {
			continue
		}

		if c, err := Classify(rules[i], a, at, by); err != nil || !c.IsZero() {
			return c, err
		}
	}

	return none, nil
}
