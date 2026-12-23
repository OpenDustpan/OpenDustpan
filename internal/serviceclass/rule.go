package serviceclass

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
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

// Glob is a pattern on the external username. It says which accounts a rule
// classifies. Only NewGlob makes one. The zero value matches nothing, and no
// rule holds it.
type Glob struct {
	pattern string
}

// NewGlob returns the glob of pattern. A '*' matches zero or more bytes. The comparison is of exact
// bytes, with no case folding and no Unicode normalization. It returns
// ErrGlobInvalid for a pattern that is not valid.
func NewGlob(pattern string) (Glob, error) {
	if len(pattern) > MaxGlobLength || strings.Trim(pattern, "*") == "" ||
		slices.ContainsFunc([]byte(pattern), func(c byte) bool { return !globByte(c) }) {
		return Glob{}, fmt.Errorf("%w: %w: %s: use 1 to %d ASCII letters, digits, '-', '_', '.', '@' and '*', "+
			"with at least one character that is not '*'", ErrRuleInvalid, ErrGlobInvalid,
			ident.Echo(pattern), MaxGlobLength)
	}

	return Glob{pattern: pattern}, nil
}

// globByte reports whether c can be in a glob.
func globByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		strings.IndexByte("-_.@*", c) >= 0
}

// String returns the pattern.
func (g Glob) String() string { return g.pattern }

// Matches reports whether g matches all of username, byte for byte.
func (g Glob) Matches(username string) bool {
	return g.pattern != "" && globMatches(g.pattern, username)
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
// Revision counts the writes, starting at 1.
type RuleFields struct {
	CreatedAt time.Time
	UpdatedAt time.Time
	Glob      Glob
	ID        RuleID
	OwnerID   string
	CreatedBy string
	Existing  ExistingPrincipals
	Revision  int64
}

// Rule is a stored rule that makes the accounts that it matches
// service principals. It only classifies: it never gives a grant. Only
// CreateRule, Update and StoredRule make one, so a rule with a glob
// that matches every account cannot exist.
type Rule struct {
	f RuleFields
}

// RuleWrite is a create or an update of a rule at the time At.
type RuleWrite struct {
	At       time.Time
	Glob     Glob
	OwnerID  string
	Existing ExistingPrincipals
}

// CreateRule returns the new rule with a new ID, which the subject by
// writes. It returns an error that wraps ErrRuleInvalid for a value that is not
// valid.
func CreateRule(w RuleWrite, by string) (Rule, error) {
	return StoredRule(RuleFields{
		CreatedAt: w.At, UpdatedAt: w.At, Glob: w.Glob, ID: NewRuleID(), OwnerID: w.OwnerID,
		CreatedBy: by, Existing: w.Existing, Revision: 1,
	})
}

// Update returns the rule after the write w. It returns an error that wraps
// ErrRuleInvalid for a value that is not valid. The revision gives the order of
// the writes. A server whose clock is behind writes the time of the last write.
func (r Rule) Update(w RuleWrite) (Rule, error) {
	f := r.f
	if !w.At.IsZero() && w.At.Before(f.UpdatedAt) {
		w.At = f.UpdatedAt
	}

	f.UpdatedAt, f.Glob, f.OwnerID, f.Existing = w.At, w.Glob, w.OwnerID, w.Existing
	f.Revision++

	return StoredRule(f)
}

// StoredRule returns the rule with the values f of a stored row. It returns an
// error that wraps ErrRuleInvalid for a value that is not valid.
func StoredRule(f RuleFields) (Rule, error) {
	var none Rule

	if f.Glob.pattern == "" {
		return none, fmt.Errorf("%w: %w: the rule has no glob", ErrRuleInvalid, ErrGlobInvalid)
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

	switch {
	case f.OwnerID != "" && !principal.ValidID(f.OwnerID):
		return none, fmt.Errorf("%w: the owner %s is not a principal ID", ErrRuleInvalid,
			ident.Echo(f.OwnerID))
	case f.CreatedAt.IsZero() || f.UpdatedAt.Before(f.CreatedAt):
		return none, fmt.Errorf("%w: the times are not valid", ErrRuleInvalid)
	case f.Revision < 1:
		return none, fmt.Errorf("%w: the revision %d is less than 1", ErrRuleInvalid, f.Revision)
	}

	return Rule{f: f}, nil
}

// Fields returns the values of the rule.
func (r Rule) Fields() RuleFields { return r.f }

// ID returns the ID of the rule.
func (r Rule) ID() RuleID { return r.f.ID }

// Glob returns the glob of the rule.
func (r Rule) Glob() Glob { return r.f.Glob }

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
// zero for each outcome other than OutcomeClassified. passed is the rule that
// matches a person and does not apply.
type Decision struct {
	outcome        Outcome
	passed         RuleID
	classification Classification
}

// Outcome returns what the rules made of the account.
func (d Decision) Outcome() Outcome { return d.outcome }

// Classification returns the classification that the caller stores.
func (d Decision) Classification() Classification { return d.classification }

// PassedRule returns the ID of the first rule that matches the first username
// of a person who signed in before, or empty. The person stays a person, so the
// caller writes this rule to the audit log.
func (d Decision) PassedRule() RuleID { return d.passed }

// Attempt is one sign-in of an account: the time, the subject of the caller,
// and the username that the identity provider gave, or empty when it gave none.
// A name that the person typed is not such a username: the caller then gives
// the empty text.
type Attempt struct {
	At       time.Time
	By       string
	Username string
}

// ClassifyNew returns the decision for the new person p, who signs in for the
// first time: by the first of rules that matches the username. The order of
// rules decides only which rule the classification names, because every rule
// gives the same kind.
//
// An error says that the server cannot know the kind. The caller must then
// refuse the sign-in: an account that no rule classified is a person. It is
// ErrUsernameUnknown when a rule exists and the username is not known.
func ClassifyNew(rules []Rule, p principal.Principal, try Attempt) (Decision, error) {
	if err := checkRecord(p); err != nil {
		return Decision{}, err
	}

	if p.Kind != principal.KindPerson {
		return Decision{}, invalid("a new account is not a person")
	}

	if try.Username == "" && len(rules) > 0 {
		return Decision{}, ErrUsernameUnknown
	}

	return decide(rules, try, func(Rule) bool { return true })
}

// ClassifySignIn returns the decision for the stored principal p when its
// account signs in. The result is OutcomeService for each service principal: a
// sign-in never removes or changes a classification. A person becomes a service
// principal when the username changed into the glob of one of rules. A rename
// between two names of one glob is not such a change, so a principal that an
// administrator made a person again stays a person.
//
// A person whose username the server did not know is a new account when it never
// signed in: an administrator made the record before. The rules then apply as in
// ClassifyNew. When it signed in before, it is not renamed and stays a person.
//
// The caller gives p as it was stored before this sign-in, and all the rules.
// After the decision it stores the new username, unless that is empty. When it
// cannot read a rule, it calls ClassifyUnread. An error means the same as for
// ClassifyNew.
func ClassifySignIn(rules []Rule, p Principal, try Attempt) (Decision, error) {
	var none Classification

	if p.f.Record.Kind == principal.KindService {
		return Decision{outcome: OutcomeService, passed: "", classification: none}, nil
	}

	if p.f.Record.Kind != principal.KindPerson {
		return Decision{}, invalid("the principal is not a person or a service principal")
	}

	if p.f.Username == "" && !p.f.SignedIn {
		return ClassifyNew(rules, p.f.Record, try)
	}

	d, err := decide(rules, try, func(r Rule) bool {
		return p.f.Username != "" && !r.f.Glob.Matches(p.f.Username)
	})
	if err != nil || p.f.Username != "" {
		return d, err
	}

	if i := slices.IndexFunc(rules, func(r Rule) bool { return r.f.Glob.Matches(try.Username) }); i >= 0 {
		d.passed = rules[i].f.ID
	}

	return d, nil
}

// ErrRulesUnread reports an account whose kind is not known, because the server
// cannot read a rule.
var ErrRulesUnread = errors.New("the server cannot read a service classification rule")

// ClassifyUnread returns the decision for the stored principal p when the server
// cannot read each rule. A new account, also one with a record that never signed
// in, gets ErrRulesUnread. Each other person stays a person, so a rule that is
// not valid stops no administrator. The caller then keeps the stored username,
// so that a later sign-in still sees the rename.
func ClassifyUnread(p Principal) (Decision, error) {
	if p.f.Record.Kind == principal.KindPerson && p.f.Username == "" && !p.f.SignedIn {
		return Decision{}, ErrRulesUnread
	}

	return ClassifySignIn(nil, p, Attempt{At: time.Time{}, By: "", Username: ""})
}

// decide returns the decision for a person, by the first of rules that applies
// and matches the username of try. It returns an error for the zero rule.
func decide(rules []Rule, try Attempt, applies func(Rule) bool) (Decision, error) {
	var none Classification

	if try.Username != "" {
		if err := checkUsername(try.Username); err != nil {
			return Decision{}, err
		}
	}

	for i := range rules {
		r := rules[i]

		if err := r.f.ID.Validate(); err != nil {
			return Decision{}, err
		}

		if !applies(r) || !r.f.Glob.Matches(try.Username) {
			continue
		}

		c, err := StoredClassification(r.f.ID, try.At, try.By)
		if err != nil {
			return Decision{}, err
		}

		return Decision{outcome: OutcomeClassified, passed: "", classification: c}, nil
	}

	return Decision{outcome: OutcomePerson, passed: "", classification: none}, nil
}
