package serviceclass_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

func classifyTime() time.Time { return time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC) }

func attempt(username string) serviceclass.Attempt {
	return serviceclass.Attempt{At: classifyTime(), By: "admin", Username: username}
}

func mustGlob(t *testing.T, pattern string) serviceclass.Glob {
	t.Helper()

	g, err := serviceclass.NewGlob(pattern)
	if err != nil {
		t.Fatalf("NewGlob(%q) = %v", pattern, err)
	}

	return g
}

func ruleFields(t *testing.T, pattern string) serviceclass.RuleFields {
	t.Helper()

	return serviceclass.RuleFields{
		CreatedAt: classifyTime(), UpdatedAt: classifyTime(), Glob: mustGlob(t, pattern),
		ID: serviceclass.NewRuleID(), OwnerID: "", CreatedBy: "admin", Existing: serviceclass.ExistingRefuse,
		Revision: 1,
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

func mustRule(t *testing.T, pattern string) serviceclass.Rule {
	t.Helper()

	return storedRule(t, ruleFields(t, pattern))
}

func record(kind principal.Kind) principal.Principal {
	return principal.Principal{
		CreatedAt: classifyTime(), UpdatedAt: classifyTime(), DisabledAt: time.Time{}, ID: "prn-a",
		Subject: "corp:42", DisplayName: "Alice", Kind: kind, Source: principal.SourceOIDC, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}
}

func storedFields(kind principal.Kind, username string) serviceclass.Fields {
	return serviceclass.Fields{
		Record: record(kind), Classification: serviceclass.Classification{}, Username: username, OwnerID: "",
		SignedIn: true,
	}
}

func mustStored(t *testing.T, f serviceclass.Fields) serviceclass.Principal {
	t.Helper()

	p, err := serviceclass.NewPrincipal(f)
	if err != nil {
		t.Fatalf("NewPrincipal = %v", err)
	}

	return p
}

// storedSet returns one person for each ID, each with the username svc-x.
func storedSet(t *testing.T, ids ...string) []serviceclass.Principal {
	t.Helper()

	out := make([]serviceclass.Principal, 0, len(ids))

	for _, id := range ids {
		f := storedFields(principal.KindPerson, "svc-x")
		f.Record.ID = id
		out = append(out, mustStored(t, f))
	}

	return out
}

// TestRuleHostile sends values that no rule can hold straight to the
// constructors.
func TestRuleHostile(t *testing.T) {
	t.Parallel()

	build := func(change func(f *serviceclass.RuleFields)) func() error {
		return func() error {
			f := ruleFields(t, "svc-*")
			change(&f)
			_, err := serviceclass.StoredRule(f)

			return err
		}
	}
	glob := func(pattern string) func() error {
		return func() error {
			_, err := serviceclass.NewGlob(pattern)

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
		{"a glob that is too long", glob(strings.Repeat("a", 65)), serviceclass.ErrGlobInvalid},
		{"a glob with a question mark", glob("svc-?"), serviceclass.ErrGlobInvalid},
		{"a glob with a class", glob("svc-[a-z]"), serviceclass.ErrGlobInvalid},
		{"a glob with a percent sign", glob("svc-%"), serviceclass.ErrGlobInvalid},
		{"a glob with a space", glob("svc *"), serviceclass.ErrGlobInvalid},
		{"a glob with a line feed", glob("svc-*\n"), serviceclass.ErrGlobInvalid},
		{"a glob with NUL", glob("svc\x00*"), serviceclass.ErrGlobInvalid},
		{"a glob with a Cyrillic letter", glob("sv\u0441-*"), serviceclass.ErrGlobInvalid},
		{"no glob", build(func(f *serviceclass.RuleFields) {
			f.Glob = serviceclass.Glob{}
		}), serviceclass.ErrGlobInvalid},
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
			f.Existing = "apply"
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

	mustGlob(t, strings.Repeat("a", 64))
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
		if got := mustGlob(t, tc.pattern).Matches(tc.name); got != tc.want {
			t.Errorf("%q matches %q = %t, want %t", tc.pattern, tc.name, got, tc.want)
		}
	}

	var zero serviceclass.Glob
	if zero.Matches("") {
		t.Error("the zero glob matches an empty name")
	}
}

// TestGlobTimeIsBounded runs a pattern that takes exponential time in a
// matcher that tries each split.
func TestGlobTimeIsBounded(t *testing.T) {
	t.Parallel()

	pattern := strings.Repeat("a*", serviceclass.MaxGlobLength/2-1) + "b"
	if mustGlob(t, pattern).Matches(strings.Repeat("a", serviceclass.MaxUsernameLength)) {
		t.Fatal("the pattern matches, want no match")
	}
}

// requireRefused checks that no constructor and no decision takes the values f.
func requireRefused(t *testing.T, name string, f serviceclass.Fields) {
	t.Helper()

	_, err := serviceclass.NewPrincipal(f)
	if !errors.Is(err, serviceclass.ErrPrincipalInvalid) {
		t.Errorf("%s: %v, want ErrPrincipalInvalid", name, err)
	}

	// Validate of the record refuses some of the records too. This package
	// refuses each of them alone, except the record that is not valid.
	if name != "a record that is not valid" &&
		(errors.Is(err, principal.ErrInvalid) || errors.Is(err, principal.ErrReservedSubject)) {
		t.Errorf("%s: %v, want a refusal of this package", name, err)
	}

	if f.Record == record(principal.KindPerson) || f.Record.ID != "prn-a" {
		return
	}

	d, err := serviceclass.ClassifyNew([]serviceclass.Rule{mustRule(t, "svc-*")}, f.Record, attempt("svc-x"))
	if !errors.Is(err, serviceclass.ErrPrincipalInvalid) || d.Outcome() != "" {
		t.Errorf("%s as a new account: %+v, %v; want ErrPrincipalInvalid", name, d, err)
	}
}

// TestPrincipalHostile sends rows that no write makes.
func TestPrincipalHostile(t *testing.T) {
	t.Parallel()

	label, err := serviceclass.StoredClassification("scr-a", classifyTime(), "admin")
	if err != nil {
		t.Fatalf("StoredClassification = %v", err)
	}

	cases := []struct {
		change func(f *serviceclass.Fields)
		name   string
	}{
		{func(f *serviceclass.Fields) { f.Username = "a\nb" }, "a username with a line feed"},
		{func(f *serviceclass.Fields) { f.Username = "a\u202eb" }, "a username with a hidden character"},
		{func(f *serviceclass.Fields) { f.Username = strings.Repeat("a", 257) }, "a long username"},
		{func(f *serviceclass.Fields) { f.Record.BreakGlass = true }, "a break-glass account"},
		{func(f *serviceclass.Fields) {
			f.Record.Namespace, f.Record.Kind, f.Record.Source = "acme", principal.KindService, principal.SourceLocal
		}, "a service principal of a namespace"},
		{func(f *serviceclass.Fields) { f.Record.Source = principal.SourceBuiltin }, "a record of the server"},
		{func(f *serviceclass.Fields) { f.Record.Kind = principal.KindAgent }, "an agent"},
		{func(f *serviceclass.Fields) { f.Record.Kind = principal.KindWorkload }, "a workload"},
		{func(f *serviceclass.Fields) { f.Record.Subject = "" }, "no subject"},
		{func(f *serviceclass.Fields) { f.Record.Subject = "corp" }, "a subject with no provider"},
		{func(f *serviceclass.Fields) { f.Record.Subject = "corp:" }, "a subject with no ID"},
		{func(f *serviceclass.Fields) { f.Record.Subject = "Corp:42" }, "a provider ID in uppercase"},
		{func(f *serviceclass.Fields) { f.Record.Subject = "local:42" }, "a local user"},
		{func(f *serviceclass.Fields) { f.Record.Subject = "dev:admin" }, "the person of the dev sign-in"},
		{func(f *serviceclass.Fields) { f.Record.DisplayName = "a\nb" }, "a record that is not valid"},
		{func(f *serviceclass.Fields) { f.Record.ID = "alice" }, "no principal ID"},
		{func(f *serviceclass.Fields) {
			f.Record.Kind, f.OwnerID = principal.KindService, "alice"
		}, "an owner that is a name"},
		{func(f *serviceclass.Fields) { f.OwnerID = "prn-b" }, "a person with an owner"},
		{func(f *serviceclass.Fields) { f.Classification = label }, "a classified person"},
	}

	for _, tc := range cases {
		f := storedFields(principal.KindPerson, "alice")
		tc.change(&f)

		requireRefused(t, tc.name, f)
	}

	f := storedFields(principal.KindService, strings.Repeat("a", 256))
	f.Classification, f.OwnerID = label, "prn-b"

	if got := mustStored(t, f).Fields(); !reflect.DeepEqual(got, f) {
		t.Fatalf("stored = %+v, want %+v", got, f)
	}

	mustStored(t, storedFields(principal.KindPerson, ""))
}

// TestStoredClassification refuses a row that holds a part of the values.
func TestStoredClassification(t *testing.T) {
	t.Parallel()

	if c, err := serviceclass.StoredClassification("", time.Time{}, ""); err != nil || !c.IsZero() {
		t.Fatalf("an empty row = %+v, %v; want the zero value", c, err)
	}

	at := classifyTime()

	for _, tc := range []struct {
		at time.Time
		id serviceclass.RuleID
		by string
	}{
		{at, "", "admin"},
		{time.Time{}, "scr-a", "admin"},
		{at, "scr-a", ""},
		{at, "scr-a", "a\nb"},
		{at, "x", "admin"},
		{at, "scr-a", strings.Repeat("a", 256)},
	} {
		_, err := serviceclass.StoredClassification(tc.id, tc.at, tc.by)
		if !errors.Is(err, serviceclass.ErrRuleInvalid) {
			t.Errorf("%+v = %v, want ErrRuleInvalid", tc, err)
		}
	}

	c, err := serviceclass.StoredClassification("scr-a", at.Add(time.Microsecond), "admin")
	if err != nil || !c.At().Equal(at) || c.RuleID() != "scr-a" || c.By() != "admin" {
		t.Fatalf("classification = %+v, %v", c, err)
	}
}

// TestClassifyNew makes a new account a service principal by the first rule
// that matches it.
func TestClassifyNew(t *testing.T) {
	t.Parallel()

	bot, svc := mustRule(t, "bot"), mustRule(t, "svc-*")

	cases := []struct {
		name, username string
		want           serviceclass.Outcome
		by             serviceclass.RuleID
		rules          []serviceclass.Rule
	}{
		{
			"the first rule that matches",
			"svc-x",
			"classified",
			svc.ID(),
			[]serviceclass.Rule{bot, svc, mustRule(t, "svc-*")},
		},
		{"no rule that matches", "alice", "person", "", []serviceclass.Rule{bot, svc}},
		{"no rule", "svc-x", "person", "", nil},
		{"no rule and no username", "", "person", "", nil},
	}

	for _, tc := range cases {
		d, err := serviceclass.ClassifyNew(tc.rules, record(principal.KindPerson), attempt(tc.username))
		if err != nil || d.Outcome() != tc.want || d.Classification().RuleID() != tc.by {
			t.Errorf("%s: %+v, %v; want %s by %q", tc.name, d, err, tc.want, tc.by)
		}
	}
}

// TestClassifyFailsClosed gives an error, and no outcome, when the kind cannot
// be known.
func TestClassifyFailsClosed(t *testing.T) {
	t.Parallel()

	rules := []serviceclass.Rule{mustRule(t, "svc-*")}
	noActor, noTime := attempt("svc-x"), attempt("svc-x")
	noActor.By, noTime.At = "", time.Time{}

	for _, tc := range []struct {
		want  error
		name  string
		try   serviceclass.Attempt
		kind  principal.Kind
		rules []serviceclass.Rule
	}{
		{serviceclass.ErrUsernameUnknown, "no username", attempt(""), principal.KindPerson, rules},
		{serviceclass.ErrPrincipalInvalid, "a username with NUL", attempt("a\x00"), principal.KindPerson, nil},
		{serviceclass.ErrPrincipalInvalid, "a new service principal", attempt("svc-x"), principal.KindService, nil},
		{serviceclass.ErrRuleInvalid, "the zero rule", attempt("svc-x"), principal.KindPerson, []serviceclass.Rule{{}}},
		{serviceclass.ErrRuleInvalid, "no actor", noActor, principal.KindPerson, rules},
		{serviceclass.ErrRuleInvalid, "no time", noTime, principal.KindPerson, rules},
	} {
		d, err := serviceclass.ClassifyNew(tc.rules, record(tc.kind), tc.try)
		if !errors.Is(err, tc.want) || d.Outcome() != "" {
			t.Errorf("%s: %+v, %v; want %v", tc.name, d, err, tc.want)
		}
	}

	d, err := serviceclass.ClassifySignIn(nil, serviceclass.Principal{}, attempt("svc-x"))
	if !errors.Is(err, serviceclass.ErrPrincipalInvalid) || d.Outcome() != "" {
		t.Errorf("no stored principal: %+v, %v; want ErrPrincipalInvalid", d, err)
	}

	person := mustStored(t, storedFields(principal.KindPerson, "alice"))

	d, err = serviceclass.ClassifySignIn(rules, person, attempt("svc-\n"))
	if !errors.Is(err, serviceclass.ErrPrincipalInvalid) || d.Outcome() != "" {
		t.Errorf("a new username with a line feed: %+v, %v; want ErrPrincipalInvalid", d, err)
	}
}

// TestClassifySignIn changes a person only when the username changed into a
// glob, and never changes a service principal.
func TestClassifySignIn(t *testing.T) {
	t.Parallel()

	rules := []serviceclass.Rule{mustRule(t, "svc-*"), mustRule(t, "*-bot")}

	cases := []struct {
		name, before, now string
		kind              principal.Kind
		want              serviceclass.Outcome
	}{
		{"no rename", "alice", "alice", "person", "person"},
		{"a rename into the glob", "alice", "svc-a", "person", "classified"},
		{"a rename from one glob into another", "svc-a", "a-bot", "person", "classified"},
		{"a person again with a name in the glob", "svc-a", "svc-a", "person", "person"},
		{"a rename inside one glob", "svc-a", "svc-b", "person", "person"},
		{"a rename out of the glob", "svc-a", "alice", "person", "person"},
		{"the first username that the server reads", "", "svc-a", "person", "person"},
		{"no username now", "alice", "", "person", "person"},
		{"a service principal out of the glob", "svc-a", "alice", "service", "service"},
		{"a service principal into the glob", "alice", "svc-a", "service", "service"},
	}

	for _, tc := range cases {
		p := mustStored(t, storedFields(tc.kind, tc.before))

		d, err := serviceclass.ClassifySignIn(rules, p, attempt(tc.now))
		if err != nil || d.Outcome() != tc.want ||
			d.Classification().IsZero() == (tc.want == serviceclass.OutcomeClassified) ||
			(d.PassedRule() != "") != (tc.before == "" && tc.now != "") {
			t.Errorf("%s: %+v, %v; want %s", tc.name, d, err, tc.want)
		}
	}
}

// TestRuleWrites keeps the ID and the creator of a rule.
func TestRuleWrites(t *testing.T) {
	t.Parallel()

	r, err := serviceclass.CreateRule(serviceclass.RuleWrite{
		At: classifyTime(), Glob: mustGlob(t, "svc-*"), OwnerID: "prn-a", Existing: serviceclass.ExistingSkip,
	}, "admin")
	if err != nil {
		t.Fatalf("CreateRule = %v", err)
	}

	write := serviceclass.RuleWrite{
		At: classifyTime().Add(-time.Hour), Glob: mustGlob(t, "bot"), OwnerID: "",
		Existing: serviceclass.ExistingRefuse,
	}

	got, err := r.Update(write)
	if err != nil {
		t.Fatalf("Update = %v", err)
	}

	want := r.Fields()
	want.Glob, want.OwnerID, want.Existing, want.Revision = write.Glob, "", serviceclass.ExistingRefuse, 2

	if !reflect.DeepEqual(got.Fields(), want) {
		t.Fatalf("after the update = %+v, want %+v", got.Fields(), want)
	}

	later := classifyTime().Add(time.Hour)

	write.At = later.Add(time.Microsecond)
	if got, err = r.Update(write); err != nil || !got.Fields().UpdatedAt.Equal(later) {
		t.Fatalf("a later update = %+v, %v; want the time %v", got.Fields(), err, later)
	}

	for name, change := range map[string]func(w *serviceclass.RuleWrite){
		"no time": func(w *serviceclass.RuleWrite) { w.At = time.Time{} },
		"no glob": func(w *serviceclass.RuleWrite) { w.Glob = serviceclass.Glob{} },
	} {
		bad := write
		change(&bad)

		if _, err := r.Update(bad); !errors.Is(err, serviceclass.ErrRuleInvalid) {
			t.Errorf("update with %s = %v, want ErrRuleInvalid", name, err)
		}
	}
}

// TestPreview names the persons that match, and counts the persons whose
// username is not known.
func TestPreview(t *testing.T) {
	t.Parallel()

	existing := storedSet(t, "prn-b", "prn-a", "prn-b")

	for id, f := range map[string]serviceclass.Fields{
		"prn-s": storedFields(principal.KindService, "svc-y"), "prn-t": storedFields(principal.KindService, ""),
		"prn-c": storedFields(principal.KindPerson, "alice"), "prn-u": storedFields(principal.KindPerson, ""),
	} {
		f.Record.ID = id
		existing = append(existing, mustStored(t, f))
	}

	set, err := mustRule(t, "svc-*").Preview(existing)
	if err != nil || !slices.Equal(set.IDs(), []string{"prn-a", "prn-b"}) || set.Count() != 2 || set.Unknown() != 1 {
		t.Fatalf("preview = %+v, %v; want prn-a, prn-b and 1 unknown", set, err)
	}

	set.IDs()[0] = "changed"

	if set.IDs()[0] != "prn-a" {
		t.Fatal("a caller can change the set")
	}

	if _, err := (serviceclass.Rule{}).Preview(existing); !errors.Is(err, serviceclass.ErrRuleInvalid) {
		t.Errorf("the zero rule = %v, want ErrRuleInvalid", err)
	}

	zero := []serviceclass.Principal{{}}
	if _, err := mustRule(t, "svc-*").Preview(zero); !errors.Is(err, serviceclass.ErrPrincipalInvalid) {
		t.Errorf("the zero principal = %v, want ErrPrincipalInvalid", err)
	}
}

// TestDigest pins the digest, and gives another one for another rule and
// another set.
func TestDigest(t *testing.T) {
	t.Parallel()

	const want = "ad1a80549fffe3aa839042d354b7e7dff9e7607d4818a8f711106423fdc6dc0e"

	digest := func(r serviceclass.Rule, existing []serviceclass.Principal) string {
		set, err := r.Preview(existing)
		if err != nil {
			t.Fatalf("Preview = %v", err)
		}

		return set.Digest()
	}

	got := digest(mustRule(t, "svc-*"), storedSet(t, "prn-b", "prn-a"))
	if got != want || got != digest(mustRule(t, "svc-*"), storedSet(t, "prn-a", "prn-b")) {
		t.Fatalf("digest = %s, want %s in each order", got, want)
	}

	seen := map[string]bool{got: true}

	for name, d := range map[string]string{
		"another glob": digest(mustRule(t, "svc*"), storedSet(t, "prn-a", "prn-b")),
		"another set":  digest(mustRule(t, "svc-*"), storedSet(t, "prn-a")),
		"no person":    digest(mustRule(t, "svc-*"), nil),
	} {
		if seen[d] {
			t.Errorf("%s has the digest of another set", name)
		}

		seen[d] = true
	}
}

// TestCheckExisting refuses a rule that matches existing persons, unless the
// write has skip.
func TestCheckExisting(t *testing.T) {
	t.Parallel()

	skip := ruleFields(t, "svc-*")
	skip.Existing = serviceclass.ExistingSkip
	refuse := mustRule(t, "svc-*")
	two := storedSet(t, "prn-a", "prn-b")

	set, err := storedRule(t, skip).CheckExisting(two)
	if err != nil || set.Count() != 2 {
		t.Fatalf("skip = %+v, %v; want the two persons", set, err)
	}

	set, err = refuse.CheckExisting(two)

	var refused *serviceclass.RefusedError
	if !errors.Is(err, serviceclass.ErrReclassifyRefused) || !errors.As(err, &refused) || refused.Count != 2 ||
		set.Count() != 0 {
		t.Fatalf("refuse = %+v, %v; want a refusal with 2", set, err)
	}

	set, err = refuse.CheckExisting([]serviceclass.Principal{mustStored(t, storedFields(principal.KindPerson, ""))})
	if err != nil || set.Unknown() != 1 {
		t.Fatalf("no match = %+v, %v; want no refusal and 1 unknown", set, err)
	}

	if _, err = (serviceclass.Rule{}).CheckExisting(two); !errors.Is(err, serviceclass.ErrRuleInvalid) {
		t.Fatalf("the zero rule = %v, want ErrRuleInvalid", err)
	}
}

// TestParseExistingPrincipals reads the values and the default.
func TestParseExistingPrincipals(t *testing.T) {
	t.Parallel()

	for s, want := range map[string]serviceclass.ExistingPrincipals{
		"": serviceclass.ExistingRefuse, "refuse": serviceclass.ExistingRefuse, "skip": serviceclass.ExistingSkip,
	} {
		if v, err := serviceclass.ParseExistingPrincipals(s); err != nil || v != want {
			t.Errorf("%q = %q, %v; want %q", s, v, err, want)
		}
	}

	for _, s := range []string{"REFUSE", "skip ", "all", "confirm", "apply", "\x00"} {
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

	if got := serviceclass.RuleRef("scr-a"); got != "service-classification-rule:scr-a" {
		t.Fatalf("ref = %q", got)
	}
}

// TestClassifyFirstUsername decides for a person whose username the server did
// not know before.
func TestClassifyFirstUsername(t *testing.T) {
	t.Parallel()

	rule := mustRule(t, "svc-*")
	rules := []serviceclass.Rule{mustRule(t, "bot"), rule}

	cases := []struct {
		err          error
		name, now    string
		want         serviceclass.Outcome
		passed       serviceclass.RuleID
		signedInOnce bool
	}{
		{nil, "an account that never signed in", "svc-a", "classified", "", false},
		{nil, "an account that never signed in, with no match", "alice", "person", "", false},
		{serviceclass.ErrUsernameUnknown, "an account that never signed in, with no username", "", "", "", false},
		{nil, "a person who signed in before", "svc-a", "person", rule.ID(), true},
		{nil, "a person who signed in before, with no match", "alice", "person", "", true},
		{nil, "a person who signed in before, with no username", "", "person", "", true},
	}

	for _, tc := range cases {
		f := storedFields(principal.KindPerson, "")
		f.SignedIn = tc.signedInOnce

		d, err := serviceclass.ClassifySignIn(rules, mustStored(t, f), attempt(tc.now))
		if !errors.Is(err, tc.err) || d.Outcome() != tc.want || d.PassedRule() != tc.passed {
			t.Errorf("%s: %+v, %v; want %s, passed %q", tc.name, d, err, tc.want, tc.passed)
		}
	}
}

// TestPersonAgainBeforeTheFirstSession keeps an account a person when a rule
// classified it at its first sign-in and an administrator made it a person again.
func TestPersonAgainBeforeTheFirstSession(t *testing.T) {
	t.Parallel()

	f := storedFields(principal.KindPerson, "svc-a")
	f.SignedIn = false

	d, err := serviceclass.ClassifySignIn([]serviceclass.Rule{mustRule(t, "svc-*")}, mustStored(t, f), attempt("svc-a"))
	if err != nil || d.Outcome() != serviceclass.OutcomePerson {
		t.Fatalf("decision = %+v, %v; want a person", d, err)
	}
}

// TestUsernameOfASignInIsValid accepts each username that a sign-in accepts, so
// that no person loses the access because of the name.
func TestUsernameOfASignInIsValid(t *testing.T) {
	t.Parallel()

	for _, name := range []string{" alice ", "al\u00adice", "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645", "a b"} {
		if !session.IsDisplayText(name) {
			t.Fatalf("a sign-in refuses %q", name)
		}

		p := mustStored(t, storedFields(principal.KindPerson, "alice"))

		d, err := serviceclass.ClassifySignIn([]serviceclass.Rule{mustRule(t, "svc-*")}, p, attempt(name))
		if err != nil || d.Outcome() != serviceclass.OutcomePerson {
			t.Errorf("%q: %+v, %v; want a person", name, d, err)
		}
	}
}

// TestClassifyUnread decides while the server cannot read a rule.
func TestClassifyUnread(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err            error
		name, username string
		kind           principal.Kind
		want           serviceclass.Outcome
		signedIn       bool
	}{
		{serviceclass.ErrRulesUnread, "a record that never signed in", "", "person", "", false},
		{nil, "a person who signed in before", "", "person", "person", true},
		{nil, "a person again before the first session", "svc-a", "person", "person", false},
		{nil, "a service principal that never got a session", "", "service", "service", false},
	} {
		f := storedFields(tc.kind, tc.username)
		f.SignedIn = tc.signedIn

		d, err := serviceclass.ClassifyUnread(mustStored(t, f))
		if !errors.Is(err, tc.err) || d.Outcome() != tc.want {
			t.Errorf("%s: %+v, %v; want %s, %v", tc.name, d, err, tc.want, tc.err)
		}
	}

	if d, err := serviceclass.ClassifyUnread(serviceclass.Principal{}); err == nil || d.Outcome() != "" {
		t.Errorf("the zero principal: %+v, %v; want an error", d, err)
	}
}
