// Package serviceclasstest holds the conformance suite of serviceclass.Store.
// Each adapter runs it.
package serviceclasstest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Records is every other port of the store that the cases use.
type Records interface {
	principal.Store
	access.GrantStore
	mfa.PasskeyStore
	accesstoken.TokenStore
	accesstoken.OwnerReader
	audit.Store
}

// Harness is what the suite needs: a fresh store, and functions that run one
// statement that both SQL dialects take. The cases seed records that other
// versions, a restore or a sign-in make.
type Harness struct {
	Store serviceclass.Store
	// Records writes the principals, the grants, the passkeys and the tokens, and reads the
	// audit log.
	Records Records
	// SetFacts gives the store the values of the configuration.
	SetFacts func(facts signinpath.Facts)
	// ExecForTest runs one statement.
	ExecForTest func(t *testing.T, statement string)
	// CountForTest returns the number that one query gives.
	CountForTest func(t *testing.T, query string) int64
}

// Factory returns the harness of a fresh store for one subtest.
type Factory func(t *testing.T) Harness

// suiteCase is one case of the suite.
type suiteCase struct {
	run  func(t *testing.T, h Harness)
	name string
}

func runCases(t *testing.T, newHarness Factory, cases []suiteCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, newHarness(t))
		})
	}
}

const (
	// personID is the person of the cases, with the subject personSubject.
	personID      = "prn-person"
	personSubject = "corp:person"
	// adminID is the actor of the writes.
	adminID = "prn-admin"
	// adminName is the subject of the actor in the entries.
	adminName = "admin"
	// serviceID and noID name a service principal of the API and no principal.
	serviceID = "prn-service"
	noID      = "prn-none"

	// corpID is the identity provider of the accounts.
	corpID = "corp"
	// sourceIP and userAgent are the values of the entries and the sessions.
	sourceIP  = "192.0.2.1"
	userAgent = "serviceclasstest"

	// The globs and the usernames of the cases. svcGlob matches svcName.
	svcGlob = "svc-*"
	botGlob = "bot-*"
	svcName = "svc-a"
	alice   = "alice"

	// The keys of the changes of an entry that several cases check.
	keyGlob     = "glob"
	keyOwner    = "owner"
	keyKind     = "kind"
	keyRule     = "classificationRule"
	keyUsername = "externalUsername"
)

// changePerson and changeService are the values of a change of the kind.
const (
	changePerson  = string(principal.KindPerson)
	changeService = string(principal.KindService)
)

// The errors of the functions that the cases give to the store.
var (
	errDecide = errors.New("no decision")
	errDenied = errors.New("the reach is larger")
)

// suiteTime is the time of each write of the suite.
func suiteTime() time.Time {
	return time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC)
}

// entry returns a valid audit entry with a wrong object. The store must set the
// object.
func entry() audit.Entry {
	return entryFor("principal:nobody")
}

func entryFor(object string) audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject, e.Object = suiteTime(), audit.ServerScope, adminName, object
	e.Action, e.SourceIP, e.UserAgent = "server:manage-principals", sourceIP, userAgent
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return e
}

func attempt(username string) serviceclass.Attempt {
	return serviceclass.Attempt{At: suiteTime(), By: "system:sign-in", Username: username}
}

func person(id, subject string) principal.Principal {
	return principal.Principal{
		CreatedAt: suiteTime(), UpdatedAt: suiteTime(), DisabledAt: time.Time{}, ID: id, Subject: subject,
		DisplayName: id, Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}
}

// addPrincipal stores p with no external values.
func addPrincipal(t *testing.T, h Harness, p principal.Principal) {
	t.Helper()

	err := h.Records.CreatePrincipal(t.Context(), p, entryFor(principal.Ref(p.ID)))
	if err != nil {
		t.Fatalf("create the principal %q: %v", p.ID, err)
	}
}

// addAccount stores the person id of an account with the username through a
// first sign-in, and marks the sign-in.
func addAccount(t *testing.T, h Harness, id, subject, username string) serviceclass.Principal {
	t.Helper()

	r, err := h.Store.CreateOnSignIn(
		t.Context(), person(id, subject), attempt(username), serviceclass.DecideSignIn, entry(),
	)
	if err != nil {
		t.Fatalf("first sign-in of %q: %v", id, err)
	}

	markSignedIn(t, h, id)

	return r.Principal
}

func markSignedIn(t *testing.T, h Harness, id string) {
	t.Helper()
	h.ExecForTest(t, `UPDATE principals SET last_sign_in_at_ms = 5 WHERE id = '`+id+`'`)
}

// addAdministrator gives the person id the role site-administrator.
func addAdministrator(t *testing.T, h Harness, id string) {
	t.Helper()
	addGrant(t, h, id, access.RoleSiteAdministrator)
}

func addGrant(t *testing.T, h Harness, id, role string) {
	t.Helper()

	grantID := "grt-" + id + "-" + role
	g := access.Grant{
		ExpiresAt: nil, CreatedAt: suiteTime(), Condition: nil, Object: identity.ServerObject(), ID: grantID,
		Role: role, CreatedBy: "admin", Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	err := h.Records.CreateGrant(t.Context(), g, fence, entryFor("grant:"+grantID), nil)
	if err != nil {
		t.Fatalf("give %q the role %q: %v", id, role, err)
	}
}

func globOf(t *testing.T, text string) serviceclass.Glob {
	t.Helper()

	g, err := serviceclass.NewGlob(text)
	if err != nil {
		t.Fatalf("glob %q: %v", text, err)
	}

	return g
}

// ruleWrite returns the write of a rule at the minute after the time of the
// suite.
func ruleWrite(
	t *testing.T, glob, owner string, existing serviceclass.ExistingPrincipals, minute int,
) serviceclass.RuleWrite {
	t.Helper()

	return serviceclass.RuleWrite{
		At: suiteTime().Add(time.Duration(minute) * time.Minute), Glob: globOf(t, glob), OwnerID: owner,
		Existing: existing,
	}
}

func newRule(t *testing.T, w serviceclass.RuleWrite) serviceclass.Rule {
	t.Helper()

	r, err := serviceclass.CreateRule(w, "ana")
	if err != nil {
		t.Fatalf("make the rule: %v", err)
	}

	return r
}

// addRule stores a rule that leaves the existing persons.
func addRule(t *testing.T, h Harness, glob string) serviceclass.Rule {
	t.Helper()

	r := newRule(t, ruleWrite(t, glob, "", serviceclass.ExistingSkip, 0))
	if _, err := h.Store.CreateClassificationRule(t.Context(), r, entry()); err != nil {
		t.Fatalf("create the rule %q: %v", glob, err)
	}

	return r
}

// breakRules makes each stored rule one that the server cannot read.
func breakRules(t *testing.T, h Harness) {
	t.Helper()
	h.ExecForTest(t, `UPDATE service_classification_rules SET glob = '*'`)
}

func signIn(t *testing.T, h Harness, subject, username string) serviceclass.SignInResult {
	t.Helper()

	r, err := h.Store.ClassifyOnSignIn(t.Context(), subject, attempt(username), serviceclass.DecideSignIn, entry())
	if err != nil {
		t.Fatalf("sign-in of %q as %q: %v", subject, username, err)
	}

	return r
}

func reason(t *testing.T) serviceclass.Reason {
	t.Helper()

	r, err := serviceclass.NewReason("the account belongs to a person")
	if err != nil {
		t.Fatalf("reason: %v", err)
	}

	return r
}

// getExternal returns the values of the principal id.
func getExternal(t *testing.T, h Harness, id string) serviceclass.Fields {
	t.Helper()

	p, err := h.Store.GetExternalPrincipal(t.Context(), id)
	if err != nil {
		t.Fatalf("get %q: %v", id, err)
	}

	return p.Fields()
}

func wantKind(t *testing.T, h Harness, id string, want principal.Kind) {
	t.Helper()

	p, err := h.Records.GetPrincipal(t.Context(), id)
	if err != nil || p.Kind != want {
		t.Errorf("kind of %q = %q, %v; want %q", id, p.Kind, err, want)
	}
}

func wantError(t *testing.T, step string, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("%s = %v, want %v", step, err, want)
	}
}

func wantCount(t *testing.T, h Harness, name, query string, want int64) {
	t.Helper()

	if n := h.CountForTest(t, query); n != want {
		t.Errorf("%s = %d, want %d", name, n, want)
	}
}

// entries returns the number of the entries of the installation.
func entries(t *testing.T, h Harness) int64 {
	t.Helper()

	return h.CountForTest(t, `SELECT COUNT(*) FROM audit_entries`)
}

// wantNoEntry fails when the store wrote an entry after before.
func wantNoEntry(t *testing.T, h Harness, before int64) {
	t.Helper()

	if n := entries(t, h); n != before {
		t.Errorf("entries = %d, want %d: a write that changed nothing left an entry", n, before)
	}
}

// lastEntry returns the newest entry of the installation, and fails unless it
// has the object.
func lastEntry(t *testing.T, h Harness, object string) audit.Entry {
	t.Helper()

	l, err := h.Records.List(t.Context(), audit.ServerScope, audit.Page{Size: 1, Before: 0})
	if err != nil || len(l.Entries) != 1 {
		t.Fatalf("list the audit log = %d entries, %v", len(l.Entries), err)
	}

	if l.Entries[0].Object != object {
		t.Fatalf("object of the entry = %q, want %q", l.Entries[0].Object, object)
	}

	return l.Entries[0]
}

// change is one wanted change of an entry. old is empty for a change with no old
// value.
type change struct{ key, old, value string }

func wantChanges(t *testing.T, e audit.Entry, want ...change) {
	t.Helper()

	for _, w := range want {
		i := slices.IndexFunc(e.Changes, func(c audit.Change) bool { return c.Key == w.key })
		if i < 0 {
			t.Errorf("the entry has no change %q: %+v", w.key, e.Changes)

			continue
		}

		old := ""
		if e.Changes[i].Old != nil {
			old = *e.Changes[i].Old
		}

		if old != w.old || e.Changes[i].New != w.value {
			t.Errorf("change %q = %q to %q, want %q to %q", w.key, old, e.Changes[i].New, w.old, w.value)
		}
	}
}
