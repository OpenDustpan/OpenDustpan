package principal_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const testUnit = "1f0c2c1e-0000-4000-8000-00000000000a"

func classifyTime() time.Time { return time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC) }

func mustGlob(t *testing.T, pattern string) principal.Matcher {
	t.Helper()

	m, err := principal.GlobMatcher(pattern)
	if err != nil {
		t.Fatalf("GlobMatcher(%q) = %v", pattern, err)
	}

	return m
}

func ruleFields(t *testing.T, m principal.Matcher) principal.ClassificationRuleFields {
	t.Helper()

	return principal.ClassificationRuleFields{
		CreatedAt: classifyTime(), UpdatedAt: classifyTime(), Matcher: m, Scope: principal.InstallationScope(),
		ID: principal.NewClassificationRuleID(), OwnerID: "", CreatedBy: "admin", Existing: principal.ExistingRefuse,
		Revision: 1,
	}
}

func mustRule(t *testing.T, m principal.Matcher) principal.ClassificationRule {
	t.Helper()

	r, err := principal.NewClassificationRule(ruleFields(t, m))
	if err != nil {
		t.Fatalf("NewClassificationRule = %v", err)
	}

	return r
}

func accountOf(t *testing.T, username string) principal.ExternalAccount {
	t.Helper()

	key, err := principal.NewExternalKey("gitlab:gitlab.example.com", "42")
	if err != nil {
		t.Fatalf("NewExternalKey = %v", err)
	}

	return principal.ExternalAccount{
		Claims: nil, DirectoryGroups: nil, DirectoryUnits: nil, Username: username, Key: key,
	}
}

// TestClassificationRuleHostile sends values that no rule can hold straight
// to the constructors.
func TestClassificationRuleHostile(t *testing.T) {
	t.Parallel()

	good := mustGlob(t, "svc-*")

	build := func(change func(f *principal.ClassificationRuleFields)) func() error {
		return func() error {
			f := ruleFields(t, good)
			change(&f)
			_, err := principal.NewClassificationRule(f)

			return err
		}
	}
	glob := func(pattern string) func() error {
		return func() error {
			_, err := principal.GlobMatcher(pattern)

			return err
		}
	}
	claim := func(name string, values ...string) func() error {
		return func() error {
			_, err := principal.ClaimMatcher(name, values)

			return err
		}
	}
	ldap := func(kind principal.MatcherKind, id string) func() error {
		return func() error {
			_, err := principal.LDAPMatcher(kind, id)

			return err
		}
	}

	cases := []struct {
		name string
		call func() error
		want error
	}{
		{"an empty glob", glob(""), principal.ErrGlobInvalid},
		{"a glob of one star", glob("*"), principal.ErrGlobInvalid},
		{"a glob of stars", glob("****"), principal.ErrGlobInvalid},
		{"a glob that is too long", glob(strings.Repeat("a", principal.MaxGlobLength+1)), principal.ErrGlobInvalid},
		{"a glob with a question mark", glob("svc-?"), principal.ErrGlobInvalid},
		{"a glob with a class", glob("svc-[a-z]"), principal.ErrGlobInvalid},
		{"a glob with a percent sign", glob("svc-%"), principal.ErrGlobInvalid},
		{"a glob with a space", glob("svc *"), principal.ErrGlobInvalid},
		{"a glob with a line feed", glob("svc-*\n"), principal.ErrGlobInvalid},
		{"a glob with NUL", glob("svc\x00*"), principal.ErrGlobInvalid},
		{"a glob with a Cyrillic letter", glob("sv\u0441-*"), principal.ErrGlobInvalid},
		{"a claim that the exchange checks", claim("iss", "x"), principal.ErrMatcherInvalid},
		{"a claim with no value", claim("user_login"), principal.ErrMatcherInvalid},
		{"a claim with an empty value", claim("user_login", ""), principal.ErrMatcherInvalid},
		{
			"an LDAP group by its name",
			ldap(principal.MatcherLDAPGroup, "cn=bots,dc=example"),
			principal.ErrMatcherInvalid,
		},
		{
			"an LDAP ID in uppercase",
			ldap(principal.MatcherLDAPUnit, strings.ToUpper(testUnit)),
			principal.ErrMatcherInvalid,
		},
		{
			"an LDAP ID with no hyphens",
			ldap(principal.MatcherLDAPUnit, strings.Repeat("a", 36)),
			principal.ErrMatcherInvalid,
		},
		{"an empty LDAP ID", ldap(principal.MatcherLDAPGroup, ""), principal.ErrMatcherInvalid},
		{"an LDAP matcher of another kind", ldap(principal.MatcherGlob, testUnit), principal.ErrMatcherInvalid},
		{"no scope", build(func(f *principal.ClassificationRuleFields) {
			f.Scope = principal.ClassificationScope{}
		}), principal.ErrRuleScopeMissing},
		{"a scope with a bad name", func() error {
			_, err := principal.NamespaceScope("")

			return err
		}, principal.ErrRuleScopeMissing},
		{"no matcher", build(func(f *principal.ClassificationRuleFields) {
			f.Matcher = principal.Matcher{}
		}), principal.ErrMatcherInvalid},
		{"no ID", build(func(f *principal.ClassificationRuleFields) { f.ID = "" }), principal.ErrClassificationInvalid},
		{"an ID with only the prefix", build(func(f *principal.ClassificationRuleFields) {
			f.ID = "scr-"
		}), principal.ErrClassificationInvalid},
		{"an ID with a line feed", build(func(f *principal.ClassificationRuleFields) {
			f.ID = "scr-a\nb"
		}), principal.ErrClassificationInvalid},
		{"no creator", build(func(f *principal.ClassificationRuleFields) {
			f.CreatedBy = ""
		}), principal.ErrClassificationInvalid},
		{"an owner that is a name", build(func(f *principal.ClassificationRuleFields) {
			f.OwnerID = "alice"
		}), principal.ErrClassificationInvalid},
		{"an unknown value of existingPrincipals", build(func(f *principal.ClassificationRuleFields) {
			f.Existing = "force"
		}), principal.ErrClassificationInvalid},
		{"no value of existingPrincipals", build(func(f *principal.ClassificationRuleFields) {
			f.Existing = ""
		}), principal.ErrClassificationInvalid},
		{"no time", build(func(f *principal.ClassificationRuleFields) {
			f.CreatedAt = time.Time{}
		}), principal.ErrClassificationInvalid},
		{"an update before the creation", build(func(f *principal.ClassificationRuleFields) {
			f.UpdatedAt = f.CreatedAt.Add(-time.Second)
		}), principal.ErrClassificationInvalid},
		{"revision 0", build(func(f *principal.ClassificationRuleFields) {
			f.Revision = 0
		}), principal.ErrClassificationInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.call()
			if !errors.Is(err, tc.want) || !errors.Is(err, principal.ErrClassificationInvalid) {
				t.Fatalf("err = %v, want %v and ErrClassificationInvalid", err, tc.want)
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

	pattern := strings.Repeat("a*", principal.MaxGlobLength/2-1) + "b"
	name := strings.Repeat("a", principal.MaxExternalUsernameLength)

	if mustGlob(t, pattern).Matches(accountOf(t, name)) {
		t.Fatal("the pattern matches, want no match")
	}
}

// TestMatcherKinds checks the claim and the LDAP matchers, and that neither
// matches an account whose claims and entries are not known.
func TestMatcherKinds(t *testing.T) {
	t.Parallel()

	claim, err := principal.ClaimMatcher("user_type", []string{"bot", "app"})
	if err != nil {
		t.Fatalf("ClaimMatcher = %v", err)
	}

	group, err := principal.LDAPMatcher(principal.MatcherLDAPGroup, testUnit)
	if err != nil {
		t.Fatalf("LDAPMatcher = %v", err)
	}

	unit, err := principal.LDAPMatcher(principal.MatcherLDAPUnit, testUnit)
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
		m    principal.Matcher
		a    principal.ExternalAccount
		want bool
	}{
		{"claim", claim, known, true},
		{"claim with another value", claim, other, false},
		{"claim that is not known", claim, accountOf(t, "bot"), false},
		{"group", group, known, true},
		{"group that is not known", group, accountOf(t, testUnit), false},
		{"a group is no OU", unit, known, false},
		{"zero matcher", principal.Matcher{}, known, false},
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
// and that a zero rule and a missing actor classify nothing.
func TestClassify(t *testing.T) {
	t.Parallel()

	r := mustRule(t, mustGlob(t, "svc-*"))
	a := accountOf(t, "svc-deploy")

	c, ok := principal.Classify(r, a, classifyTime(), "admin")
	if !ok || c.RuleID() != r.ID() || !c.At().Equal(classifyTime()) || c.By() != "admin" {
		t.Fatalf("Classify = %+v, %t", c, ok)
	}

	if c, ok = principal.Classify(principal.ClassificationRule{}, a, classifyTime(), "admin"); ok || !c.IsZero() {
		t.Fatal("the zero rule classified an account")
	}

	if _, ok = principal.Classify(r, a, classifyTime(), ""); ok {
		t.Fatal("a classification with no actor was made")
	}

	if _, ok = principal.Classify(r, a, time.Time{}, "admin"); ok {
		t.Fatal("a classification with no time was made")
	}

	rules := []principal.ClassificationRule{mustRule(t, mustGlob(t, "x*")), r, mustRule(t, mustGlob(t, "svc*"))}
	if c, ok = principal.ClassifyNew(rules, a, classifyTime(), "admin"); !ok || c.RuleID() != r.ID() {
		t.Fatalf("ClassifyNew = %+v, %t; want the first rule that matches", c, ok)
	}
}

// TestClassifyRename checks that only a rename into a glob classifies.
func TestClassifyRename(t *testing.T) {
	t.Parallel()

	rules := []principal.ClassificationRule{mustRule(t, mustGlob(t, "svc-*"))}

	for _, tc := range []struct {
		old, now string
		want     bool
	}{
		{"alice", "svc-alice", true},
		{"svc-a", "svc-b", false},
		{"svc-a", "alice", false},
		{"alice", "bob", false},
	} {
		if _, ok := principal.ClassifyRename(rules, tc.old, accountOf(t, tc.now), classifyTime(), "x"); ok != tc.want {
			t.Errorf("rename %q to %q classifies = %t, want %t", tc.old, tc.now, ok, tc.want)
		}
	}
}

// TestStoredClassificationHostile refuses a row that holds only some of the
// values.
func TestStoredClassificationHostile(t *testing.T) {
	t.Parallel()

	id := principal.NewClassificationRuleID()

	for name, call := range map[string]func() (principal.Classification, error){
		"no time": func() (principal.Classification, error) {
			return principal.StoredClassification(id, time.Time{}, "admin")
		},
		"no actor": func() (principal.Classification, error) {
			return principal.StoredClassification(id, classifyTime(), "")
		},
		"no rule": func() (principal.Classification, error) {
			return principal.StoredClassification("", classifyTime(), "admin")
		},
		"a hidden character": func() (principal.Classification, error) {
			return principal.StoredClassification(id, classifyTime(), "ad\u202emin")
		},
	} {
		if c, err := call(); !errors.Is(err, principal.ErrClassificationInvalid) || !c.IsZero() {
			t.Errorf("%s: %+v, %v; want ErrClassificationInvalid", name, c, err)
		}
	}

	if c, err := principal.StoredClassification("", time.Time{}, ""); err != nil || !c.IsZero() {
		t.Fatalf("no classification = %+v, %v; want the zero value", c, err)
	}
}

// TestExternalKeyHostile sends values that name no account straight to the
// constructor.
func TestExternalKeyHostile(t *testing.T) {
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
		"a source that is too long":     {"ldap:" + strings.Repeat("a", principal.MaxExternalSourceLength), "42"},
		"no ID":                         {source, ""},
		"an ID with a space":            {source, "4 2"},
		"an ID with NUL":                {source, "42\x00"},
		"an ID with a delete character": {source, "42\x7f"},
		"an ID that is not ASCII":       {source, "\uff14\uff12"},
		"an ID that is too long":        {source, strings.Repeat("4", principal.MaxExternalIDLength+1)},
	} {
		key, err := principal.NewExternalKey(in[0], in[1])
		if !errors.Is(err, principal.ErrExternalAccountInvalid) || !key.IsZero() {
			t.Errorf("%s: %+v, %v; want ErrExternalAccountInvalid", name, key, err)
		}
	}
}

// TestValidateNewExternalHostile refuses the principals and the accounts that
// cannot go together.
func TestValidateNewExternalHostile(t *testing.T) {
	t.Parallel()

	person := principal.Principal{
		CreatedAt: classifyTime(), UpdatedAt: classifyTime(), DisabledAt: time.Time{}, ID: "prn-1", Subject: "alice",
		DisplayName: "", Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}

	if err := principal.ValidateNewExternal(person, accountOf(t, "alice")); err != nil {
		t.Fatalf("a person = %v, want nil", err)
	}

	for name, change := range map[string]func(p *principal.Principal, a *principal.ExternalAccount){
		"no key":               func(_ *principal.Principal, a *principal.ExternalAccount) { a.Key = principal.ExternalKey{} },
		"no username":          func(_ *principal.Principal, a *principal.ExternalAccount) { a.Username = "" },
		"a long username":      func(_ *principal.Principal, a *principal.ExternalAccount) { a.Username = strings.Repeat("a", 256) },
		"a hidden character":   func(_ *principal.Principal, a *principal.ExternalAccount) { a.Username = "a\u200bb" },
		"a break-glass person": func(p *principal.Principal, _ *principal.ExternalAccount) { p.BreakGlass = true },
		"a built-in source":    func(p *principal.Principal, _ *principal.ExternalAccount) { p.Source = principal.SourceBuiltin },
		"an agent":             func(p *principal.Principal, _ *principal.ExternalAccount) { p.Kind = principal.KindAgent },
		"a person of a namespace": func(p *principal.Principal, _ *principal.ExternalAccount) {
			p.Namespace = namespace.Name("acme")
		},
	} {
		p, a := person, accountOf(t, "alice")
		change(&p, &a)

		if err := principal.ValidateNewExternal(p, a); !errors.Is(err, principal.ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
}

// TestDecide checks each value of existingPrincipals against a set, and that
// every refusal gives no principal to classify.
func TestDecide(t *testing.T) {
	t.Parallel()

	empty := principal.NewReclassifySet(nil)
	set := principal.NewReclassifySet([]string{"prn-b", "prn-a", "prn-b"})

	if !slices.Equal(set.IDs(), []string{"prn-a", "prn-b"}) {
		t.Fatalf("IDs = %v, want the sorted IDs, each once", set.IDs())
	}

	big := make([]string, principal.MaxReclassified+1)
	for i := range big {
		big[i] = "prn-" + strings.Repeat("a", i%50) + string(rune('0'+i%10)) + time.Duration(i).String()
	}

	large := principal.NewReclassifySet(big)
	if large.Count() != principal.MaxReclassified+1 {
		t.Fatalf("the large set holds %d IDs", large.Count())
	}

	for _, tc := range []struct {
		want   error
		name   string
		value  principal.ExistingPrincipals
		digest string
		set    principal.ReclassifySet
		count  int
	}{
		{nil, "refuse with none", principal.ExistingRefuse, "", empty, 0},
		{principal.ErrReclassifyRefused, "refuse with two", principal.ExistingRefuse, "", set, 0},
		{nil, "skip", principal.ExistingSkip, "", set, 0},
		{nil, "apply", principal.ExistingApply, "", set, 2},
		{nil, "confirm the set", principal.ExistingConfirm, set.Digest(), set, 2},
		{nil, "confirm the empty set", principal.ExistingConfirm, empty.Digest(), empty, 0},
		{principal.ErrReclassifyStale, "confirm another set", principal.ExistingConfirm, empty.Digest(), set, 0},
		{principal.ErrReclassifyStale, "confirm with no digest", principal.ExistingConfirm, "", set, 0},
		{principal.ErrReclassifyStale, "confirm in uppercase", principal.ExistingConfirm, strings.ToUpper(set.Digest()), set, 0},
		{principal.ErrClassificationInvalid, "apply with a digest", principal.ExistingApply, set.Digest(), set, 0},
		{principal.ErrClassificationInvalid, "an unknown value", "force", "", set, 0},
		{principal.ErrClassificationInvalid, "no value", "", "", set, 0},
		{principal.ErrReclassifyLimit, "apply too many", principal.ExistingApply, "", large, 0},
		{principal.ErrReclassifyLimit, "confirm too many", principal.ExistingConfirm, large.Digest(), large, 0},
	} {
		got, err := tc.value.Decide(tc.set, tc.digest)
		if !errors.Is(err, tc.want) || got.Count() != tc.count {
			t.Errorf("%s = %d principals, %v; want %d, %v", tc.name, got.Count(), err, tc.count, tc.want)
		}

		var typed *principal.ReclassifyError
		if errors.As(err, &typed) && typed.Count != tc.set.Count() {
			t.Errorf("%s: the error counts %d, want %d", tc.name, typed.Count, tc.set.Count())
		}
	}
}

// TestDigestIsStable pins the digest of a set: the SHA-256 of "prn-a\n".
func TestDigestIsStable(t *testing.T) {
	t.Parallel()

	const want = "bc58d38dbe133d1ee62e0f27116d36d02ed637c1b126ed97af174b9535edfb1d"
	if got := principal.NewReclassifySet([]string{"prn-a"}).Digest(); got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
}

// TestParseExistingPrincipals reads the four values and the default.
func TestParseExistingPrincipals(t *testing.T) {
	t.Parallel()

	if v, err := principal.ParseExistingPrincipals(""); err != nil || v != principal.ExistingRefuse {
		t.Fatalf("the default = %q, %v; want refuse", v, err)
	}

	for _, s := range []string{"REFUSE", "apply ", "all", "\x00"} {
		if _, err := principal.ParseExistingPrincipals(s); !errors.Is(err, principal.ErrClassificationInvalid) {
			t.Errorf("%q = %v, want ErrClassificationInvalid", s, err)
		}
	}
}

// TestClassificationRuleRef keeps request text out of the audit object.
func TestClassificationRuleRef(t *testing.T) {
	t.Parallel()

	if got := principal.ClassificationRuleRef("x\nforged"); got != "service-classification-rule:invalid" {
		t.Fatalf("ref = %q", got)
	}
}
