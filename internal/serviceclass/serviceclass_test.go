package serviceclass_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	testUnit  = "1f0c2c1e-0000-4000-8000-00000000000a"
	testEntry = "1f0c2c1e-0000-4000-8000-00000000000b"
)

func classifyTime() time.Time { return time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC) }

func mustGlob(t *testing.T, pattern string) serviceclass.Matcher {
	t.Helper()

	m, err := serviceclass.GlobMatcher(pattern)
	if err != nil {
		t.Fatalf("GlobMatcher(%q) = %v", pattern, err)
	}

	return m
}

func ruleFields(t *testing.T, m serviceclass.Matcher) serviceclass.RuleFields {
	t.Helper()

	return serviceclass.RuleFields{
		CreatedAt: classifyTime(), UpdatedAt: classifyTime(), EffectiveAt: classifyTime(), Matcher: m,
		Scope: serviceclass.InstallationScope(), ID: serviceclass.NewRuleID(), OwnerID: "", CreatedBy: "admin",
		Existing: serviceclass.ExistingRefuse, Revision: 1,
	}
}

func storedRule(t *testing.T, f serviceclass.RuleFields) serviceclass.Rule {
	t.Helper()

	r, err := serviceclass.StoredRule(f)
	if err != nil {
		t.Fatalf("StoredRule = %v", err)
	}

	return r
}

func mustRule(t *testing.T, m serviceclass.Matcher) serviceclass.Rule {
	t.Helper()

	return storedRule(t, ruleFields(t, m))
}

func mustClaim(t *testing.T) serviceclass.Matcher {
	t.Helper()

	m, err := serviceclass.ClaimMatcher("user_type", []string{"bot", "app"})
	if err != nil {
		t.Fatalf("ClaimMatcher = %v", err)
	}

	return m
}

func mustLDAP(t *testing.T, kind serviceclass.MatcherKind) serviceclass.Matcher {
	t.Helper()

	m, err := serviceclass.LDAPMatcher(kind, testUnit)
	if err != nil {
		t.Fatalf("LDAPMatcher = %v", err)
	}

	return m
}

func nameOf(t *testing.T, username string) serviceclass.AccountName {
	t.Helper()

	key, err := serviceclass.NewKey("gitlab:gitlab.example.com", "42")
	if err != nil {
		t.Fatalf("NewKey = %v", err)
	}

	return serviceclass.AccountName{Home: "", Username: username, Key: key}
}

func directoryName(t *testing.T) serviceclass.AccountName {
	t.Helper()

	key, err := serviceclass.NewKey("ldap:corp", testEntry)
	if err != nil {
		t.Fatalf("NewKey = %v", err)
	}

	return serviceclass.AccountName{Home: "", Username: "bot", Key: key}
}

func tokenOf(t *testing.T, name serviceclass.AccountName, claims string) serviceclass.Account {
	t.Helper()

	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(claims), &raw); err != nil {
		t.Fatalf("claims %s: %v", claims, err)
	}

	a, err := serviceclass.NewTokenAccount(name, raw)
	if err != nil {
		t.Fatalf("NewTokenAccount = %v", err)
	}

	return a
}

func accountOf(t *testing.T, username string) serviceclass.Account {
	t.Helper()

	return tokenOf(t, nameOf(t, username), "{}")
}

func directoryOf(t *testing.T, groups, units []string) serviceclass.Account {
	t.Helper()

	a, err := serviceclass.NewDirectoryAccount(directoryName(t), groups, units)
	if err != nil {
		t.Fatalf("NewDirectoryAccount = %v", err)
	}

	return a
}

func attempt() serviceclass.Attempt { return serviceclass.Attempt{At: classifyTime(), By: "admin"} }

// TestRuleHostile sends values that no rule can hold straight
// to the constructors.
func TestRuleHostile(t *testing.T) {
	t.Parallel()

	good := mustGlob(t, "svc-*")

	build := func(change func(f *serviceclass.RuleFields)) func() error {
		return func() error {
			f := ruleFields(t, good)
			change(&f)
			_, err := serviceclass.StoredRule(f)

			return err
		}
	}
	glob := func(pattern string) func() error {
		return func() error {
			_, err := serviceclass.GlobMatcher(pattern)

			return err
		}
	}
	claim := func(name string, values ...string) func() error {
		return func() error {
			_, err := serviceclass.ClaimMatcher(name, values)

			return err
		}
	}
	ldap := func(kind serviceclass.MatcherKind, id string) func() error {
		return func() error {
			_, err := serviceclass.LDAPMatcher(kind, id)

			return err
		}
	}

	cases := []struct {
		name string
		call func() error
		want error
	}{
		{"an empty glob", glob(""), serviceclass.ErrGlobInvalid},
		{"a glob of one star", glob("*"), serviceclass.ErrGlobInvalid},
		{"a glob of stars", glob("****"), serviceclass.ErrGlobInvalid},
		{
			"a glob that is too long",
			glob(strings.Repeat("a", serviceclass.MaxGlobLength+1)),
			serviceclass.ErrGlobInvalid,
		},
		{"a glob with a question mark", glob("svc-?"), serviceclass.ErrGlobInvalid},
		{"a glob with a class", glob("svc-[a-z]"), serviceclass.ErrGlobInvalid},
		{"a glob with a percent sign", glob("svc-%"), serviceclass.ErrGlobInvalid},
		{"a glob with a space", glob("svc *"), serviceclass.ErrGlobInvalid},
		{"a glob with a line feed", glob("svc-*\n"), serviceclass.ErrGlobInvalid},
		{"a glob with NUL", glob("svc\x00*"), serviceclass.ErrGlobInvalid},
		{"a glob with a Cyrillic letter", glob("sv\u0441-*"), serviceclass.ErrGlobInvalid},
		{"a claim that the exchange checks", claim("iss", "x"), serviceclass.ErrMatcherInvalid},
		{"a claim with no value", claim("user_login"), serviceclass.ErrMatcherInvalid},
		{"a claim with an empty value", claim("user_login", ""), serviceclass.ErrMatcherInvalid},
		{
			"an LDAP group by its name",
			ldap(serviceclass.MatcherLDAPGroup, "cn=bots,dc=example"),
			serviceclass.ErrMatcherInvalid,
		},
		{
			"an LDAP ID in uppercase",
			ldap(serviceclass.MatcherLDAPUnit, strings.ToUpper(testUnit)),
			serviceclass.ErrMatcherInvalid,
		},
		{
			"an LDAP ID with no hyphens",
			ldap(serviceclass.MatcherLDAPUnit, strings.Repeat("a", 36)),
			serviceclass.ErrMatcherInvalid,
		},
		{"an empty LDAP ID", ldap(serviceclass.MatcherLDAPGroup, ""), serviceclass.ErrMatcherInvalid},
		{"an LDAP matcher of another kind", ldap(serviceclass.MatcherGlob, testUnit), serviceclass.ErrMatcherInvalid},
		{"no scope", build(func(f *serviceclass.RuleFields) {
			f.Scope = serviceclass.Scope{}
		}), serviceclass.ErrRuleScopeMissing},
		{"a scope with a bad name", func() error {
			_, err := serviceclass.NamespaceScope("")

			return err
		}, serviceclass.ErrRuleScopeMissing},
		{"no matcher", build(func(f *serviceclass.RuleFields) {
			f.Matcher = serviceclass.Matcher{}
		}), serviceclass.ErrMatcherInvalid},
		{"no ID", build(func(f *serviceclass.RuleFields) { f.ID = "" }), serviceclass.ErrRuleInvalid},
		{"an ID with only the prefix", build(func(f *serviceclass.RuleFields) {
			f.ID = "scr-"
		}), serviceclass.ErrRuleInvalid},
		{"an ID with another prefix", build(func(f *serviceclass.RuleFields) {
			f.ID = "xyz-" + f.ID[len("scr-"):]
		}), serviceclass.ErrRuleInvalid},
		{"an ID that is too long", build(func(f *serviceclass.RuleFields) {
			f.ID = serviceclass.RuleID("scr-" + strings.Repeat("a", 61))
		}), serviceclass.ErrRuleInvalid},
		{"an effective time before the creation", build(func(f *serviceclass.RuleFields) {
			f.EffectiveAt = f.CreatedAt.Add(-time.Second)
		}), serviceclass.ErrRuleInvalid},
		{"an effective time after the last write", build(func(f *serviceclass.RuleFields) {
			f.EffectiveAt = f.UpdatedAt.Add(time.Second)
		}), serviceclass.ErrRuleInvalid},
		{"apply with an old effective time", build(func(f *serviceclass.RuleFields) {
			f.Existing, f.UpdatedAt = serviceclass.ExistingApply, f.UpdatedAt.Add(time.Second)
		}), serviceclass.ErrRuleInvalid},
		{"an ID with a line feed", build(func(f *serviceclass.RuleFields) {
			f.ID = "scr-a\nb"
		}), serviceclass.ErrRuleInvalid},
		{"no creator", build(func(f *serviceclass.RuleFields) {
			f.CreatedBy = ""
		}), serviceclass.ErrRuleInvalid},
		{"an owner that is a name", build(func(f *serviceclass.RuleFields) {
			f.OwnerID = "alice"
		}), serviceclass.ErrRuleInvalid},
		{"an unknown value of existingPrincipals", build(func(f *serviceclass.RuleFields) {
			f.Existing = "force"
		}), serviceclass.ErrRuleInvalid},
		{"no value of existingPrincipals", build(func(f *serviceclass.RuleFields) {
			f.Existing = ""
		}), serviceclass.ErrRuleInvalid},
		{"no time", build(func(f *serviceclass.RuleFields) {
			f.CreatedAt = time.Time{}
		}), serviceclass.ErrRuleInvalid},
		{"an update before the creation", build(func(f *serviceclass.RuleFields) {
			f.UpdatedAt = f.CreatedAt.Add(-time.Second)
		}), serviceclass.ErrRuleInvalid},
		{"revision 0", build(func(f *serviceclass.RuleFields) {
			f.Revision = 0
		}), serviceclass.ErrRuleInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.call()
			if !errors.Is(err, tc.want) || !errors.Is(err, serviceclass.ErrRuleInvalid) {
				t.Fatalf("err = %v, want %v and ErrRuleInvalid", err, tc.want)
			}
		})
	}
}

// TestGlobMatches compares exact bytes, also for names that look alike.
func TestGlobMatches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"svc-*", "svc-deploy", true},
		{"svc-*", "svc-", true},
		{"svc-*", "SVC-deploy", false},
		{"svc-*", "my-svc-deploy", false},
		{"svc-*", "sv\u0441-deploy", false},
		{"svc-*", "svc\u2010deploy", false},
		{"svc-*", "svc-d\u00e9ploy", true},
		{"*-bot", "deploy-bot", true},
		{"*-bot", "deploy-bot2", false},
		{"*-bot", "deploy-bot-bot", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "abc", true},
		{"a*b*c", "acb", false},
		{"bot", "bot", true},
		{"bot", "bots", false},
		{"bot**", "bot", true},
		{"*bot*", "b", false},
	}

	for _, tc := range cases {
		got, err := mustGlob(t, tc.pattern).Matches(accountOf(t, tc.name))
		if err != nil || got != tc.want {
			t.Errorf("%q matches %q = %t, %v; want %t", tc.pattern, tc.name, got, err, tc.want)
		}
	}
}

// TestGlobTimeIsBounded runs a pattern that takes exponential time in a
// matcher that tries each split.
func TestGlobTimeIsBounded(t *testing.T) {
	t.Parallel()

	pattern := strings.Repeat("a*", serviceclass.MaxGlobLength/2-1) + "b"
	name := strings.Repeat("a", serviceclass.MaxUsernameLength)

	if matched, err := mustGlob(t, pattern).Matches(accountOf(t, name)); err != nil || matched {
		t.Fatalf("the pattern matches = %t, %v; want no match", matched, err)
	}
}

// TestMatcherKinds checks the claim and the LDAP matchers, also for an account
// of the other kind of source.
func TestMatcherKinds(t *testing.T) {
	t.Parallel()

	claim, group := mustClaim(t), mustLDAP(t, serviceclass.MatcherLDAPGroup)
	unit := mustLDAP(t, serviceclass.MatcherLDAPUnit)
	inGroup := directoryOf(t, []string{testEntry, testUnit}, []string{})
	inUnit := directoryOf(t, []string{}, []string{testUnit})

	for _, tc := range []struct {
		name string
		m    serviceclass.Matcher
		a    serviceclass.Account
		want bool
	}{
		{"claim", claim, tokenOf(t, nameOf(t, "bot"), `{"user_type":"app"}`), true},
		{"claim with another value", claim, tokenOf(t, nameOf(t, "bot"), `{"user_type":"APP","other":"bot"}`), false},
		{"claim that is not there", claim, accountOf(t, "bot"), false},
		{"claim of an LDAP account", claim, inGroup, false},
		{"group", group, inGroup, true},
		{"OU", unit, inUnit, true},
		{"a group is no OU", unit, inGroup, false},
		{"an OU is no group", group, inUnit, false},
		{"group of an account of a token", group, accountOf(t, testUnit), false},
		{"OU of an account of a token", unit, accountOf(t, testUnit), false},
	} {
		if got, err := tc.m.Matches(tc.a); err != nil || got != tc.want {
			t.Errorf("%s: matches = %t, %v; want %t", tc.name, got, err, tc.want)
		}
	}
}

// TestMatcherKeepsItsValues checks that a caller cannot change a matcher
// through the slices that it gave or got.
func TestMatcherKeepsItsValues(t *testing.T) {
	t.Parallel()

	in := []string{"bot", "app"}

	m, err := serviceclass.ClaimMatcher("user_type", in)
	if err != nil {
		t.Fatalf("ClaimMatcher = %v", err)
	}

	in[0] = "changed"
	m.Values()[1] = "changed"

	if !slices.Equal(m.Values(), []string{"bot", "app"}) {
		t.Fatalf("values = %v, want bot and app", m.Values())
	}

	if m.Kind() != serviceclass.MatcherClaim || m.Text() != "user_type" {
		t.Fatalf("matcher = %s %s", m.Kind(), m.Text())
	}
}

// TestNeedsSignIn checks which matchers compare a value that no store keeps.
func TestNeedsSignIn(t *testing.T) {
	t.Parallel()

	for _, m := range []serviceclass.Matcher{
		mustClaim(t), mustLDAP(t, serviceclass.MatcherLDAPGroup), mustLDAP(t, serviceclass.MatcherLDAPUnit),
	} {
		if !m.NeedsSignIn() {
			t.Errorf("%s needs no sign-in, want that it does", m.Kind())
		}
	}

	if mustGlob(t, "svc-*").NeedsSignIn() {
		t.Error("a glob needs a sign-in, want that it does not")
	}
}

// TestUnknownFactsAreAnError checks that an account whose facts the server
// cannot compare never looks like an account that no rule matches.
func TestUnknownFactsAreAnError(t *testing.T) {
	t.Parallel()

	for name, a := range map[string]serviceclass.Account{
		"a list":   tokenOf(t, nameOf(t, "a"), `{"user_type":["bot"]}`),
		"a number": tokenOf(t, nameOf(t, "a"), `{"user_type":1}`),
		"null":     tokenOf(t, nameOf(t, "a"), `{"user_type":null}`),
		"no facts": {},
	} {
		rules := []serviceclass.Rule{mustRule(t, mustClaim(t))}
		if matched, err := mustClaim(t).Matches(a); !errors.Is(err, serviceclass.ErrAccountInvalid) || matched {
			t.Errorf("%s: Matches = %t, %v; want ErrAccountInvalid", name, matched, err)
		}

		d, err := serviceclass.ClassifyNew(rules, storedFields(t, "a", classifyTime()).Record, a, attempt())
		if !errors.Is(err, serviceclass.ErrAccountInvalid) || d.Outcome() != "" {
			t.Errorf("%s: ClassifyNew = %+v, %v; want ErrAccountInvalid", name, d, err)
		}

		d, err = serviceclass.ClassifySignIn(rules, storedPrincipal(t, "a", classifyTime()), a, attempt())
		if !errors.Is(err, serviceclass.ErrAccountInvalid) || d.Outcome() != "" {
			t.Errorf("%s: ClassifySignIn = %+v, %v; want ErrAccountInvalid", name, d, err)
		}
	}

	if _, err := (serviceclass.Matcher{}).Matches(accountOf(t, "a")); !errors.Is(err, serviceclass.ErrMatcherInvalid) {
		t.Errorf("the zero matcher = %v, want ErrMatcherInvalid", err)
	}

	if _, err := mustGlob(t, "a").Matches(serviceclass.Account{}); !errors.Is(err, serviceclass.ErrAccountInvalid) {
		t.Errorf("a glob on the zero account = %v, want ErrAccountInvalid", err)
	}
}

// TestAccountHostile sends accounts that no source gives straight to the
// constructors.
func TestAccountHostile(t *testing.T) {
	t.Parallel()

	token := func(change func(n *serviceclass.AccountName), claims map[string]json.RawMessage) error {
		n := nameOf(t, "alice")
		change(&n)
		_, err := serviceclass.NewTokenAccount(n, claims)

		return err
	}
	keep := func(*serviceclass.AccountName) {}
	none := map[string]json.RawMessage{}
	directory := func(n serviceclass.AccountName, groups, units []string) error {
		_, err := serviceclass.NewDirectoryAccount(n, groups, units)

		return err
	}
	ids := []string{}
	many := slices.Repeat([]string{testUnit}, serviceclass.MaxDirectoryEntries+1)

	for name, err := range map[string]error{
		"no key":             token(func(n *serviceclass.AccountName) { n.Key = serviceclass.Key{} }, none),
		"no username":        token(func(n *serviceclass.AccountName) { n.Username = "" }, none),
		"a long username":    token(func(n *serviceclass.AccountName) { n.Username = strings.Repeat("a", 256) }, none),
		"a hidden character": token(func(n *serviceclass.AccountName) { n.Username = "a\u200bb" }, none),
		"a home that is no namespace": token(func(n *serviceclass.AccountName) {
			n.Home = "A b"
		}, none),
		"claims that were not read":       token(keep, nil),
		"an LDAP account with claims":     token(func(n *serviceclass.AccountName) { *n = directoryName(t) }, none),
		"groups of an account of a token": directory(nameOf(t, "alice"), ids, ids),
		"an LDAP account with no key":     directory(serviceclass.AccountName{Home: "", Username: "bot", Key: serviceclass.Key{}}, ids, ids),
		"groups that were not read":       directory(directoryName(t), nil, ids),
		"OUs that were not read":          directory(directoryName(t), ids, nil),
		"a group ID in uppercase":         directory(directoryName(t), []string{strings.ToUpper(testUnit)}, ids),
		"an OU by its name":               directory(directoryName(t), ids, []string{"ou=bots"}),
		"too many groups":                 directory(directoryName(t), many, ids),
	} {
		if !errors.Is(err, serviceclass.ErrAccountInvalid) {
			t.Errorf("%s = %v, want ErrAccountInvalid", name, err)
		}
	}
}

// TestAccountKeepsItsFacts checks that a caller cannot change an account after
// its check.
func TestAccountKeepsItsFacts(t *testing.T) {
	t.Parallel()

	claims := map[string]json.RawMessage{"user_type": json.RawMessage(`"bot"`)}

	a, err := serviceclass.NewTokenAccount(nameOf(t, "a"), claims)
	if err != nil {
		t.Fatalf("NewTokenAccount = %v", err)
	}

	delete(claims, "user_type")

	if matched, matchErr := mustClaim(t).Matches(a); matchErr != nil || !matched {
		t.Errorf("claim = %t, %v; want a match", matched, matchErr)
	}

	groups, units := []string{testUnit}, []string{testUnit}
	d := directoryOf(t, groups, units)
	groups[0], units[0] = testEntry, testEntry

	for _, kind := range []serviceclass.MatcherKind{serviceclass.MatcherLDAPGroup, serviceclass.MatcherLDAPUnit} {
		if matched, matchErr := mustLDAP(t, kind).Matches(d); matchErr != nil || !matched {
			t.Errorf("%s = %t, %v; want a match", kind, matched, matchErr)
		}
	}
}

// TestClassifyNew checks that a classification names its rule, time, actor and
// previous kind, and that the first rule that matches decides.
func TestClassifyNew(t *testing.T) {
	t.Parallel()

	r := mustRule(t, mustGlob(t, "svc-*"))
	rules := []serviceclass.Rule{mustRule(t, mustGlob(t, "x*")), r, mustRule(t, mustGlob(t, "svc*"))}
	person := storedFields(t, "svc-a", classifyTime()).Record
	service := person
	service.Kind = principal.KindService

	for _, p := range []principal.Principal{person, service} {
		d, err := serviceclass.ClassifyNew(rules, p, accountOf(t, "svc-a"), attempt())

		c := d.Classification()
		if err != nil || d.Outcome() != serviceclass.OutcomeClassified || c.RuleID() != r.ID() ||
			!c.At().Equal(classifyTime()) || c.By() != "admin" || c.Previous() != p.Kind {
			t.Errorf("ClassifyNew of a %s = %+v, %v; want the first rule that matches", p.Kind, d, err)
		}
	}

	d, err := serviceclass.ClassifyNew([]serviceclass.Rule{{}}, person, accountOf(t, "svc-a"), attempt())
	if !errors.Is(err, serviceclass.ErrRuleScopeMissing) || d.Outcome() != "" {
		t.Fatalf("the zero rule = %+v, %v; want ErrRuleScopeMissing", d, err)
	}
}

// TestClassifyNewNoMatch checks that an account that no rule matches keeps its
// kind and gets no classification.
func TestClassifyNewNoMatch(t *testing.T) {
	t.Parallel()

	rules := []serviceclass.Rule{mustRule(t, mustGlob(t, "svc-*"))}
	person := storedFields(t, "alice", classifyTime()).Record
	service := person
	service.Kind = principal.KindService

	for want, p := range map[serviceclass.Outcome]principal.Principal{
		serviceclass.OutcomePerson: person, serviceclass.OutcomeService: service,
	} {
		d, err := serviceclass.ClassifyNew(rules, p, accountOf(t, "alice"), attempt())
		if err != nil || d.Outcome() != want || !d.Classification().IsZero() {
			t.Errorf("no match = %+v, %v; want %s with no classification", d, err, want)
		}
	}
}

// TestClassifyFailsClosed checks that a match with a value that is not valid
// is an error. Without the error, the account would stay a person.
func TestClassifyFailsClosed(t *testing.T) {
	t.Parallel()

	rules := []serviceclass.Rule{mustRule(t, mustGlob(t, "svc-*"))}
	a := accountOf(t, "svc-deploy")
	p := storedPrincipal(t, "alice", classifyTime())

	for name, try := range map[string]serviceclass.Attempt{
		"no actor": {At: classifyTime(), By: ""},
		"no time":  {At: time.Time{}, By: "admin"},
	} {
		d, err := serviceclass.ClassifyNew(rules, p.Fields().Record, a, try)
		if !errors.Is(err, serviceclass.ErrRuleInvalid) || d.Outcome() != "" {
			t.Errorf("%s: ClassifyNew = %+v, %v; want ErrRuleInvalid", name, d, err)
		}

		d, err = serviceclass.ClassifySignIn(rules, p, a, try)
		if !errors.Is(err, serviceclass.ErrRuleInvalid) || d.Outcome() != "" {
			t.Errorf("%s: ClassifySignIn = %+v, %v; want ErrRuleInvalid", name, d, err)
		}
	}
}

// TestClassifyScope checks that a rule of a namespace reaches no other home,
// and that a rule of the installation reaches each home.
func TestClassifyScope(t *testing.T) {
	t.Parallel()

	acme, err := serviceclass.NamespaceScope("acme")
	if err != nil {
		t.Fatalf("NamespaceScope = %v", err)
	}

	for _, tc := range []struct {
		scope serviceclass.Scope
		home  namespace.Name
		want  bool
	}{
		{serviceclass.InstallationScope(), "", true},
		{serviceclass.InstallationScope(), "acme", true},
		{acme, "acme", true},
		{acme, "", false},
		{acme, "other", false},
	} {
		if got := tc.scope.Covers(tc.home); got != tc.want {
			t.Errorf("scope %q covers %q = %t, want %t", tc.scope.Namespace(), tc.home, got, tc.want)
		}

		f := ruleFields(t, mustGlob(t, "svc-*"))
		f.Scope = tc.scope
		p := storedFields(t, "svc-a", classifyTime()).Record
		p.Kind, p.Namespace = principal.KindService, tc.home
		n := nameOf(t, "svc-a")
		n.Home = tc.home

		d, classifyErr := serviceclass.ClassifyNew(
			[]serviceclass.Rule{storedRule(t, f)}, p, tokenOf(t, n, "{}"), attempt(),
		)
		if classifyErr != nil || (d.Outcome() == serviceclass.OutcomeClassified) != tc.want {
			t.Errorf("rule of %q on an account of %q = %+v, %v; want classified %t",
				tc.scope.Namespace(), tc.home, d, classifyErr, tc.want)
		}
	}

	if (serviceclass.Scope{}).Covers("") {
		t.Error("the zero scope covers the installation")
	}
}

// storedFields returns the values of the stored person of the account of
// accountOf, with the username username, made at the time at.
func storedFields(t *testing.T, username string, at time.Time) serviceclass.StoredFields {
	t.Helper()

	return serviceclass.StoredFields{
		Record: principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-1", Subject: "alice", DisplayName: "",
			Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0, BreakGlass: false,
		},
		Classification: serviceclass.Classification{}, DeclassifiedAt: time.Time{}, Username: username, OwnerID: "",
		Key: nameOf(t, username).Key,
	}
}

func mustStored(t *testing.T, f serviceclass.StoredFields) serviceclass.StoredPrincipal {
	t.Helper()

	p, err := serviceclass.NewStoredPrincipal(f)
	if err != nil {
		t.Fatalf("NewStoredPrincipal = %v", err)
	}

	return p
}

func storedPrincipal(t *testing.T, username string, at time.Time) serviceclass.StoredPrincipal {
	t.Helper()

	return mustStored(t, storedFields(t, username, at))
}

// TestClassifySignInRename checks that only a rename into a glob classifies a
// stored person.
func TestClassifySignInRename(t *testing.T) {
	t.Parallel()

	rules := []serviceclass.Rule{mustRule(t, mustGlob(t, "svc-*"))}

	for _, tc := range []struct {
		old, now string
		want     serviceclass.Outcome
	}{
		{"alice", "svc-alice", serviceclass.OutcomeClassified},
		{"svc-a", "svc-b", serviceclass.OutcomePerson},
		{"svc-a", "svc-a", serviceclass.OutcomePerson},
		{"svc-a", "alice", serviceclass.OutcomePerson},
		{"alice", "bob", serviceclass.OutcomePerson},
	} {
		p := storedPrincipal(t, tc.old, classifyTime())

		d, err := serviceclass.ClassifySignIn(rules, p, accountOf(t, tc.now), attempt())
		if err != nil || d.Outcome() != tc.want {
			t.Errorf("rename %q to %q = %+v, %v; want %s", tc.old, tc.now, d, err, tc.want)
		}
	}
}

// TestClassifySignInClaim checks which stored persons a rule on a claim reaches
// at a sign-in. The rule applies from written on, and its last write is later.
func TestClassifySignInClaim(t *testing.T) {
	t.Parallel()

	written := classifyTime()
	bot := tokenOf(t, nameOf(t, "alice"), `{"user_type":"bot"}`)

	const (
		apply = serviceclass.ExistingApply
		skip  = serviceclass.ExistingSkip
	)

	for _, tc := range []struct {
		name         string
		existing     serviceclass.ExistingPrincipals
		created      time.Duration
		declassified time.Duration
		want         serviceclass.Outcome
	}{
		{"an older person and apply", apply, -time.Hour, 0, serviceclass.OutcomeClassified},
		{"an older person and skip", skip, -time.Hour, 0, serviceclass.OutcomePerson},
		{"an older person and refuse", serviceclass.ExistingRefuse, -time.Hour, 0, serviceclass.OutcomePerson},
		{"an older person and confirm", serviceclass.ExistingConfirm, -time.Hour, 0, serviceclass.OutcomePerson},
		{"a person of the same time", skip, 0, 0, serviceclass.OutcomeClassified},
		{"a person made before the last write", skip, time.Minute, 0, serviceclass.OutcomeClassified},
		{"a person made after the last write", skip, 2 * time.Hour, 0, serviceclass.OutcomeClassified},
		{"a person again after the write", apply, -time.Hour, time.Millisecond, serviceclass.OutcomePerson},
		{"a person again before the last write", skip, time.Second, time.Minute, serviceclass.OutcomePerson},
		{"a person again before the write", apply, -2 * time.Hour, -time.Hour, serviceclass.OutcomeClassified},
	} {
		f := ruleFields(t, mustClaim(t))
		f.CreatedAt, f.Existing = written.Add(-24*time.Hour), tc.existing

		if tc.existing != apply {
			f.UpdatedAt, f.Revision = written.Add(time.Hour), 2
		}

		sf := storedFields(t, "alice", written.Add(tc.created))
		if tc.declassified != 0 {
			sf.DeclassifiedAt = written.Add(tc.declassified)
		}

		d, err := serviceclass.ClassifySignIn(
			[]serviceclass.Rule{storedRule(t, f)}, mustStored(t, sf), bot, attempt(),
		)
		if err != nil || d.Outcome() != tc.want {
			t.Errorf("%s = %+v, %v; want %s", tc.name, d, err, tc.want)
		}
	}
}

// TestClassifySignInSameTime pins the direction of two equal times: the rule
// applies.
func TestClassifySignInSameTime(t *testing.T) {
	t.Parallel()

	sf := storedFields(t, "alice", classifyTime())
	sf.DeclassifiedAt = classifyTime()

	d, err := serviceclass.ClassifySignIn([]serviceclass.Rule{mustRule(t, mustClaim(t))}, mustStored(t, sf),
		tokenOf(t, nameOf(t, "alice"), `{"user_type":"bot"}`), attempt())
	if err != nil || d.Outcome() != serviceclass.OutcomeClassified {
		t.Fatalf("equal times = %+v, %v; want classified", d, err)
	}
}

// TestClassifySignInHostile refuses an account that is not the account of the
// principal, and changes no service principal.
func TestClassifySignInHostile(t *testing.T) {
	t.Parallel()

	r := mustRule(t, mustGlob(t, "svc-*"))
	rules := []serviceclass.Rule{r}
	p := storedPrincipal(t, "alice", classifyTime())

	key, err := serviceclass.NewKey("gitlab:gitlab.example.com", "43")
	if err != nil {
		t.Fatalf("NewKey = %v", err)
	}

	otherKey, otherHome := nameOf(t, "svc-a"), nameOf(t, "svc-a")
	otherKey.Key = key
	otherHome.Home = "acme"

	for name, in := range map[string]struct {
		p serviceclass.StoredPrincipal
		a serviceclass.Account
	}{
		"another key":        {p, tokenOf(t, otherKey, "{}")},
		"another home":       {p, tokenOf(t, otherHome, "{}")},
		"the zero account":   {p, serviceclass.Account{}},
		"the zero principal": {serviceclass.StoredPrincipal{}, accountOf(t, "svc-a")},
		"two zero values":    {serviceclass.StoredPrincipal{}, serviceclass.Account{}},
	} {
		d, signInErr := serviceclass.ClassifySignIn(rules, in.p, in.a, attempt())
		if !errors.Is(signInErr, serviceclass.ErrAccountInvalid) || d.Outcome() != "" {
			t.Errorf("%s = %+v, %v; want ErrAccountInvalid", name, d, signInErr)
		}
	}

	classified, labeled := storedFields(t, "alice", classifyTime()), storedFields(t, "alice", classifyTime())
	classified.Record.Kind, labeled.Record.Kind = principal.KindService, principal.KindService
	classified.Classification = classificationOf(t, principal.KindPerson)

	for name, f := range map[string]serviceclass.StoredFields{"classified": classified, "no rule": labeled} {
		d, signInErr := serviceclass.ClassifySignIn(rules, mustStored(t, f), accountOf(t, "svc-a"), attempt())
		if signInErr != nil || d.Outcome() != serviceclass.OutcomeService || !d.Classification().IsZero() {
			t.Errorf("a service principal (%s) = %+v, %v; want no change", name, d, signInErr)
		}
	}
}

func classificationOf(t *testing.T, previous principal.Kind) serviceclass.Classification {
	t.Helper()

	c, err := serviceclass.StoredClassification(serviceclass.NewRuleID(), classifyTime(), "admin", previous)
	if err != nil {
		t.Fatalf("StoredClassification = %v", err)
	}

	return c
}

// TestStoredPrincipalHostile sends rows that no write makes straight to the
// constructor.
func TestStoredPrincipalHostile(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(f *serviceclass.StoredFields){
		"no key":              func(f *serviceclass.StoredFields) { f.Key = serviceclass.Key{} },
		"no username":         func(f *serviceclass.StoredFields) { f.Username = "" },
		"no ID":               func(f *serviceclass.StoredFields) { f.Record.ID = "" },
		"an ID that is a ref": func(f *serviceclass.StoredFields) { f.Record.ID = "alice\n" },
		"no creation":         func(f *serviceclass.StoredFields) { f.Record.CreatedAt = time.Time{} },
		"a break-glass row":   func(f *serviceclass.StoredFields) { f.Record.BreakGlass = true },
		"a built-in row":      func(f *serviceclass.StoredFields) { f.Record.Source = principal.SourceBuiltin },
		"an agent":            func(f *serviceclass.StoredFields) { f.Record.Kind = principal.KindAgent },
		"no kind":             func(f *serviceclass.StoredFields) { f.Record.Kind = "" },
		"an unknown source":   func(f *serviceclass.StoredFields) { f.Record.Source = "x" },
		"a person of a namespace": func(f *serviceclass.StoredFields) {
			f.Record.Namespace = "acme"
		},
		"an owner that is a name": func(f *serviceclass.StoredFields) { f.OwnerID = "alice" },
		"a classified person": func(f *serviceclass.StoredFields) {
			f.Classification = classificationOf(t, principal.KindPerson)
		},
		"a principal of a namespace that was a person": func(f *serviceclass.StoredFields) {
			f.Record.Kind, f.Record.Namespace = principal.KindService, "acme"
			f.Classification = classificationOf(t, principal.KindPerson)
		},
	} {
		f := storedFields(t, "alice", classifyTime())
		change(&f)

		p, err := serviceclass.NewStoredPrincipal(f)
		if !errors.Is(err, serviceclass.ErrAccountInvalid) || !p.Fields().Key.IsZero() {
			t.Errorf("%s = %+v, %v; want ErrAccountInvalid", name, p, err)
		}
	}
}

// TestStoredClassificationHostile refuses a row that holds only some of the
// values.
func TestStoredClassificationHostile(t *testing.T) {
	t.Parallel()

	id := serviceclass.NewRuleID()

	for name, call := range map[string]func() (serviceclass.Classification, error){
		"no time": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, time.Time{}, "admin", principal.KindPerson)
		},
		"no actor": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, classifyTime(), "", principal.KindPerson)
		},
		"no rule": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification("", classifyTime(), "admin", principal.KindPerson)
		},
		"a hidden character": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, classifyTime(), "ad\u202emin", principal.KindPerson)
		},
		"no previous kind": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, classifyTime(), "admin", "")
		},
		"an agent before": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, classifyTime(), "admin", principal.KindAgent)
		},
		"only a previous kind": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification("", time.Time{}, "", principal.KindPerson)
		},
	} {
		if c, err := call(); !errors.Is(err, serviceclass.ErrRuleInvalid) || !c.IsZero() {
			t.Errorf("%s: %+v, %v; want ErrRuleInvalid", name, c, err)
		}
	}

	if c, err := serviceclass.StoredClassification("", time.Time{}, "", ""); err != nil || !c.IsZero() {
		t.Fatalf("no classification = %+v, %v; want the zero value", c, err)
	}
}

// TestKeyHostile sends values that name no account straight to the
// constructor.
func TestKeyHostile(t *testing.T) {
	t.Parallel()

	const source = "gitlab:gitlab.example.com"

	for name, in := range map[string][2]string{
		"no source":                     {"", "42"},
		"a source with no kind":         {":corp", "42"},
		"a source with no name":         {"ldap:", testEntry},
		"a source with no colon":        {"ldap", "42"},
		"a kind in uppercase":           {"LDAP:corp", testEntry},
		"a name in uppercase":           {"gitlab:GitLab.example.com", "42"},
		"an LDAP ID that is no UUID":    {"ldap:corp", "42"},
		"an LDAP ID in uppercase":       {"ldap:corp", strings.ToUpper(testEntry)},
		"a source with a space":         {"ldap:corp a", testEntry},
		"a source with a line feed":     {"ldap:corp\n", testEntry},
		"a source that is not ASCII":    {"ldap:c\u043erp", testEntry},
		"a source that is too long":     {"ldap:" + strings.Repeat("a", serviceclass.MaxSourceLength), testEntry},
		"no ID":                         {source, ""},
		"an ID with a space":            {source, "4 2"},
		"an ID with NUL":                {source, "42\x00"},
		"an ID with a delete character": {source, "42\x7f"},
		"an ID that is not ASCII":       {source, "\uff14\uff12"},
		"an ID that is too long":        {source, strings.Repeat("4", serviceclass.MaxIDLength+1)},
	} {
		key, err := serviceclass.NewKey(in[0], in[1])
		if !errors.Is(err, serviceclass.ErrAccountInvalid) || !key.IsZero() {
			t.Errorf("%s: %+v, %v; want ErrAccountInvalid", name, key, err)
		}
	}
}

// TestClassifyNewHostile refuses the principals and the accounts that cannot go
// together, each with its own refusal.
func TestClassifyNewHostile(t *testing.T) {
	t.Parallel()

	for text, change := range map[string]func(p *principal.Principal, n *serviceclass.AccountName){
		"a break-glass account": func(p *principal.Principal, _ *serviceclass.AccountName) { p.BreakGlass = true },
		"a principal that the server makes": func(p *principal.Principal, _ *serviceclass.AccountName) {
			p.Source = principal.SourceBuiltin
		},
		"is a person or a service": func(p *principal.Principal, _ *serviceclass.AccountName) {
			p.Kind = principal.KindAgent
		},
		"must be a service principal": func(p *principal.Principal, n *serviceclass.AccountName) {
			p.Namespace, n.Home = "acme", "acme"
		},
		"different homes": func(_ *principal.Principal, n *serviceclass.AccountName) { n.Home = "acme" },
	} {
		p, n := storedFields(t, "alice", classifyTime()).Record, nameOf(t, "alice")
		change(&p, &n)

		d, err := serviceclass.ClassifyNew(nil, p, tokenOf(t, n, "{}"), attempt())
		if !errors.Is(err, serviceclass.ErrAccountInvalid) || !strings.Contains(err.Error(), text) ||
			d.Outcome() != "" {
			t.Errorf("%+v, %v; want ErrAccountInvalid with %q", d, err, text)
		}
	}
}

// storedSet returns stored persons of the installation with the IDs ids, each
// with a username that "svc-*" matches.
func storedSet(t *testing.T, ids ...string) []serviceclass.StoredPrincipal {
	t.Helper()

	out := make([]serviceclass.StoredPrincipal, 0, len(ids))

	for _, id := range ids {
		f := storedFields(t, "svc-a", classifyTime())
		f.Record.ID = id
		out = append(out, mustStored(t, f))
	}

	return out
}

// TestPreview checks which stored principals are in the set of a rule, and that
// a rule that needs a sign-in says that its matches are not known.
func TestPreview(t *testing.T) {
	t.Parallel()

	alice, service := storedFields(t, "alice", classifyTime()), storedFields(t, "svc-a", classifyTime())
	alice.Record.ID, service.Record.ID = "prn-other-name", "prn-service"
	service.Record.Kind = principal.KindService
	existing := append(storedSet(t, "prn-b", "prn-a", "prn-b"), mustStored(t, alice), mustStored(t, service))

	set, err := mustRule(t, mustGlob(t, "svc-*")).Preview(existing)
	if err != nil || !slices.Equal(set.IDs(), []string{"prn-a", "prn-b"}) || set.Count() != 2 || set.Unknown() != 0 {
		t.Errorf("a glob: IDs %v, unknown %d, %v; want prn-a and prn-b, 0", set.IDs(), set.Unknown(), err)
	}

	set.IDs()[0] = "changed"

	if set.IDs()[0] != "prn-a" {
		t.Error("a caller changed the set")
	}

	// Such a rule can match each person of the home: prn-a, prn-b and
	// prn-other-name.
	for _, m := range []serviceclass.Matcher{
		mustClaim(t), mustLDAP(t, serviceclass.MatcherLDAPGroup), mustLDAP(t, serviceclass.MatcherLDAPUnit),
	} {
		set, err = mustRule(t, m).Preview(existing)
		if err != nil || set.Count() != 0 || set.Unknown() != 3 {
			t.Errorf("%s: count %d, unknown %d, %v; want 0, 3", m.Kind(), set.Count(), set.Unknown(), err)
		}
	}
}

// TestPreviewHostile refuses the zero rule and a principal of another home.
func TestPreviewHostile(t *testing.T) {
	t.Parallel()

	r := mustRule(t, mustGlob(t, "svc-*"))
	other := storedFields(t, "svc-a", classifyTime())
	other.Record.Kind, other.Record.Namespace = principal.KindService, "acme"

	for name, in := range map[string]struct {
		want     error
		existing []serviceclass.StoredPrincipal
		rule     serviceclass.Rule
	}{
		"the zero rule":      {serviceclass.ErrRuleScopeMissing, nil, serviceclass.Rule{}},
		"another home":       {serviceclass.ErrAccountInvalid, []serviceclass.StoredPrincipal{mustStored(t, other)}, r},
		"the zero principal": {serviceclass.ErrAccountInvalid, make([]serviceclass.StoredPrincipal, 1), r},
	} {
		if set, err := in.rule.Preview(in.existing); !errors.Is(err, in.want) || set.Digest() != "" {
			t.Errorf("%s: Preview = %+v, %v; want %v", name, set, err, in.want)
		}
	}
}

// TestUpdate checks which writes move the time from which a rule applies.
func TestUpdate(t *testing.T) {
	t.Parallel()

	swapped, err := serviceclass.ClaimMatcher("user_type", []string{"app", "bot"})
	if err != nil {
		t.Fatalf("ClaimMatcher = %v", err)
	}

	start, later := classifyTime(), classifyTime().Add(time.Hour)
	r := createdRule(t, start)

	for name, tc := range map[string]struct {
		matcher  serviceclass.Matcher
		existing serviceclass.ExistingPrincipals
		want     time.Time
	}{
		"only the owner":      {mustClaim(t), serviceclass.ExistingSkip, start},
		"the values in order": {swapped, serviceclass.ExistingSkip, start},
		"another matcher":     {mustGlob(t, "svc-*"), serviceclass.ExistingSkip, later},
		"apply":               {mustClaim(t), serviceclass.ExistingApply, later},
	} {
		got, updateErr := r.Update(serviceclass.RuleWrite{
			At: later, Matcher: tc.matcher, OwnerID: "prn-1", Existing: tc.existing,
		})

		want := r.Fields()
		want.UpdatedAt, want.EffectiveAt, want.Matcher = later, tc.want, tc.matcher
		want.OwnerID, want.Existing, want.Revision = "prn-1", tc.existing, 2

		if updateErr != nil || !reflect.DeepEqual(got.Fields(), want) {
			t.Errorf("%s: %+v, %v; want %+v", name, got.Fields(), updateErr, want)
		}
	}
}

// TestUpdateHostile refuses an update that is not later than the last write.
func TestUpdateHostile(t *testing.T) {
	t.Parallel()

	_, err := createdRule(t, classifyTime()).Update(serviceclass.RuleWrite{
		At: classifyTime(), Matcher: mustClaim(t), OwnerID: "", Existing: serviceclass.ExistingSkip,
	})
	if !errors.Is(err, serviceclass.ErrRuleInvalid) {
		t.Fatalf("an update at the time of the last write = %v, want ErrRuleInvalid", err)
	}
}

// createdRule returns a new rule on a claim that the write at made.
func createdRule(t *testing.T, at time.Time) serviceclass.Rule {
	t.Helper()

	r, err := serviceclass.CreateRule(serviceclass.InstallationScope(), serviceclass.RuleWrite{
		At: at, Matcher: mustClaim(t), OwnerID: "", Existing: serviceclass.ExistingSkip,
	}, "admin")
	if err != nil {
		t.Fatalf("CreateRule = %v", err)
	}

	if f := r.Fields(); f.Revision != 1 || !f.EffectiveAt.Equal(at) || f.ID.Validate() != nil {
		t.Fatalf("CreateRule = %+v", f)
	}

	return r
}

// TestWriteTime checks that a write is later than each earlier one, also with
// a clock that is behind.
func TestWriteTime(t *testing.T) {
	t.Parallel()

	now := classifyTime()

	for name, tc := range map[string]struct {
		earlier []time.Time
		want    time.Time
	}{
		"none":            {nil, now},
		"older":           {[]time.Time{now.Add(-time.Hour)}, now},
		"the same time":   {[]time.Time{now}, now.Add(time.Millisecond)},
		"a clock behind":  {[]time.Time{now.Add(time.Hour), now}, now.Add(time.Hour + time.Millisecond)},
		"a missing value": {[]time.Time{{}}, now},
	} {
		if got := serviceclass.WriteTime(now.Add(time.Microsecond), tc.earlier...); !got.Equal(tc.want) {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
}

// TestReclassify checks each value of existingPrincipals against a set, and that
// every refusal gives no principal to classify.
func TestReclassify(t *testing.T) {
	t.Parallel()

	glob, claim := mustGlob(t, "svc-*"), mustClaim(t)
	two := storedSet(t, "prn-b", "prn-a")

	digest := func(m serviceclass.Matcher, scope serviceclass.Scope, existing []serviceclass.StoredPrincipal) string {
		f := ruleFields(t, m)
		f.Scope = scope

		set, err := storedRule(t, f).Preview(existing)
		if err != nil {
			t.Fatalf("Preview = %v", err)
		}

		return set.Digest()
	}
	home := serviceclass.InstallationScope()

	acme, err := serviceclass.NamespaceScope("acme")
	if err != nil {
		t.Fatalf("NamespaceScope = %v", err)
	}

	big := make([]string, serviceclass.MaxReclassified+1)
	for i := range big {
		big[i] = "prn-" + strconv.Itoa(i)
	}

	large := storedSet(t, big...)

	for _, tc := range []struct {
		want     error
		name     string
		value    serviceclass.ExistingPrincipals
		digest   string
		matcher  serviceclass.Matcher
		existing []serviceclass.StoredPrincipal
		count    int
	}{
		{nil, "refuse with none", serviceclass.ExistingRefuse, "", glob, nil, 0},
		{serviceclass.ErrReclassifyRefused, "refuse with two", serviceclass.ExistingRefuse, "", glob, two, 0},
		{nil, "skip", serviceclass.ExistingSkip, "", glob, two, 0},
		{nil, "apply", serviceclass.ExistingApply, "", glob, two, 2},
		{nil, "confirm the set", serviceclass.ExistingConfirm, digest(glob, home, two), glob, two, 2},
		{nil, "confirm the empty set", serviceclass.ExistingConfirm, digest(glob, home, nil), glob, nil, 0},
		{serviceclass.ErrReclassifyStale, "confirm another set", serviceclass.ExistingConfirm, digest(glob, home, nil), glob, two, 0},
		{serviceclass.ErrReclassifyStale, "confirm the set of another rule", serviceclass.ExistingConfirm, digest(mustGlob(t, "svc*"), home, two), glob, two, 0},
		{serviceclass.ErrReclassifyStale, "confirm the set of another scope", serviceclass.ExistingConfirm, digest(glob, acme, nil), glob, nil, 0},
		{serviceclass.ErrReclassifyStale, "confirm with no digest", serviceclass.ExistingConfirm, "", glob, two, 0},
		{serviceclass.ErrReclassifyStale, "confirm in uppercase", serviceclass.ExistingConfirm, strings.ToUpper(digest(glob, home, two)), glob, two, 0},
		{serviceclass.ErrRuleInvalid, "apply with a digest", serviceclass.ExistingApply, digest(glob, home, two), glob, two, 0},
		{serviceclass.ErrReclassifyUnknown, "refuse with unknown", serviceclass.ExistingRefuse, "", claim, two, 0},
		{serviceclass.ErrReclassifyUnknown, "confirm with unknown", serviceclass.ExistingConfirm, digest(claim, home, two), claim, two, 0},
		{nil, "skip with unknown", serviceclass.ExistingSkip, "", claim, two, 0},
		{nil, "apply with unknown", serviceclass.ExistingApply, "", claim, two, 0},
		{nil, "refuse a claim with none", serviceclass.ExistingRefuse, "", claim, nil, 0},
		{serviceclass.ErrReclassifyLimit, "apply too many", serviceclass.ExistingApply, "", glob, large, 0},
		{nil, "apply the most", serviceclass.ExistingApply, "", glob, large[1:], serviceclass.MaxReclassified},
		{serviceclass.ErrReclassifyLimit, "confirm too many", serviceclass.ExistingConfirm, digest(glob, home, large), glob, large, 0},
	} {
		f := ruleFields(t, tc.matcher)
		f.Existing = tc.value

		got, reclassifyErr := storedRule(t, f).Reclassify(tc.existing, tc.digest)
		if !errors.Is(reclassifyErr, tc.want) || got.Count() != tc.count {
			t.Errorf("%s = %d principals, %v; want %d, %v", tc.name, got.Count(), reclassifyErr, tc.count, tc.want)
		}

		var typed *serviceclass.ReclassifyError
		if errors.As(reclassifyErr, &typed) && typed.Count+typed.Unknown != len(tc.existing) {
			t.Errorf("%s: the error counts %d and %d, want %d in all", tc.name, typed.Count, typed.Unknown,
				len(tc.existing))
		}
	}

	if _, err = (serviceclass.Rule{}).Reclassify(two, ""); !errors.Is(err, serviceclass.ErrRuleInvalid) {
		t.Errorf("the zero rule = %v, want ErrRuleInvalid", err)
	}
}

// TestDigestIsStable pins the digest of a rule and its set, and checks that a
// value cannot move from one part to another.
func TestDigestIsStable(t *testing.T) {
	t.Parallel()

	const want = "6f8a9bde572d4025ecb63995e5f7b4aa22a6ef0104655e854a505a0fd2ddb4e8"

	set, err := mustRule(t, mustGlob(t, "svc-*")).Preview(storedSet(t, "prn-a"))
	if err != nil || set.Digest() != want {
		t.Fatalf("digest = %s, %v; want %s", set.Digest(), err, want)
	}

	seen := map[string]bool{}

	for _, values := range [][]string{{"a", "b"}, {"a1:b"}, {"ab"}, {"a"}} {
		m, matcherErr := serviceclass.ClaimMatcher("user_type", values)
		if matcherErr != nil {
			t.Fatalf("ClaimMatcher = %v", matcherErr)
		}

		set, err = mustRule(t, m).Preview(nil)
		if err != nil || seen[set.Digest()] {
			t.Fatalf("values %q: digest %s, %v; want a new digest", values, set.Digest(), err)
		}

		seen[set.Digest()] = true
	}
}

// TestParseExistingPrincipals reads the four values and the default.
func TestParseExistingPrincipals(t *testing.T) {
	t.Parallel()

	if v, err := serviceclass.ParseExistingPrincipals(""); err != nil || v != serviceclass.ExistingRefuse {
		t.Fatalf("the default = %q, %v; want refuse", v, err)
	}

	for _, s := range []string{"REFUSE", "apply ", "all", "\x00"} {
		if _, err := serviceclass.ParseExistingPrincipals(s); !errors.Is(err, serviceclass.ErrRuleInvalid) {
			t.Errorf("%q = %v, want ErrRuleInvalid", s, err)
		}
	}
}

// TestRuleRef keeps request text out of the audit object.
func TestRuleRef(t *testing.T) {
	t.Parallel()

	if got := serviceclass.RuleRef("x\nforged"); got != "service-classification-rule:invalid" {
		t.Fatalf("ref = %q", got)
	}
}
