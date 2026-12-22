package principaltest

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// classificationStore is what the classification suites need: the port, and
// the principals, the namespaces, the audit log and the grants that they read
// and seed.
type classificationStore interface {
	NamespaceStore
	access.GrantStore
	principal.ClassificationStore
}

// classificationCase is one case of a suite.
type classificationCase struct {
	test func(t *testing.T, s classificationStore)
	name string
}

// RunExternalKey executes the conformance suite of the external accounts of a
// principal.ClassificationStore.
func RunExternalKey[S classificationStore](t *testing.T, newStore func(t *testing.T) S) {
	t.Helper()

	runCases(t, newStore, []classificationCase{
		{name: "an external principal round trips and is found by its key only", test: testExternalRoundTrip},
		{name: "one account has one principal that exists", test: testExternalKeyUnique},
		{name: "a hostile account or scope is refused and stores nothing", test: testExternalHostile},
		{name: "a rename keeps the principal", test: testExternalRename},
		{name: "a rename with no change writes no entry", test: testExternalRenameUnchanged},
		{name: "a rename acts in its own scope only", test: testExternalRenameScope},
		{name: "an owner is an enabled person of the installation", test: testExternalOwner},
	})
}

// RunClassification executes the conformance suite of the classification
// rules of a principal.ClassificationStore.
func RunClassification[S classificationStore](t *testing.T, newStore func(t *testing.T) S) {
	t.Helper()

	runCases(t, newStore, []classificationCase{
		{name: "a rule round trips in its own scope", test: testRuleRoundTrip},
		{name: "a rule with the zero value or a bad scope is refused", test: testRuleHostile},
		{name: "a new account is classified by the rules of its scope", test: testRuleNewAccount},
		{name: "a new account is classified by a claim and an LDAP group", test: testRuleKnownAccount},
		{name: "refuse stores no rule when principals match", test: testRuleRefuse},
		{name: "skip leaves the principals as they are", test: testRuleSkip},
		{name: "confirm needs the digest of the current set", test: testRuleConfirm},
		{name: "apply classifies the principals of the scope only", test: testRuleApplyScope},
		{name: "an update needs the next revision and keeps the creator", test: testRuleUpdate},
		{name: "a delete needs the revision and keeps the classifications", test: testRuleDelete},
		{name: "a scope holds a limited number of rules", test: testRuleLimit},
		{name: "the owner of a rule is an enabled person of the installation", test: testRuleOwner},
		{name: "a rename into a glob classifies and a rename out keeps it", test: testRenameClassifies},
		{name: "a removed classification stays removed inside the glob", test: testRemoveClassification},
		{name: "the removal of a classification is refused", test: testRemoveClassificationHostile},
		{name: "a rule never takes the last site administrator", test: testRuleLastSiteAdministrator},
		{name: "a rule never classifies the sponsor of an agent", test: testRulePersonRecords},
		{name: "a refused entry changes nothing", test: testRuleRefusedEntry},
		{name: "a stale fence changes nothing", test: testRuleStaleFence},
		{name: "a rule and an account at the same time leave no gap", test: testRuleRace},
	})
}

func runCases[S classificationStore](t *testing.T, newStore func(t *testing.T) S, cases []classificationCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			for _, ns := range []namespace.Name{"acme", "beta"} {
				mustCreateNamespace(t, s, ns)
			}

			tc.test(t, s)
		})
	}
}

// serverWrite returns a write of the installation.
func serverWrite() principal.ClassificationWrite {
	return principal.ClassificationWrite{Fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, Entry: entry()}
}

// writeIn returns a write in the namespace ns, or of the installation.
func writeIn(ns namespace.Name) principal.ClassificationWrite {
	if ns == "" {
		return serverWrite()
	}

	return principal.ClassificationWrite{Fence: fenceOf(ns), Entry: nsEntry(ns)}
}

func withReason(w principal.ClassificationWrite, reason string) principal.ClassificationWrite {
	w.Entry.Reason = reason

	return w
}

// account returns the account with the external ID id on a GitLab server.
func account(t *testing.T, id, username string) principal.ExternalAccount {
	t.Helper()

	key, err := principal.NewExternalKey("gitlab:gitlab.example.com", id)
	if err != nil {
		t.Fatalf("external key %q: %v", id, err)
	}

	return principal.ExternalAccount{
		Claims: nil, DirectoryGroups: nil, DirectoryUnits: nil, Username: username, Key: key,
	}
}

// scopeOf returns the scope of ns, or of the installation.
func scopeOf(t *testing.T, ns namespace.Name) principal.ClassificationScope {
	t.Helper()

	if ns == "" {
		return principal.InstallationScope()
	}

	s, err := principal.NamespaceScope(ns)
	if err != nil {
		t.Fatalf("scope of %q: %v", ns, err)
	}

	return s
}

func globOf(t *testing.T, pattern string) principal.Matcher {
	t.Helper()

	m, err := principal.GlobMatcher(pattern)
	if err != nil {
		t.Fatalf("glob %q: %v", pattern, err)
	}

	return m
}

// ruleOf returns a rule of ns with a new ID.
func ruleOf(
	t *testing.T, ns namespace.Name, m principal.Matcher, v principal.ExistingPrincipals,
) principal.ClassificationRule {
	t.Helper()

	return ruleFrom(t, principal.ClassificationRuleFields{
		CreatedAt: at(1), UpdatedAt: at(1), Matcher: m, Scope: scopeOf(t, ns), ID: principal.NewClassificationRuleID(),
		OwnerID: "", CreatedBy: "admin", Existing: v, Revision: 1,
	})
}

func ruleFrom(t *testing.T, f principal.ClassificationRuleFields) principal.ClassificationRule {
	t.Helper()

	r, err := principal.NewClassificationRule(f)
	if err != nil {
		t.Fatalf("rule: %v", err)
	}

	return r
}

// mustExternal stores a principal of ns for the account id. It is a person in
// the installation and a service principal in a namespace.
func mustExternal(
	t *testing.T, s classificationStore, ns namespace.Name, id, username string,
) principal.ExternalPrincipal {
	t.Helper()

	p, err := createExternal(t, s, ns, account(t, id, username))
	if err != nil {
		t.Fatalf("create the principal of %q: %v", username, err)
	}

	return p
}

func createExternal(
	t *testing.T, s classificationStore, ns namespace.Name, a principal.ExternalAccount,
) (principal.ExternalPrincipal, error) {
	t.Helper()

	kind := principal.KindPerson
	if ns != "" {
		kind = principal.KindService
	}

	p := newPrincipal("prn-ext-"+a.Key.ID(), "gitlab:"+a.Key.ID(), kind)
	p.Namespace = ns

	return s.CreateExternalPrincipal(t.Context(), p, a, writeIn(ns))
}

func mustRule(t *testing.T, s classificationStore, r principal.ClassificationRule) principal.ReclassifySet {
	t.Helper()

	set, err := s.CreateClassificationRule(t.Context(), r, "", writeIn(r.Scope().Namespace()))
	if err != nil {
		t.Fatalf("create the rule: %v", err)
	}

	return set
}

// auditOf returns the entries of a scope, newest first.
func auditOf(t *testing.T, s classificationStore, ns namespace.Name) []audit.Entry {
	t.Helper()

	if ns == "" {
		ns = audit.ServerScope
	}

	list, err := s.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("audit log of %q: %v", ns, err)
	}

	return list.Entries
}

// changeOf returns the new value of the change key of the newest entry.
func changeOf(t *testing.T, s classificationStore, ns namespace.Name, key string) string {
	t.Helper()

	entries := auditOf(t, s, ns)
	if len(entries) == 0 {
		t.Fatalf("the audit log of %q is empty", ns)
	}

	for _, c := range entries[0].Changes {
		if c.Key == key {
			return c.New
		}
	}

	t.Fatalf("the newest entry has no change %q: %+v", key, entries[0].Changes)

	return ""
}

// wantRefused runs call and checks that it returns want and adds no entry to
// the audit logs.
func wantRefused(t *testing.T, s classificationStore, what string, want error, call func() error) {
	t.Helper()

	server, acme := len(auditOf(t, s, "")), len(auditOf(t, s, "acme"))

	if err := call(); !errors.Is(err, want) {
		t.Fatalf("%s = %v, want %v", what, err, want)
	}

	if len(auditOf(t, s, "")) != server || len(auditOf(t, s, "acme")) != acme {
		t.Fatalf("%s: a refused write stored an audit entry", what)
	}
}

// wantKind checks the kind of the stored principal and the rule that
// classified it. An empty rule means no classification.
func wantKind(
	t *testing.T, s classificationStore, id string, kind principal.Kind, rule principal.ClassificationRuleID,
) {
	t.Helper()

	got, err := s.GetExternalPrincipal(t.Context(), id)
	if err != nil {
		t.Fatalf("get %q: %v", id, err)
	}

	if got.Principal.Kind != kind || got.Classification.RuleID() != rule {
		t.Fatalf("%q is a %q by the rule %q, want a %q by %q", id, got.Principal.Kind, got.Classification.RuleID(),
			kind, rule)
	}

	plain, err := s.GetPrincipal(t.Context(), id)
	if err != nil || plain.Kind != kind {
		t.Fatalf("GetPrincipal(%q) = %q, %v; want the kind %q", id, plain.Kind, err, kind)
	}
}

func testExternalRoundTrip(t *testing.T, s classificationStore) {
	t.Helper()

	ctx := t.Context()
	created := mustExternal(t, s, "", "42", "al\u00efce")

	if created.Principal.Kind != principal.KindPerson || created.Username != "al\u00efce" || created.OwnerID != "" ||
		!created.Classification.IsZero() || created.Key != account(t, "42", "x").Key {
		t.Fatalf("created = %+v", created)
	}

	byID, err := s.GetExternalPrincipal(ctx, created.Principal.ID)
	if err != nil || byID != created {
		t.Fatalf("by ID = %+v, %v; want %+v", byID, err, created)
	}

	byKey, err := s.GetExternalPrincipalByKey(ctx, created.Key)
	if err != nil || byKey != created {
		t.Fatalf("by key = %+v, %v; want %+v", byKey, err, created)
	}

	if got := changeOf(t, s, "", "externalId"); got != "42" {
		t.Fatalf("the entry names the external ID %q, want 42", got)
	}

	checkUnknownExternal(t, s)
}

// checkUnknownExternal checks that a principal with no account, and a key
// that no principal has, are not found.
func checkUnknownExternal(t *testing.T, s classificationStore) {
	t.Helper()

	ctx := t.Context()
	plain := newPrincipal("prn-plain", "bob", principal.KindPerson)
	mustCreatePrincipal(t, s, plain)

	if _, err := s.GetExternalPrincipal(ctx, plain.ID); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("a principal with no account = %v, want ErrNotFound", err)
	}

	for _, key := range []principal.ExternalKey{{}, account(t, "al-ce", "x").Key, account(t, "4", "x").Key} {
		if _, err := s.GetExternalPrincipalByKey(ctx, key); !errors.Is(err, principal.ErrNotFound) {
			t.Fatalf("the key %+v = %v, want ErrNotFound", key, err)
		}
	}
}

func testExternalKeyUnique(t *testing.T, s classificationStore) {
	t.Helper()

	first := mustExternal(t, s, "", "42", "alice")

	second := newPrincipal("prn-second", "second", principal.KindPerson)

	wantRefused(t, s, "a second principal of one account", principal.ErrAlreadyExists, func() error {
		_, err := s.CreateExternalPrincipal(t.Context(), second, account(t, "42", "other"), serverWrite())

		return err
	})

	if _, err := s.GetPrincipal(t.Context(), second.ID); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("the refused principal = %v, want ErrNotFound", err)
	}

	key, err := principal.NewExternalKey("ldap:corp", "42")
	if err != nil {
		t.Fatalf("key: %v", err)
	}

	other := account(t, "42", "alice")
	other.Key = key

	if _, err = s.CreateExternalPrincipal(t.Context(), second, other, serverWrite()); err != nil {
		t.Fatalf("the same ID in another source: %v", err)
	}

	if err = s.DeletePrincipal(t.Context(), first.Principal.ID, entry()); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, err = s.GetExternalPrincipalByKey(t.Context(), first.Key); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("the key of a deleted principal = %v, want ErrNotFound", err)
	}

	third := newPrincipal("prn-third", "third", principal.KindPerson)
	_, err = s.CreateExternalPrincipal(
		t.Context(), third, account(t, "42", "alice"), serverWrite(),
	)
	if err != nil {
		t.Fatalf("the account of a deleted principal: %v", err)
	}
}

func testExternalHostile(t *testing.T, s classificationStore) {
	t.Helper()

	person := newPrincipal("prn-x", "x", principal.KindPerson)
	inNamespace := nsPrincipal("prn-x", "x", "acme")
	noKey := account(t, "42", "alice")
	noKey.Key = principal.ExternalKey{}

	builtin := person
	builtin.Source = principal.SourceBuiltin

	breakGlass := person
	breakGlass.BreakGlass = true

	agent := person
	agent.Kind = principal.KindAgent

	cases := []struct {
		name string
		p    principal.Principal
		a    principal.ExternalAccount
		w    principal.ClassificationWrite
	}{
		{"no key", person, noKey, serverWrite()},
		{"no username", person, account(t, "42", ""), serverWrite()},
		{"a hidden character", person, account(t, "42", "al\u200bice"), serverWrite()},
		{"a built-in source", builtin, account(t, "42", "alice"), serverWrite()},
		{"a break-glass account", breakGlass, account(t, "42", "alice"), serverWrite()},
		{"an agent", agent, account(t, "42", "alice"), serverWrite()},
		{"a namespace with no fence", inNamespace, account(t, "42", "alice"), serverWrite()},
		{"the fence of another namespace", inNamespace, account(t, "42", "alice"), writeIn("beta")},
		{"the installation with a fence", person, account(t, "42", "alice"), writeIn("acme")},
	}

	for i := range cases {
		tc := &cases[i]

		wantRefused(t, s, tc.name, principal.ErrInvalid, func() error {
			_, err := s.CreateExternalPrincipal(t.Context(), tc.p, tc.a, tc.w)

			return err
		})
	}

	if _, err := s.GetPrincipal(t.Context(), "prn-x"); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("a refused write stored the principal: %v", err)
	}
}

// rename renames the account id in ns and keeps its display name.
func rename(
	t *testing.T, s classificationStore, ns namespace.Name, id, username string,
) (principal.ExternalPrincipal, bool, error) {
	t.Helper()

	return s.RenameExternalPrincipal(t.Context(), principal.ExternalRename{
		Key: account(t, id, username).Key, Username: username, DisplayName: "",
	}, writeIn(ns))
}

func testExternalRename(t *testing.T, s classificationStore) {
	t.Helper()

	before := mustExternal(t, s, "", "42", "alice")

	got, changed, err := s.RenameExternalPrincipal(t.Context(), principal.ExternalRename{
		Key: before.Key, Username: "alice.b", DisplayName: "Alice B",
	}, serverWrite())
	if err != nil || !changed {
		t.Fatalf("rename = %t, %v", changed, err)
	}

	if got.Principal.ID != before.Principal.ID || got.Principal.Subject != before.Principal.Subject ||
		got.Username != "alice.b" || got.Principal.DisplayName != "Alice B" || got.Key != before.Key ||
		got.Principal.Kind != principal.KindPerson {
		t.Fatalf("renamed = %+v, was %+v", got, before)
	}

	if name := changeOf(t, s, "", "externalUsername"); name != "alice.b" {
		t.Fatalf("the entry names %q", name)
	}

	wantRefused(t, s, "a rename to a hidden character", principal.ErrExternalAccountInvalid, func() error {
		_, _, err := rename(t, s, "", "42", "a\u202eb")

		return err
	})

	wantRefused(t, s, "a rename of an unknown account", principal.ErrNotFound, func() error {
		_, _, err := rename(t, s, "", "43", "bob")

		return err
	})
}

func testExternalRenameUnchanged(t *testing.T, s classificationStore) {
	t.Helper()

	before := mustExternal(t, s, "", "42", "alice")

	wantRefused(t, s, "a rename with no change", nil, func() error {
		got, changed, err := rename(t, s, "", "42", "alice")
		if changed || got != before {
			t.Fatalf("rename = %+v, %t; want the stored principal and no change", got, changed)
		}

		return err
	})
}

func testExternalRenameScope(t *testing.T, s classificationStore) {
	t.Helper()

	mustExternal(t, s, "acme", "42", "ci")
	mustExternal(t, s, "", "43", "alice")

	cases := []struct {
		ns namespace.Name
		id string
	}{{"", "42"}, {"beta", "42"}, {"acme", "43"}}

	for i := range cases {
		tc := &cases[i]

		wantRefused(t, s, "a rename in another scope", principal.ErrNotFound, func() error {
			_, _, err := rename(t, s, tc.ns, tc.id, "new")

			return err
		})
	}

	if _, changed, err := rename(t, s, "acme", "42", "ci2"); err != nil || !changed {
		t.Fatalf("a rename in its own namespace = %t, %v", changed, err)
	}
}

// owners stores one principal of each sort that cannot be an owner, and one
// person that can. It returns the ID of the person, and the other IDs by sort.
func owners(t *testing.T, s classificationStore) (string, map[string]string) {
	t.Helper()

	mustCreatePrincipal(t, s, newPrincipal("prn-owner", "owner", principal.KindPerson))
	mustCreatePrincipal(t, s, newPrincipal("prn-off", "off", principal.KindPerson))
	mustCreatePrincipal(t, s, newPrincipal("prn-gone", "gone", principal.KindPerson))
	mustCreatePrincipal(t, s, newPrincipal("prn-svc", "svc", principal.KindService))
	mustCreateNamespacePrincipal(t, s, nsPrincipal("prn-ns", "ns-svc", "acme"))

	if err := s.DisablePrincipal(t.Context(), "prn-off", entry()); err != nil {
		t.Fatalf("disable: %v", err)
	}

	if err := s.DeletePrincipal(t.Context(), "prn-gone", entry()); err != nil {
		t.Fatalf("delete: %v", err)
	}

	return "prn-owner", map[string]string{
		"unknown":   "prn-none",
		"disabled":  "prn-off",
		"deleted":   "prn-gone",
		"service":   "prn-svc",
		"namespace": "prn-ns",
	}
}

func testExternalOwner(t *testing.T, s classificationStore) {
	t.Helper()

	ctx := t.Context()
	good, bad := owners(t, s)
	p := mustExternal(t, s, "", "42", "alice")
	id := p.Principal.ID

	for name, owner := range bad {
		wantRefused(t, s, "an owner that is "+name, principal.ErrOwnerInvalid, func() error {
			return s.SetExternalPrincipalOwner(ctx, id, owner, serverWrite())
		})
	}

	if err := s.SetExternalPrincipalOwner(ctx, id, good, serverWrite()); err != nil {
		t.Fatalf("set the owner: %v", err)
	}

	if got, err := s.GetExternalPrincipal(ctx, id); err != nil || got.OwnerID != good {
		t.Fatalf("owner = %q, %v; want %q", got.OwnerID, err, good)
	}

	wantRefused(t, s, "the owner of a principal with no account", principal.ErrNotFound, func() error {
		return s.SetExternalPrincipalOwner(ctx, good, good, serverWrite())
	})
	wantRefused(t, s, "the owner in another scope", principal.ErrNotFound, func() error {
		return s.SetExternalPrincipalOwner(ctx, id, good, writeIn("acme"))
	})

	if err := s.SetExternalPrincipalOwner(ctx, id, "", serverWrite()); err != nil {
		t.Fatalf("remove the owner: %v", err)
	}

	if got, err := s.GetExternalPrincipal(ctx, id); err != nil || got.OwnerID != "" {
		t.Fatalf("owner after the removal = %q, %v", got.OwnerID, err)
	}
}

func testRuleRoundTrip(t *testing.T, s classificationStore) {
	t.Helper()

	claim, err := principal.ClaimMatcher("user_type", []string{"bot", "a,b\"c"})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	group, err := principal.LDAPMatcher(principal.MatcherLDAPGroup, "1f0c2c1e-0000-4000-8000-00000000000a")
	if err != nil {
		t.Fatalf("LDAP group: %v", err)
	}

	unit, err := principal.LDAPMatcher(principal.MatcherLDAPUnit, "1f0c2c1e-0000-4000-8000-00000000000b")
	if err != nil {
		t.Fatalf("LDAP OU: %v", err)
	}

	matchers := []principal.Matcher{globOf(t, "svc-*"), claim, group, unit}
	checkRulesOf(t, s, "", matchers)
	checkRulesOf(t, s, "acme", matchers)

	if got, err := s.ListClassificationRules(t.Context(), scopeOf(t, "beta")); err != nil || len(got) != 0 {
		t.Fatalf("rules of beta = %+v, %v; want none", got, err)
	}
}

// checkRulesOf stores one rule of ns for each matcher, the newest first, and
// checks that the list is in creation order and that only ns has the rules.
func checkRulesOf(t *testing.T, s classificationStore, ns namespace.Name, matchers []principal.Matcher) {
	t.Helper()

	var want []principal.ClassificationRule

	for i, m := range matchers {
		f := ruleOf(t, ns, m, principal.ExistingSkip).Fields()
		f.CreatedAt, f.UpdatedAt = at(9-i), at(9-i)
		r := ruleFrom(t, f)
		mustRule(t, s, r)

		want = slices.Insert(want, 0, r)

		got, err := s.GetClassificationRule(t.Context(), scopeOf(t, ns), r.ID())
		if err != nil || !sameRule(got, r) {
			t.Fatalf("rule = %+v, %v; want %+v", got, err, r)
		}

		_, err = s.GetClassificationRule(t.Context(), scopeOf(t, "beta"), r.ID())
		if !errors.Is(err, principal.ErrNotFound) {
			t.Fatalf("the rule of %q in the scope of beta = %v, want ErrNotFound", ns, err)
		}
	}

	got, err := s.ListClassificationRules(t.Context(), scopeOf(t, ns))
	if err != nil || !slices.EqualFunc(got, want, sameRule) {
		t.Fatalf("rules of %q = %+v, %v; want %+v", ns, got, err, want)
	}
}

// sameRule compares two rules by their stored values.
func sameRule(a, b principal.ClassificationRule) bool {
	return fmt.Sprintf("%+v", a.Fields()) == fmt.Sprintf("%+v", b.Fields())
}

func testRuleHostile(t *testing.T, s classificationStore) {
	t.Helper()

	ctx := t.Context()

	var zero principal.ClassificationRule

	acme := ruleOf(t, "acme", globOf(t, "svc-*"), principal.ExistingApply)

	cases := []struct {
		name string
		r    principal.ClassificationRule
		w    principal.ClassificationWrite
	}{
		{"the zero rule", zero, serverWrite()},
		{"a rule of a namespace as the installation", acme, serverWrite()},
		{"a rule of a namespace in another one", acme, writeIn("beta")},
		{
			"a rule of the installation in a namespace",
			ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingApply), writeIn("acme"),
		},
	}

	for i := range cases {
		tc := &cases[i]

		wantRefused(t, s, "create "+tc.name, principal.ErrClassificationInvalid, func() error {
			_, err := s.CreateClassificationRule(ctx, tc.r, "", tc.w)

			return err
		})
		wantRefused(t, s, "update "+tc.name, principal.ErrClassificationInvalid, func() error {
			_, err := s.UpdateClassificationRule(ctx, tc.r, "", tc.w)

			return err
		})
	}

	_, err := s.ListClassificationRules(
		ctx, principal.ClassificationScope{},
	)
	if !errors.Is(err, principal.ErrRuleScopeMissing) {
		t.Fatalf("list with no scope = %v, want ErrRuleScopeMissing", err)
	}

	if _, err := s.PreviewClassificationRule(ctx, zero); !errors.Is(err, principal.ErrRuleScopeMissing) {
		t.Fatalf("preview of the zero rule = %v, want ErrRuleScopeMissing", err)
	}

	mustRule(t, s, acme)
	wantRefused(t, s, "a rule ID twice", principal.ErrAlreadyExists, func() error {
		_, err := s.CreateClassificationRule(ctx, acme, "", writeIn("acme"))

		return err
	})
}

func testRuleNewAccount(t *testing.T, s classificationStore) {
	t.Helper()

	global := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingRefuse)
	acme := ruleOf(t, "acme", globOf(t, "ci-*"), principal.ExistingRefuse)

	mustRule(t, s, global)
	mustRule(t, s, acme)

	cases := []struct {
		ns       namespace.Name
		username string
		kind     principal.Kind
		rule     principal.ClassificationRuleID
	}{
		{"", "svc-a", principal.KindService, global.ID()},
		{"", "alice", principal.KindPerson, ""},
		{"", "ci-a", principal.KindPerson, ""},
		{"acme", "svc-b", principal.KindService, global.ID()},
		{"acme", "ci-b", principal.KindService, acme.ID()},
		{"beta", "ci-c", principal.KindService, ""},
	}

	for i := range cases {
		tc := &cases[i]

		p := mustExternal(t, s, tc.ns, strconv.Itoa(i+1), tc.username)
		wantKind(t, s, p.Principal.ID, tc.kind, tc.rule)

		if tc.rule == "" {
			continue
		}

		if got := changeOf(t, s, tc.ns, "classificationRule"); got != string(tc.rule) {
			t.Fatalf("the entry of %q names the rule %q, want %q", tc.username, got, tc.rule)
		}

		if p.Classification.By() != "admin" || !p.Classification.At().Equal(at(9)) {
			t.Fatalf("classification = %+v, want the subject and the time of the entry", p.Classification)
		}
	}
}

func testRuleKnownAccount(t *testing.T, s classificationStore) {
	t.Helper()

	claim, err := principal.ClaimMatcher("user_type", []string{"bot"})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	const groupID = "1f0c2c1e-0000-4000-8000-00000000000a"

	group, err := principal.LDAPMatcher(principal.MatcherLDAPGroup, groupID)
	if err != nil {
		t.Fatalf("LDAP group: %v", err)
	}

	byClaim := ruleOf(t, "", claim, principal.ExistingRefuse)
	byGroup := ruleOf(t, "", group, principal.ExistingRefuse)

	mustRule(t, s, byClaim)
	mustRule(t, s, byGroup)

	bot := account(t, "1", "one")
	bot.Claims = map[string]string{"user_type": "bot"}

	member := account(t, "2", "two")
	member.DirectoryGroups = []string{groupID}

	cases := []struct {
		a    principal.ExternalAccount
		kind principal.Kind
		rule principal.ClassificationRuleID
	}{
		{bot, principal.KindService, byClaim.ID()},
		{member, principal.KindService, byGroup.ID()},
		{account(t, "3", "three"), principal.KindPerson, ""},
	}

	for i := range cases {
		tc := &cases[i]

		p, createErr := createExternal(t, s, "", tc.a)
		if createErr != nil {
			t.Fatalf("create: %v", createErr)
		}

		wantKind(t, s, p.Principal.ID, tc.kind, tc.rule)
	}
}

func testRuleRefuse(t *testing.T, s classificationStore) {
	t.Helper()

	p := mustExternal(t, s, "", "1", "svc-a")
	r := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingRefuse)

	wantRefused(t, s, "refuse", principal.ErrReclassifyRefused, func() error {
		_, err := s.CreateClassificationRule(t.Context(), r, "", serverWrite())

		var typed *principal.ReclassifyError
		if !errors.As(err, &typed) || typed.Count != 1 {
			t.Fatalf("the refusal %v does not count 1 principal", err)
		}

		return err
	})

	wantKind(t, s, p.Principal.ID, principal.KindPerson, "")

	_, err := s.GetClassificationRule(
		t.Context(), scopeOf(t, ""), r.ID(),
	)
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("the refused rule = %v, want ErrNotFound", err)
	}
}

func testRuleSkip(t *testing.T, s classificationStore) {
	t.Helper()

	p := mustExternal(t, s, "", "1", "svc-a")

	if set := mustRule(t, s, ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingSkip)); set.Count() != 1 {
		t.Fatalf("the matched set holds %d principals, want 1", set.Count())
	}

	wantKind(t, s, p.Principal.ID, principal.KindPerson, "")

	for key, want := range map[string]string{
		"existingPrincipals": "skip", "matchedCount": "1", "classifiedCount": "0", "classifiedPrincipals": "",
	} {
		if got := changeOf(t, s, "", key); got != want {
			t.Fatalf("the entry says %s = %q, want %q", key, got, want)
		}
	}
}

func testRuleConfirm(t *testing.T, s classificationStore) {
	t.Helper()

	ctx := t.Context()
	first := mustExternal(t, s, "", "1", "svc-a")
	r := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingConfirm)
	before := len(auditOf(t, s, ""))

	seen, err := s.PreviewClassificationRule(ctx, r)
	if err != nil || !slices.Equal(seen.IDs(), []string{first.Principal.ID}) {
		t.Fatalf("preview = %v, %v; want the one principal", seen.IDs(), err)
	}

	if len(auditOf(t, s, "")) != before {
		t.Fatal("a preview stored an audit entry")
	}

	wantKind(t, s, first.Principal.ID, principal.KindPerson, "")

	second := mustExternal(t, s, "", "2", "svc-b")

	for _, digest := range []string{seen.Digest(), "", "x"} {
		wantRefused(t, s, "confirm with an old digest", principal.ErrReclassifyStale, func() error {
			_, createErr := s.CreateClassificationRule(ctx, r, digest, serverWrite())

			return createErr
		})
	}

	seen, err = s.PreviewClassificationRule(ctx, r)
	if err != nil {
		t.Fatalf("second preview: %v", err)
	}

	set, err := s.CreateClassificationRule(ctx, r, seen.Digest(), serverWrite())
	if err != nil || set.Digest() != seen.Digest() {
		t.Fatalf("confirm = %v, %v", set.IDs(), err)
	}

	wantKind(t, s, first.Principal.ID, principal.KindService, r.ID())
	wantKind(t, s, second.Principal.ID, principal.KindService, r.ID())

	want := first.Principal.ID + "\n" + second.Principal.ID
	if got := changeOf(t, s, "", "classifiedPrincipals"); got != want {
		t.Fatalf("the entry lists %q, want %q", got, want)
	}
}

func testRuleApplyScope(t *testing.T, s classificationStore) {
	t.Helper()

	person := mustExternal(t, s, "", "1", "svc-a")
	disabled := mustExternal(t, s, "", "2", "svc-b")
	deleted := mustExternal(t, s, "", "3", "svc-c")
	other := mustExternal(t, s, "", "4", "alice")
	inAcme := mustExternal(t, s, "acme", "5", "svc-d")
	inBeta := mustExternal(t, s, "beta", "6", "svc-e")

	if err := s.DisablePrincipal(t.Context(), disabled.Principal.ID, entry()); err != nil {
		t.Fatalf("disable: %v", err)
	}

	if err := s.DeletePrincipal(t.Context(), deleted.Principal.ID, entry()); err != nil {
		t.Fatalf("delete: %v", err)
	}

	global := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingApply)

	set := mustRule(t, s, global)
	if !slices.Equal(set.IDs(), []string{person.Principal.ID, disabled.Principal.ID}) {
		t.Fatalf("the rule of the installation matched %v", set.IDs())
	}

	wantKind(t, s, person.Principal.ID, principal.KindService, global.ID())
	wantKind(t, s, disabled.Principal.ID, principal.KindService, global.ID())
	wantKind(t, s, other.Principal.ID, principal.KindPerson, "")
	wantKind(t, s, inAcme.Principal.ID, principal.KindService, "")

	acme := ruleOf(t, "acme", globOf(t, "svc-*"), principal.ExistingApply)

	if set = mustRule(t, s, acme); !slices.Equal(set.IDs(), []string{inAcme.Principal.ID}) {
		t.Fatalf("the rule of acme matched %v", set.IDs())
	}

	wantKind(t, s, inAcme.Principal.ID, principal.KindService, acme.ID())
	wantKind(t, s, inBeta.Principal.ID, principal.KindService, "")

	// A classified principal keeps its first rule.
	if set = mustRule(t, s, ruleOf(t, "", globOf(t, "svc*"), principal.ExistingApply)); set.Count() != 0 {
		t.Fatalf("a second rule matched %v, want none", set.IDs())
	}

	wantKind(t, s, person.Principal.ID, principal.KindService, global.ID())
}

func testRuleUpdate(t *testing.T, s classificationStore) {
	t.Helper()

	ctx := t.Context()
	p := mustExternal(t, s, "", "1", "bot-a")
	r := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingRefuse)
	mustRule(t, s, r)

	next := func(revision int64, v principal.ExistingPrincipals) principal.ClassificationRule {
		f := r.Fields()
		f.Matcher, f.Existing, f.Revision = globOf(t, "bot-*"), v, revision
		f.CreatedBy, f.CreatedAt, f.UpdatedAt = "mallory", at(3), at(4)

		return ruleFrom(t, f)
	}

	for _, revision := range []int64{1, 3} {
		wantRefused(t, s, "an update with another revision", principal.ErrRuleStale, func() error {
			_, err := s.UpdateClassificationRule(ctx, next(revision, principal.ExistingApply), "", serverWrite())

			return err
		})
	}

	wantRefused(t, s, "an update that would classify", principal.ErrReclassifyRefused, func() error {
		_, err := s.UpdateClassificationRule(ctx, next(2, principal.ExistingRefuse), "", serverWrite())

		return err
	})
	wantRefused(t, s, "an update of an unknown rule", principal.ErrNotFound, func() error {
		_, err := s.UpdateClassificationRule(
			ctx, ruleOf(t, "", globOf(t, "x*"), principal.ExistingSkip), "", serverWrite(),
		)

		return err
	})

	_, err := s.UpdateClassificationRule(
		ctx,
		next(2, principal.ExistingApply),
		"",
		serverWrite(),
	)
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	wantKind(t, s, p.Principal.ID, principal.KindService, r.ID())

	got, err := s.GetClassificationRule(ctx, scopeOf(t, ""), r.ID())
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	f := got.Fields()
	if f.CreatedBy != "admin" || !f.CreatedAt.Equal(at(1)) || !f.UpdatedAt.Equal(at(4)) || f.Revision != 2 ||
		f.Matcher.Text() != "bot-*" || f.Existing != principal.ExistingApply {
		t.Fatalf("updated rule = %+v", f)
	}
}

func testRuleDelete(t *testing.T, s classificationStore) {
	t.Helper()

	ctx := t.Context()
	r := ruleOf(t, "acme", globOf(t, "svc-*"), principal.ExistingRefuse)
	mustRule(t, s, r)

	p := mustExternal(t, s, "acme", "1", "svc-a")

	wantRefused(t, s, "a delete with another revision", principal.ErrRuleStale, func() error {
		return s.DeleteClassificationRule(ctx, scopeOf(t, "acme"), r.ID(), 2, writeIn("acme"))
	})

	for _, ns := range []namespace.Name{"", "beta"} {
		wantRefused(t, s, "a delete in another scope", principal.ErrNotFound, func() error {
			return s.DeleteClassificationRule(ctx, scopeOf(t, ns), r.ID(), 1, writeIn(ns))
		})
	}

	wantRefused(t, s, "a delete with the fence of another scope", principal.ErrInvalid, func() error {
		return s.DeleteClassificationRule(ctx, scopeOf(t, "acme"), r.ID(), 1, writeIn("beta"))
	})

	if err := s.DeleteClassificationRule(ctx, scopeOf(t, "acme"), r.ID(), 1, writeIn("acme")); err != nil {
		t.Fatalf("delete: %v", err)
	}

	wantKind(t, s, p.Principal.ID, principal.KindService, r.ID())

	next := mustExternal(t, s, "acme", "2", "svc-b")
	wantKind(t, s, next.Principal.ID, principal.KindService, "")
}

func testRuleLimit(t *testing.T, s classificationStore) {
	t.Helper()

	for i := range principal.MaxClassificationRules {
		mustRule(t, s, ruleOf(t, "acme", globOf(t, "a"+strconv.Itoa(i)), principal.ExistingSkip))
	}

	wantRefused(t, s, "one rule more than the limit", principal.ErrRuleLimit, func() error {
		_, err := s.CreateClassificationRule(
			t.Context(), ruleOf(t, "acme", globOf(t, "more"), principal.ExistingSkip), "", writeIn("acme"),
		)

		return err
	})

	mustRule(t, s, ruleOf(t, "beta", globOf(t, "more"), principal.ExistingSkip))
}

func testRuleOwner(t *testing.T, s classificationStore) {
	t.Helper()

	good, bad := owners(t, s)

	withOwner := func(owner string) principal.ClassificationRule {
		f := ruleOf(t, "acme", globOf(t, "svc-*"), principal.ExistingSkip).Fields()
		f.OwnerID = owner

		return ruleFrom(t, f)
	}

	for name, owner := range bad {
		wantRefused(t, s, "an owner that is "+name, principal.ErrOwnerInvalid, func() error {
			_, err := s.CreateClassificationRule(t.Context(), withOwner(owner), "", writeIn("acme"))

			return err
		})
	}

	r := withOwner(good)
	mustRule(t, s, r)

	f := r.Fields()
	f.OwnerID, f.Revision = bad["disabled"], 2

	wantRefused(t, s, "an update to a disabled owner", principal.ErrOwnerInvalid, func() error {
		_, err := s.UpdateClassificationRule(t.Context(), ruleFrom(t, f), "", writeIn("acme"))

		return err
	})
}

func testRenameClassifies(t *testing.T, s classificationStore) {
	t.Helper()

	r := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingRefuse)
	mustRule(t, s, r)

	p := mustExternal(t, s, "", "1", "alice")
	id := p.Principal.ID

	wantKind(t, s, id, principal.KindPerson, "")

	if _, _, err := rename(t, s, "", "1", "svc-alice"); err != nil {
		t.Fatalf("rename into the glob: %v", err)
	}

	wantKind(t, s, id, principal.KindService, r.ID())

	if got := changeOf(t, s, "", "classificationRule"); got != string(r.ID()) {
		t.Fatalf("the entry names the rule %q", got)
	}

	if _, _, err := rename(t, s, "", "1", "alice"); err != nil {
		t.Fatalf("rename out of the glob: %v", err)
	}

	wantKind(t, s, id, principal.KindService, r.ID())
}

func testRemoveClassification(t *testing.T, s classificationStore) {
	t.Helper()

	r := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingRefuse)
	mustRule(t, s, r)

	id := mustExternal(t, s, "", "1", "svc-a").Principal.ID

	if err := s.RemoveClassification(t.Context(), id, withReason(serverWrite(), "a person")); err != nil {
		t.Fatalf("remove: %v", err)
	}

	wantKind(t, s, id, principal.KindPerson, "")

	if got := changeOf(t, s, "", "kind"); got != string(principal.KindPerson) {
		t.Fatalf("the entry says kind = %q", got)
	}

	if _, _, err := rename(t, s, "", "1", "svc-b"); err != nil {
		t.Fatalf("rename: %v", err)
	}

	wantKind(t, s, id, principal.KindPerson, "")
}

func testRemoveClassificationHostile(t *testing.T, s classificationStore) {
	t.Helper()

	mustRule(t, s, ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingRefuse))

	bot := mustExternal(t, s, "", "1", "svc-a").Principal.ID
	person := mustExternal(t, s, "", "2", "alice").Principal.ID
	inAcme := mustExternal(t, s, "acme", "3", "svc-b").Principal.ID

	reason := withReason(serverWrite(), "a person")

	cases := []struct {
		name string
		id   string
		w    principal.ClassificationWrite
		want error
	}{
		{"no reason", bot, serverWrite(), principal.ErrClassificationInvalid},
		{"a reason of spaces", bot, withReason(serverWrite(), "  "), principal.ErrClassificationInvalid},
		{"no classification", person, reason, principal.ErrNotClassified},
		{"a principal of a namespace", inAcme, reason, principal.ErrNotFound},
		{"an unknown principal", "prn-none", reason, principal.ErrNotFound},
		{"the fence of a namespace", bot, withReason(writeIn("acme"), "a person"), principal.ErrInvalid},
	}

	for i := range cases {
		tc := &cases[i]

		wantRefused(t, s, tc.name, tc.want, func() error {
			return s.RemoveClassification(t.Context(), tc.id, tc.w)
		})
	}
}

func testRuleLastSiteAdministrator(t *testing.T, s classificationStore) {
	t.Helper()

	id := mustExternal(t, s, "", "1", "svc-root").Principal.ID

	e := entry()
	e.Object = identity.ServerObject().String()

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at(3), Condition: nil, Object: identity.ServerObject(), ID: "grt-root",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}
	if err := s.CreateGrant(t.Context(), grant, installationFence(), e, nil); err != nil {
		t.Fatalf("grant: %v", err)
	}

	wantRefused(t, s, "a rule on the last administrator", access.ErrLastSiteAdministrator, func() error {
		_, err := s.CreateClassificationRule(
			t.Context(), ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingApply), "", serverWrite(),
		)

		return err
	})

	wantKind(t, s, id, principal.KindPerson, "")
}

func testRulePersonRecords(t *testing.T, s classificationStore) {
	t.Helper()

	id := mustExternal(t, s, "", "1", "alice").Principal.ID
	agent := newPrincipal("prn-agent", "dusty", principal.KindAgent)

	err := s.CreateAgentRecord(t.Context(), agent, []principal.AgentSponsor{{
		PrincipalID: agent.ID, SponsorID: id, AddedBy: id, AddedAt: at(2),
	}}, principal.AgentRecord{PrincipalID: agent.ID, FallbackGroupID: "", CreatorID: id, CreatedAt: at(2)}, entry())
	if err != nil {
		t.Fatalf("agent record: %v", err)
	}

	wantRefused(t, s, "a rule on a sponsor", principal.ErrPersonRecords, func() error {
		_, createErr := s.CreateClassificationRule(
			t.Context(), ruleOf(t, "", globOf(t, "alice"), principal.ExistingApply), "", serverWrite(),
		)

		return createErr
	})

	mustRule(t, s, ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingApply))
	wantRefused(t, s, "a rename of a sponsor into a glob", principal.ErrPersonRecords, func() error {
		_, _, renameErr := rename(t, s, "", "1", "svc-alice")

		return renameErr
	})

	wantKind(t, s, id, principal.KindPerson, "")
}

func testRuleRefusedEntry(t *testing.T, s classificationStore) {
	t.Helper()

	id := mustExternal(t, s, "", "1", "svc-a").Principal.ID
	r := ruleOf(t, "", globOf(t, "svc-*"), principal.ExistingApply)

	bad := serverWrite()
	bad.Entry = refused()

	wantRefused(t, s, "a rule with a bad entry", audit.ErrInvalidEntry, func() error {
		_, err := s.CreateClassificationRule(t.Context(), r, "", bad)

		return err
	})
	wantRefused(t, s, "an account with a bad entry", audit.ErrInvalidEntry, func() error {
		_, err := s.CreateExternalPrincipal(
			t.Context(), newPrincipal("prn-x", "x", principal.KindPerson), account(t, "2", "x"), bad,
		)

		return err
	})

	wantKind(t, s, id, principal.KindPerson, "")

	if _, err := s.GetPrincipal(t.Context(), "prn-x"); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("a refused write stored the principal: %v", err)
	}
}

func testRuleStaleFence(t *testing.T, s classificationStore) {
	t.Helper()

	stale := writeIn("acme")
	stale.Fence.FailoverVersion = 0

	r := ruleOf(t, "acme", globOf(t, "svc-*"), principal.ExistingApply)

	wantRefused(t, s, "a rule with a stale fence", namespace.ErrFenced, func() error {
		_, err := s.CreateClassificationRule(t.Context(), r, "", stale)

		return err
	})
	wantRefused(t, s, "an account with a stale fence", namespace.ErrFenced, func() error {
		_, err := s.CreateExternalPrincipal(
			t.Context(), nsPrincipal("prn-x", "x", "acme"), account(t, "1", "svc-a"), stale,
		)

		return err
	})
}

// testRuleRace writes a rule with the value refuse and an account that the
// rule matches at the same time. When both commit, the account read the rule
// and is classified. A person that no rule classified beside a stored rule is
// a gap.
func testRuleRace(t *testing.T, s classificationStore) {
	t.Helper()

	const rounds = 8

	for i := range rounds {
		id := strconv.Itoa(i + 1)
		name := "race" + strings.Repeat("x", i)
		r := ruleOf(t, "", globOf(t, name), principal.ExistingRefuse)
		a := account(t, id, name)
		p := newPrincipal("prn-ext-"+id, "gitlab:"+id, principal.KindPerson)

		var (
			wg                 sync.WaitGroup
			ruleErr, createErr error
		)

		wg.Go(func() { _, ruleErr = s.CreateClassificationRule(t.Context(), r, "", serverWrite()) })
		wg.Go(func() { _, createErr = s.CreateExternalPrincipal(t.Context(), p, a, serverWrite()) })
		wg.Wait()

		if createErr != nil {
			t.Fatalf("round %d: create: %v", i, createErr)
		}

		switch {
		case ruleErr == nil:
			wantKind(t, s, p.ID, principal.KindService, r.ID())
		case errors.Is(ruleErr, principal.ErrReclassifyRefused):
			wantKind(t, s, p.ID, principal.KindPerson, "")
		default:
			t.Fatalf("round %d: rule: %v", i, ruleErr)
		}
	}
}
