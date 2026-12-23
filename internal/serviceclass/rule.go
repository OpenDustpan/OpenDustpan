package serviceclass

import (
	"encoding/json"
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
// a rule makes persons of the installation service principals, and labels each
// new account of a namespace. A principal of a namespace is never a person, so
// the rule changes no kind there.
func InstallationScope() Scope { return Scope{ns: "", set: true} }

// NamespaceScope returns the scope of the rules of the namespace ns. Such a
// rule labels the new accounts of that namespace only. It returns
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

// Matches reports whether m matches the account a. It returns
// ErrAccountInvalid when it cannot say: for the zero account, for a stored
// account when m needs a claim or an LDAP entry, and for a claim that is there
// and is not a JSON string. A claim matcher never matches an account of an LDAP
// directory, which has no claims. An LDAP matcher never matches an account of
// another source, which is in no group of the directory.
func (m Matcher) Matches(a Account) (bool, error) {
	// Defense in depth: the constructors refuse an account whose facts the
	// server did not read. This check stays so that an account that skipped
	// them never looks like one that no rule matches. It does not rely on them.
	if a.facts == factsNone || (a.facts == factsStored && m.NeedsSignIn()) {
		return false, accountInvalid("the server did not read what the rule compares")
	}

	switch m.kind {
	case MatcherGlob:
		return globMatches(m.text, a.name.Username), nil
	case MatcherClaim:
		return m.matchesClaim(a.claims)
	case MatcherLDAPGroup:
		return slices.Contains(a.groups, m.text), nil
	case MatcherLDAPUnit:
		return slices.Contains(a.units, m.text), nil
	default:
		return false, matcherInvalid("the rule has no matcher")
	}
}

// matchesClaim reports whether the claim of m is one of its values. A claim
// that is not there does not match.
func (m Matcher) matchesClaim(claims map[string]json.RawMessage) (bool, error) {
	raw, ok := claims[m.text]
	if !ok {
		return false, nil
	}

	var v *string
	if err := json.Unmarshal(raw, &v); err != nil || v == nil {
		return false, accountInvalid("the claim " + ident.Echo(m.text) + " is not a string")
	}

	return slices.Contains(m.values, *v), nil
}

// equal reports whether m and o match the same accounts by the same
// comparison. The order of the values has no meaning.
func (m Matcher) equal(o Matcher) bool {
	return m.kind == o.kind && m.text == o.text &&
		slices.Equal(slices.Sorted(slices.Values(m.values)), slices.Sorted(slices.Values(o.values)))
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

// RuleFields are the values of a rule. OwnerID is the ID of the person who
// answers for the rule, or empty. Existing is the value of the last write.
// Revision counts the writes, starting at 1. EffectiveAt is the time from which
// a rule that NeedsSignIn applies: the time of the last write that changed the
// matcher or had the value ExistingApply. So a write that changes only the owner
// changes no principal that the rule reaches.
type RuleFields struct {
	CreatedAt   time.Time
	UpdatedAt   time.Time
	EffectiveAt time.Time
	Matcher     Matcher
	Scope       Scope
	ID          RuleID
	OwnerID     string
	CreatedBy   string
	Existing    ExistingPrincipals
	Revision    int64
}

// Rule is a stored rule that makes the accounts that it matches
// service principals. It only classifies: it never gives a grant. Only
// CreateRule, Update and StoredRule make one, so a rule with no scope, or with
// a matcher that matches every account, cannot exist.
type Rule struct {
	f RuleFields
}

// RuleWrite is a create or an update of a rule at the time At, which WriteTime
// gave. The scope of a rule never changes, so an update cannot give a rule of a
// namespace the reach of the installation.
type RuleWrite struct {
	At       time.Time
	Matcher  Matcher
	OwnerID  string
	Existing ExistingPrincipals
}

// CreateRule returns the new rule of scope with a new ID, which the subject by
// writes. It returns an error that wraps ErrRuleInvalid for a value that is not
// valid.
func CreateRule(scope Scope, w RuleWrite, by string) (Rule, error) {
	return StoredRule(RuleFields{
		CreatedAt: w.At, UpdatedAt: w.At, EffectiveAt: w.At, Matcher: w.Matcher, Scope: scope, ID: NewRuleID(),
		OwnerID: w.OwnerID, CreatedBy: by, Existing: w.Existing, Revision: 1,
	})
}

// Update returns the rule after the write w. It returns ErrRuleInvalid for a
// value that is not valid, and for a time that is not later than the last write.
func (r Rule) Update(w RuleWrite) (Rule, error) {
	f := r.f
	if !storedTime(w.At).After(f.UpdatedAt) {
		return Rule{}, fmt.Errorf("%w: the write is not later than the last write", ErrRuleInvalid)
	}

	if w.Existing == ExistingApply || !w.Matcher.equal(f.Matcher) {
		f.EffectiveAt = w.At
	}

	f.UpdatedAt, f.Matcher, f.OwnerID, f.Existing = w.At, w.Matcher, w.OwnerID, w.Existing
	f.Revision++

	return StoredRule(f)
}

// StoredRule returns the rule with the values f of a stored row. It returns an
// error that wraps ErrRuleInvalid for a value that is not valid.
func StoredRule(f RuleFields) (Rule, error) {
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

	f.CreatedAt, f.UpdatedAt = storedTime(f.CreatedAt), storedTime(f.UpdatedAt)
	f.EffectiveAt = storedTime(f.EffectiveAt)

	switch {
	case f.OwnerID != "" && !principal.ValidID(f.OwnerID):
		return none, fmt.Errorf("%w: the owner %s is not a principal ID", ErrRuleInvalid,
			ident.Echo(f.OwnerID))
	case !f.timesValid():
		return none, fmt.Errorf("%w: the times are not valid", ErrRuleInvalid)
	case f.Revision < 1:
		return none, fmt.Errorf("%w: the revision %d is less than 1", ErrRuleInvalid, f.Revision)
	}

	return Rule{f: f}, nil
}

// timesValid reports whether the times are in the order that the writes give:
// the creation, the time from which the rule applies, and the last write. The
// last two are equal after a write with ExistingApply.
func (f RuleFields) timesValid() bool {
	return !f.CreatedAt.IsZero() && !f.EffectiveAt.Before(f.CreatedAt) && !f.UpdatedAt.Before(f.EffectiveAt) &&
		(f.Existing != ExistingApply || f.EffectiveAt.Equal(f.UpdatedAt))
}

// Fields returns the values of the rule.
func (r Rule) Fields() RuleFields { return r.f }

// ID returns the ID of the rule.
func (r Rule) ID() RuleID { return r.f.ID }

// Scope returns the scope of the rule.
func (r Rule) Scope() Scope { return r.f.Scope }

// Matcher returns the matcher of the rule.
func (r Rule) Matcher() Matcher { return r.f.Matcher }

// Outcome says what the rules made of an account.
type Outcome string

// Outcomes. The empty value is no outcome: it comes only with an error.
const (
	// OutcomePerson says that no rule applied and that the principal is a
	// person.
	OutcomePerson Outcome = "person"
	// OutcomeClassified says that a rule applied now. The caller stores the
	// classification and the kind service.
	OutcomeClassified Outcome = "classified"
	// OutcomeService says that the principal is a service principal already,
	// and that nothing changes.
	OutcomeService Outcome = "service"
)

// Decision is the answer of the rules for one account. The classification is
// zero for each outcome other than OutcomeClassified.
type Decision struct {
	outcome        Outcome
	classification Classification
}

// Outcome returns what the rules made of the account.
func (d Decision) Outcome() Outcome { return d.outcome }

// Classification returns the classification that the caller stores.
func (d Decision) Classification() Classification { return d.classification }

// Attempt is one evaluation of rules: the time, and the subject whose request
// read the account.
type Attempt struct {
	At time.Time
	By string
}

// ClassifyNew returns the decision for the new principal p of the account a: by
// the first of rules that covers the home of a and matches it. The order of
// rules decides only which rule the classification names, because every rule
// gives the same kind. A service principal gets a classification too, as a label
// that names the rule.
//
// An error says that the server cannot know the kind. The caller must then
// refuse the account: an account that no rule classified is a person.
func ClassifyNew(rules []Rule, p principal.Principal, a Account, try Attempt) (Decision, error) {
	if err := checkNew(p, a); err != nil {
		return Decision{}, err
	}

	return decide(rules, a, p.Kind, try, func(Rule) (bool, error) { return true, nil })
}

// ClassifySignIn returns the decision for the stored principal p when its
// account signs in or exchanges a token as a. The result is OutcomeService for
// each service principal: a sign-in never removes or changes a classification.
// For a person, the first of rules that matches a and that applies to p
// decides. An error means the same as for ClassifyNew.
//
// The caller gives p as it was stored before this sign-in, and stores the new
// username after the decision: a glob rule applies when the username changed
// into the glob. A rename between two names of one glob is not such a change, so
// a principal that an administrator made a person again stays a person.
//
// A rule that NeedsSignIn applies to a principal that is not older than
// EffectiveAt of the rule, and to each principal when the last write had the
// value ExistingApply. It does not apply to a principal that an administrator
// made a person again after EffectiveAt.
func ClassifySignIn(rules []Rule, p StoredPrincipal, a Account, try Attempt) (Decision, error) {
	stored := p.account().name
	if stored.Key.IsZero() || stored.Key != a.name.Key || stored.Home != a.name.Home {
		return Decision{}, accountInvalid("the account is not the account of the principal")
	}

	if p.f.Record.Kind != principal.KindPerson {
		return unchanged(principal.KindService), nil
	}

	return decide(rules, a, principal.KindPerson, try, func(r Rule) (bool, error) { return r.appliesTo(p) })
}

// appliesTo reports whether r can classify the stored principal p at a
// sign-in, as ClassifySignIn describes.
func (r Rule) appliesTo(p StoredPrincipal) (bool, error) {
	if !r.f.Matcher.NeedsSignIn() {
		matched, err := r.f.Matcher.Matches(p.account())

		return !matched, err
	}

	if p.f.DeclassifiedAt.After(r.f.EffectiveAt) {
		return false, nil
	}

	return r.f.Existing == ExistingApply || !p.f.Record.CreatedAt.Before(r.f.EffectiveAt), nil
}

// covers reports whether r covers the home of a, applies, and matches a. It
// returns an error for the zero rule.
func (r Rule) covers(a Account, applies func(Rule) (bool, error)) (bool, error) {
	if err := r.f.Scope.Validate(); err != nil {
		return false, err
	}

	if !r.f.Scope.Covers(a.name.Home) {
		return false, nil
	}

	if ok, err := applies(r); err != nil || !ok {
		return false, err
	}

	return r.f.Matcher.Matches(a)
}

// decide returns the decision for a principal that is a kind now, by the first
// of rules that covers a, applies, and matches a.
func decide(
	rules []Rule, a Account, kind principal.Kind, try Attempt, applies func(Rule) (bool, error),
) (Decision, error) {
	for i := range rules {
		r := rules[i]

		matched, err := r.covers(a, applies)
		if err != nil {
			return Decision{}, err
		}

		if !matched {
			continue
		}

		c, err := StoredClassification(r.f.ID, try.At, try.By, kind)
		if err != nil {
			return Decision{}, err
		}

		return Decision{outcome: OutcomeClassified, classification: c}, nil
	}

	return unchanged(kind), nil
}

// unchanged returns the decision that a principal keeps its kind.
func unchanged(kind principal.Kind) Decision {
	var none Classification

	if kind == principal.KindPerson {
		return Decision{outcome: OutcomePerson, classification: none}
	}

	return Decision{outcome: OutcomeService, classification: none}
}
