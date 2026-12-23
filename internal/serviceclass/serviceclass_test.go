package serviceclass_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const testUnit = "1f0c2c1e-0000-4000-8000-00000000000a"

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
		CreatedAt: classifyTime(), UpdatedAt: classifyTime(), Matcher: m, Scope: serviceclass.InstallationScope(),
		ID: serviceclass.NewRuleID(), OwnerID: "", CreatedBy: "admin", Existing: serviceclass.ExistingRefuse,
		Revision: 1,
	}
}

func mustRule(t *testing.T, m serviceclass.Matcher) serviceclass.Rule {
	t.Helper()

	r, err := serviceclass.NewRule(ruleFields(t, m))
	if err != nil {
		t.Fatalf("NewRule = %v", err)
	}

	return r
}

func accountOf(t *testing.T, username string) serviceclass.Account {
	t.Helper()

	key, err := serviceclass.NewKey("gitlab:gitlab.example.com", "42")
	if err != nil {
		t.Fatalf("NewKey = %v", err)
	}

	return serviceclass.Account{
		Claims: nil, DirectoryGroups: nil, DirectoryUnits: nil, Home: "", Username: username, Key: key,
	}
}

// TestRuleHostile sends values that no rule can hold straight
// to the constructors.
func TestRuleHostile(t *testing.T) {
	t.Parallel()

	good := mustGlob(t, "svc-*")

	build := func(change func(f *serviceclass.RuleFields)) func() error {
		return func() error {
			f := ruleFields(t, good)
			change(&f)
			_, err := serviceclass.NewRule(f)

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
		{"*bot*", "", false},
	}

	for _, tc := range cases {
		if got := mustGlob(t, tc.pattern).Matches(accountOf(t, tc.name)); got != tc.want {
			t.Errorf("%q matches %q = %t, want %t", tc.pattern, tc.name, got, tc.want)
		}
	}
}

// TestGlobTimeIsBounded runs a pattern that takes exponential time in a
// matcher that tries each split.
func TestGlobTimeIsBounded(t *testing.T) {
	t.Parallel()

	pattern := strings.Repeat("a*", serviceclass.MaxGlobLength/2-1) + "b"
	name := strings.Repeat("a", serviceclass.MaxUsernameLength)

	if mustGlob(t, pattern).Matches(accountOf(t, name)) {
		t.Fatal("the pattern matches, want no match")
	}
}

// TestMatcherKinds checks the claim and the LDAP matchers, and that neither
// matches an account whose claims and entries are not known.
func TestMatcherKinds(t *testing.T) {
	t.Parallel()

	claim, err := serviceclass.ClaimMatcher("user_type", []string{"bot", "app"})
	if err != nil {
		t.Fatalf("ClaimMatcher = %v", err)
	}

	group, err := serviceclass.LDAPMatcher(serviceclass.MatcherLDAPGroup, testUnit)
	if err != nil {
		t.Fatalf("LDAPMatcher = %v", err)
	}

	unit, err := serviceclass.LDAPMatcher(serviceclass.MatcherLDAPUnit, testUnit)
	if err != nil {
		t.Fatalf("LDAPMatcher = %v", err)
	}

	known := accountOf(t, "bot")
	known.Claims = map[string]string{"user_type": "app"}
	known.DirectoryGroups = []string{testUnit}

	other := accountOf(t, "bot")
	other.Claims = map[string]string{"user_type": "APP", "other": "bot"}

	for _, tc := range []struct {
		name string
		m    serviceclass.Matcher
		a    serviceclass.Account
		want bool
	}{
		{"claim", claim, known, true},
		{"claim with another value", claim, other, false},
		{"claim that is not known", claim, accountOf(t, "bot"), false},
		{"group", group, known, true},
		{"group that is not known", group, accountOf(t, testUnit), false},
		{"a group is no OU", unit, known, false},
		{"zero matcher", serviceclass.Matcher{}, known, false},
	} {
		if got := tc.m.Matches(tc.a); got != tc.want {
			t.Errorf("%s: matches = %t, want %t", tc.name, got, tc.want)
		}
	}

	values := claim.Values()
	values[0] = "changed"

	if claim.Values()[0] != "bot" {
		t.Fatal("a caller changed the values of a matcher")
	}
}

// TestClassify checks that a classification names its rule, time and actor,
// and that the zero rule classifies nothing.
func TestClassify(t *testing.T) {
	t.Parallel()

	r := mustRule(t, mustGlob(t, "svc-*"))
	a := accountOf(t, "svc-deploy")

	c, err := serviceclass.Classify(r, a, classifyTime(), "admin")
	if err != nil || c.RuleID() != r.ID() || !c.At().Equal(classifyTime()) || c.By() != "admin" {
		t.Fatalf("Classify = %+v, %v", c, err)
	}

	c, err = serviceclass.Classify(serviceclass.Rule{}, a, classifyTime(), "admin")
	if err != nil || !c.IsZero() {
		t.Fatalf("the zero rule = %+v, %v; want no classification", c, err)
	}

	rules := []serviceclass.Rule{mustRule(t, mustGlob(t, "x*")), r, mustRule(t, mustGlob(t, "svc*"))}
	if c, err = serviceclass.ClassifyNew(rules, a, classifyTime(), "admin"); err != nil || c.RuleID() != r.ID() {
		t.Fatalf("ClassifyNew = %+v, %v; want the first rule that matches", c, err)
	}
}

// TestClassifyFailsClosed checks that a match with a value that is not valid
// is an error. Without the error, the account would stay a person.
func TestClassifyFailsClosed(t *testing.T) {
	t.Parallel()

	rules := []serviceclass.Rule{mustRule(t, mustGlob(t, "svc-*"))}
	a := accountOf(t, "svc-deploy")
	p := storedPrincipal(t, "alice", classifyTime())

	for name, in := range map[string]struct {
		at time.Time
		by string
	}{
		"no actor": {at: classifyTime(), by: ""},
		"no time":  {at: time.Time{}, by: "admin"},
	} {
		c, err := serviceclass.ClassifyNew(rules, a, in.at, in.by)
		if !errors.Is(err, serviceclass.ErrRuleInvalid) || !c.IsZero() {
			t.Errorf("%s: ClassifyNew = %+v, %v; want ErrRuleInvalid", name, c, err)
		}

		c, err = serviceclass.ClassifySignIn(rules, p, a, in.at, in.by)
		if !errors.Is(err, serviceclass.ErrRuleInvalid) || !c.IsZero() {
			t.Errorf("%s: ClassifySignIn = %+v, %v; want ErrRuleInvalid", name, c, err)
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
		{serviceclass.Scope{}, "", false},
	} {
		if got := tc.scope.Covers(tc.home); got != tc.want {
			t.Errorf("scope %q covers %q = %t, want %t", tc.scope.Namespace(), tc.home, got, tc.want)
		}
	}

	f := ruleFields(t, mustGlob(t, "svc-*"))
	f.Scope = acme

	r, err := serviceclass.NewRule(f)
	if err != nil {
		t.Fatalf("NewRule = %v", err)
	}

	a := accountOf(t, "svc-deploy")
	if c, classifyErr := serviceclass.Classify(r, a, classifyTime(), "admin"); classifyErr != nil || !c.IsZero() {
		t.Fatalf("a rule of acme on an account of the installation = %+v, %v; want none", c, classifyErr)
	}

	a.Home = "acme"
	if c, classifyErr := serviceclass.Classify(r, a, classifyTime(), "admin"); classifyErr != nil || c.IsZero() {
		t.Fatalf("a rule of acme on its own account = %+v, %v; want a classification", c, classifyErr)
	}
}

// storedPrincipal returns the stored person of the account of accountOf, with
// the username username, made at the time at.
func storedPrincipal(t *testing.T, username string, at time.Time) serviceclass.Principal {
	t.Helper()

	return serviceclass.Principal{
		Record: principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-1", Subject: "alice", DisplayName: "",
			Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0, BreakGlass: false,
		},
		Classification: serviceclass.Classification{}, DeclassifiedAt: time.Time{}, Username: username, OwnerID: "",
		Key: accountOf(t, username).Key,
	}
}

// TestClassifySignInRename checks that only a rename into a glob classifies a
// stored principal.
func TestClassifySignInRename(t *testing.T) {
	t.Parallel()

	rules := []serviceclass.Rule{mustRule(t, mustGlob(t, "svc-*"))}

	for _, tc := range []struct {
		old, now string
		want     bool
	}{
		{"alice", "svc-alice", true},
		{"svc-a", "svc-b", false},
		{"svc-a", "svc-a", false},
		{"svc-a", "alice", false},
		{"alice", "bob", false},
	} {
		p := storedPrincipal(t, tc.old, classifyTime())

		c, err := serviceclass.ClassifySignIn(rules, p, accountOf(t, tc.now), classifyTime(), "x")
		if err != nil || c.IsZero() == tc.want {
			t.Errorf("rename %q to %q = %+v, %v; want classified %t", tc.old, tc.now, c, err, tc.want)
		}
	}
}

// TestClassifySignInClaim checks which stored principals a rule on a claim
// reaches at a sign-in.
func TestClassifySignInClaim(t *testing.T) {
	t.Parallel()

	claim, err := serviceclass.ClaimMatcher("user_type", []string{"bot"})
	if err != nil {
		t.Fatalf("ClaimMatcher = %v", err)
	}

	written := classifyTime()
	bot := accountOf(t, "alice")
	bot.Claims = map[string]string{"user_type": "bot"}

	for _, tc := range []struct {
		name         string
		existing     serviceclass.ExistingPrincipals
		created      time.Time
		declassified time.Time
		want         bool
	}{
		{"an older principal and apply", serviceclass.ExistingApply, written.Add(-time.Hour), time.Time{}, true},
		{"an older principal and skip", serviceclass.ExistingSkip, written.Add(-time.Hour), time.Time{}, false},
		{"an older principal and refuse", serviceclass.ExistingRefuse, written.Add(-time.Hour), time.Time{}, false},
		{"an older principal and confirm", serviceclass.ExistingConfirm, written.Add(-time.Hour), time.Time{}, false},
		{"a newer principal and skip", serviceclass.ExistingSkip, written.Add(time.Hour), time.Time{}, true},
		{"a principal of the same time", serviceclass.ExistingSkip, written, time.Time{}, true},
		{
			"a person again after the write",
			serviceclass.ExistingApply, written.Add(-time.Hour), written.Add(time.Hour), false,
		},
		{
			"a person again before the write",
			serviceclass.ExistingApply, written.Add(-2 * time.Hour), written.Add(-time.Hour), true,
		},
	} {
		f := ruleFields(t, claim)
		f.Existing = tc.existing

		r, ruleErr := serviceclass.NewRule(f)
		if ruleErr != nil {
			t.Fatalf("NewRule = %v", ruleErr)
		}

		p := storedPrincipal(t, "alice", tc.created)
		p.DeclassifiedAt = tc.declassified

		c, signInErr := serviceclass.ClassifySignIn([]serviceclass.Rule{r}, p, bot, written, "x")
		if signInErr != nil || c.IsZero() == tc.want {
			t.Errorf("%s = %+v, %v; want classified %t", tc.name, c, signInErr, tc.want)
		}
	}
}

// TestClassifySignInHostile refuses an account that is not the account of the
// principal, and keeps a classification.
func TestClassifySignInHostile(t *testing.T) {
	t.Parallel()

	r := mustRule(t, mustGlob(t, "svc-*"))
	rules := []serviceclass.Rule{r}
	p := storedPrincipal(t, "alice", classifyTime())

	key, err := serviceclass.NewKey("gitlab:gitlab.example.com", "43")
	if err != nil {
		t.Fatalf("NewKey = %v", err)
	}

	otherKey, otherHome := accountOf(t, "svc-a"), accountOf(t, "svc-a")
	otherKey.Key = key
	otherHome.Home = "acme"

	for name, a := range map[string]serviceclass.Account{"another key": otherKey, "another home": otherHome} {
		c, signInErr := serviceclass.ClassifySignIn(rules, p, a, classifyTime(), "x")
		if !errors.Is(signInErr, serviceclass.ErrRuleInvalid) || !c.IsZero() {
			t.Errorf("%s = %+v, %v; want ErrRuleInvalid", name, c, signInErr)
		}
	}

	p.Classification, err = serviceclass.StoredClassification(r.ID(), classifyTime(), "admin")
	if err != nil {
		t.Fatalf("StoredClassification = %v", err)
	}

	c, err := serviceclass.ClassifySignIn(rules, p, accountOf(t, "svc-a"), classifyTime(), "x")
	if err != nil || !c.IsZero() {
		t.Fatalf("a classified principal = %+v, %v; want no new classification", c, err)
	}
}

// TestStoredClassificationHostile refuses a row that holds only some of the
// values.
func TestStoredClassificationHostile(t *testing.T) {
	t.Parallel()

	id := serviceclass.NewRuleID()

	for name, call := range map[string]func() (serviceclass.Classification, error){
		"no time": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, time.Time{}, "admin")
		},
		"no actor": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, classifyTime(), "")
		},
		"no rule": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification("", classifyTime(), "admin")
		},
		"a hidden character": func() (serviceclass.Classification, error) {
			return serviceclass.StoredClassification(id, classifyTime(), "ad\u202emin")
		},
	} {
		if c, err := call(); !errors.Is(err, serviceclass.ErrRuleInvalid) || !c.IsZero() {
			t.Errorf("%s: %+v, %v; want ErrRuleInvalid", name, c, err)
		}
	}

	if c, err := serviceclass.StoredClassification("", time.Time{}, ""); err != nil || !c.IsZero() {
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
		"a source with no name":         {"ldap:", "42"},
		"a source with no colon":        {"ldap", "42"},
		"a kind in uppercase":           {"LDAP:corp", "42"},
		"a source with a space":         {"ldap:corp a", "42"},
		"a source with a line feed":     {"ldap:corp\n", "42"},
		"a source that is not ASCII":    {"ldap:c\u043erp", "42"},
		"a source that is too long":     {"ldap:" + strings.Repeat("a", serviceclass.MaxSourceLength), "42"},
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

// TestValidateNewHostile refuses the principals and the accounts that
// cannot go together.
func TestValidateNewHostile(t *testing.T) {
	t.Parallel()

	person := principal.Principal{
		CreatedAt: classifyTime(), UpdatedAt: classifyTime(), DisabledAt: time.Time{}, ID: "prn-1", Subject: "alice",
		DisplayName: "", Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}

	if err := serviceclass.ValidateNew(person, accountOf(t, "alice")); err != nil {
		t.Fatalf("a person = %v, want nil", err)
	}

	for name, change := range map[string]func(p *principal.Principal, a *serviceclass.Account){
		"no key":               func(_ *principal.Principal, a *serviceclass.Account) { a.Key = serviceclass.Key{} },
		"no username":          func(_ *principal.Principal, a *serviceclass.Account) { a.Username = "" },
		"a long username":      func(_ *principal.Principal, a *serviceclass.Account) { a.Username = strings.Repeat("a", 256) },
		"a hidden character":   func(_ *principal.Principal, a *serviceclass.Account) { a.Username = "a\u200bb" },
		"a break-glass person": func(p *principal.Principal, _ *serviceclass.Account) { p.BreakGlass = true },
		"a built-in source":    func(p *principal.Principal, _ *serviceclass.Account) { p.Source = principal.SourceBuiltin },
		"an agent":             func(p *principal.Principal, _ *serviceclass.Account) { p.Kind = principal.KindAgent },
		"a person of a namespace": func(p *principal.Principal, a *serviceclass.Account) {
			a.Home = "acme"
			p.Namespace = namespace.Name("acme")
		},
		"an account of another home": func(_ *principal.Principal, a *serviceclass.Account) { a.Home = "acme" },
		"a service principal with an account of another home": func(
			p *principal.Principal, _ *serviceclass.Account,
		) {
			p.Kind, p.Namespace = principal.KindService, "acme"
		},
	} {
		p, a := person, accountOf(t, "alice")
		change(&p, &a)

		if err := serviceclass.ValidateNew(p, a); !errors.Is(err, serviceclass.ErrAccountInvalid) {
			t.Errorf("%s = %v, want ErrAccountInvalid", name, err)
		}
	}
}

// storedSet returns stored persons of the installation with the IDs ids, each
// with a username that "svc-*" matches.
func storedSet(t *testing.T, ids ...string) []serviceclass.Principal {
	t.Helper()

	out := make([]serviceclass.Principal, 0, len(ids))

	for _, id := range ids {
		p := storedPrincipal(t, "svc-a", classifyTime())
		p.Record.ID = id
		out = append(out, p)
	}

	return out
}

func mustClaimRule(t *testing.T) serviceclass.Rule {
	t.Helper()

	m, err := serviceclass.ClaimMatcher("user_type", []string{"bot"})
	if err != nil {
		t.Fatalf("ClaimMatcher = %v", err)
	}

	return mustRule(t, m)
}

// TestReclassifySet checks which stored principals are in the set of a rule,
// and that a rule on a claim says that its matches are not known.
func TestReclassifySet(t *testing.T) {
	t.Parallel()

	glob := mustRule(t, mustGlob(t, "svc-*"))
	existing := storedSet(t, "prn-b", "prn-a", "prn-b", "prn-other-name", "prn-other-home", "prn-classified")
	existing[3].Username = "alice"
	existing[4].Record.Namespace = "acme"

	var err error
	if existing[5].Classification, err = serviceclass.StoredClassification(glob.ID(), classifyTime(), "x"); err != nil {
		t.Fatalf("StoredClassification = %v", err)
	}

	set := serviceclass.NewReclassifySet(glob, existing)
	if !slices.Equal(set.IDs(), []string{"prn-a", "prn-b"}) || set.Count() != 2 || set.Unknown() != 0 {
		t.Errorf("a glob: IDs %v, unknown %d; want prn-a and prn-b, 0", set.IDs(), set.Unknown())
	}

	// The claim can match each principal of the home with no classification:
	// prn-a, prn-b and prn-other-name.
	set = serviceclass.NewReclassifySet(mustClaimRule(t), existing)
	if set.Count() != 0 || set.Unknown() != 3 {
		t.Errorf("a claim: count %d, unknown %d; want 0, 3", set.Count(), set.Unknown())
	}
}

// TestValidateNewNamesItsOwnRefusal checks that ValidateNew refuses a
// server-made record and an agent itself, and not only through the checks of
// the record.
func TestValidateNewNamesItsOwnRefusal(t *testing.T) {
	t.Parallel()

	builtin, agent := storedPrincipal(
		t,
		"alice",
		classifyTime(),
	).Record, storedPrincipal(
		t,
		"alice",
		classifyTime(),
	).Record
	builtin.Source = principal.SourceBuiltin
	agent.Kind = principal.KindAgent

	for text, p := range map[string]principal.Principal{
		"a principal that the server makes": builtin,
		"is a person or a service":          agent,
	} {
		err := serviceclass.ValidateNew(p, accountOf(t, "alice"))
		if !errors.Is(err, serviceclass.ErrAccountInvalid) || !strings.Contains(err.Error(), text) {
			t.Errorf("err = %v, want ErrAccountInvalid with %q", err, text)
		}
	}
}

// TestDecide checks each value of existingPrincipals against a set, and that
// every refusal gives no principal to classify.
func TestDecide(t *testing.T) {
	t.Parallel()

	glob, claimRule := mustRule(t, mustGlob(t, "svc-*")), mustClaimRule(t)
	empty := serviceclass.NewReclassifySet(glob, nil)
	set := serviceclass.NewReclassifySet(glob, storedSet(t, "prn-b", "prn-a"))
	unknown := serviceclass.NewReclassifySet(claimRule, storedSet(t, "prn-b", "prn-a"))

	big := make([]string, serviceclass.MaxReclassified+1)
	for i := range big {
		big[i] = "prn-" + strconv.Itoa(i)
	}

	large := serviceclass.NewReclassifySet(glob, storedSet(t, big...))
	if large.Count() != serviceclass.MaxReclassified+1 {
		t.Fatalf("the large set holds %d IDs", large.Count())
	}

	for _, tc := range []struct {
		want   error
		name   string
		value  serviceclass.ExistingPrincipals
		digest string
		set    serviceclass.ReclassifySet
		count  int
	}{
		{nil, "refuse with none", serviceclass.ExistingRefuse, "", empty, 0},
		{serviceclass.ErrReclassifyRefused, "refuse with two", serviceclass.ExistingRefuse, "", set, 0},
		{nil, "skip", serviceclass.ExistingSkip, "", set, 0},
		{nil, "apply", serviceclass.ExistingApply, "", set, 2},
		{nil, "confirm the set", serviceclass.ExistingConfirm, set.Digest(), set, 2},
		{nil, "confirm the empty set", serviceclass.ExistingConfirm, empty.Digest(), empty, 0},
		{serviceclass.ErrReclassifyStale, "confirm another set", serviceclass.ExistingConfirm, empty.Digest(), set, 0},
		{serviceclass.ErrReclassifyStale, "confirm with no digest", serviceclass.ExistingConfirm, "", set, 0},
		{serviceclass.ErrReclassifyStale, "confirm in uppercase", serviceclass.ExistingConfirm, strings.ToUpper(set.Digest()), set, 0},
		{serviceclass.ErrRuleInvalid, "apply with a digest", serviceclass.ExistingApply, set.Digest(), set, 0},
		{serviceclass.ErrRuleInvalid, "an unknown value", "force", "", set, 0},
		{serviceclass.ErrRuleInvalid, "no value", "", "", set, 0},
		{serviceclass.ErrReclassifyUnknown, "refuse with unknown", serviceclass.ExistingRefuse, "", unknown, 0},
		{serviceclass.ErrReclassifyUnknown, "confirm with unknown", serviceclass.ExistingConfirm, unknown.Digest(), unknown, 0},
		{nil, "skip with unknown", serviceclass.ExistingSkip, "", unknown, 0},
		{nil, "apply with unknown", serviceclass.ExistingApply, "", unknown, 0},
		{nil, "refuse a claim with none", serviceclass.ExistingRefuse, "", serviceclass.NewReclassifySet(claimRule, nil), 0},
		{serviceclass.ErrReclassifyLimit, "apply too many", serviceclass.ExistingApply, "", large, 0},
		{serviceclass.ErrReclassifyLimit, "confirm too many", serviceclass.ExistingConfirm, large.Digest(), large, 0},
	} {
		got, err := tc.value.Decide(tc.set, tc.digest)
		if !errors.Is(err, tc.want) || got.Count() != tc.count {
			t.Errorf("%s = %d principals, %v; want %d, %v", tc.name, got.Count(), err, tc.count, tc.want)
		}

		var typed *serviceclass.ReclassifyError
		if errors.As(err, &typed) && (typed.Count != tc.set.Count() || typed.Unknown != tc.set.Unknown()) {
			t.Errorf("%s: the error counts %d and %d, want %d and %d", tc.name, typed.Count, typed.Unknown,
				tc.set.Count(), tc.set.Unknown())
		}
	}
}

// TestDigestIsStable pins the digest of a set: the SHA-256 of "prn-a\n".
func TestDigestIsStable(t *testing.T) {
	t.Parallel()

	const want = "bc58d38dbe133d1ee62e0f27116d36d02ed637c1b126ed97af174b9535edfb1d"

	set := serviceclass.NewReclassifySet(mustRule(t, mustGlob(t, "svc-*")), storedSet(t, "prn-a"))
	if got := set.Digest(); got != want {
		t.Fatalf("digest = %s, want %s", got, want)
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
