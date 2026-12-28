package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// breakGlassTestDoc is the part of an account of the list that the test of
// the regular test reads.
type breakGlassTestDoc struct {
	ID         string  `json:"id"`
	CreatedAt  string  `json:"createdAt"`
	LastTestAt *string `json:"lastTestAt"`
	TestDueAt  string  `json:"testDueAt"`
	TestDue    bool    `json:"testDue"`
}

// breakGlassTestListDoc is the part of the list that the test of the regular
// test reads.
type breakGlassTestListDoc struct {
	Accounts   []breakGlassTestDoc `json:"accounts"`
	TestPeriod string              `json:"testPeriod"`
}

// TestBreakGlassListShowsTheTest checks that the list of the break-glass
// accounts shows the last test and the due time of the next one: the creation
// plus the default period of 30 days before the first sign-in, and the last
// sign-in plus the period after it.
func TestBreakGlassListShowsTheTest(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedSessionAdmin(t, "admin")
	account := addBreakGlassAccount(t, f)

	list := listBreakGlassTests(t, f)
	if list.TestPeriod != principal.DefaultBreakGlassTestPeriod.String() || len(list.Accounts) != 1 {
		t.Fatalf("list = %+v, want one account and the period %s", list, principal.DefaultBreakGlassTestPeriod)
	}

	got := list.Accounts[0]
	if got.ID != account.ID || got.LastTestAt != nil || got.TestDue ||
		got.TestDueAt != plusPeriod(t, got.CreatedAt) {
		t.Fatalf("account = %+v, want no test, not due, and due 30 days after the creation", got)
	}

	// The sign-in comes one minute after the creation of the account, so
	// the test takes no time from the wall clock.
	created, err := time.Parse(time.RFC3339Nano, got.CreatedAt)
	if err != nil {
		t.Fatalf("parse the creation time %q: %v", got.CreatedAt, err)
	}

	signedIn := created.Add(time.Minute).UTC().Truncate(time.Millisecond)
	recordSignIn(t, f.store, account.ID, signedIn)

	got = listBreakGlassTests(t, f).Accounts[0]
	want := signedIn.Format(time.RFC3339Nano)

	if got.LastTestAt == nil || *got.LastTestAt != want || got.TestDue || got.TestDueAt != plusPeriod(t, want) {
		t.Fatalf("account = %+v, want the test at %s, due 30 days later", got, want)
	}
}

// TestBreakGlassListFailsClosedOnSignInRead is the row of the HTTP handler: a
// store whose read of the sign-ins fails makes the list answer an error. It
// never shows an account as tested, or as not due, without the read.
func TestBreakGlassListFailsClosedOnSignInRead(t *testing.T) {
	t.Parallel()

	f := newAccessFixtureAll(t, accessFixtureParts{
		entries:  func(st *sqlite.Store) auditStore { return st },
		passkeys: nil, tweak: nil, links: noGitHostLinks,
		ports: accessPorts{collections: nil, settings: nil, authzSettings: nil}, now: nil, logger: nil,
		noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: signInReadFails,
		groupCountFails: false, testPeriod: nil,
		beforeTokenWrite: nil,
	})
	f.seedSessionAdmin(t, "admin")
	addBreakGlassAccount(t, f)

	rec := f.freshPasskeyClient(t, "admin").do(http.MethodGet, breakGlassPath, nil)
	if rec.Code < http.StatusInternalServerError || strings.Contains(rec.Body.String(), "testDue") {
		t.Fatalf("list = %d %s, want a server error with no account", rec.Code, rec.Body.String())
	}
}

// errTestPeriodRead is the error of a read of the test period that fails.
var errTestPeriodRead = errors.New("the settings store cannot read the test period")

// failTestPeriod is a reader of the break-glass test period that always fails.
func failTestPeriod(context.Context) (time.Duration, error) {
	return 0, errTestPeriodRead
}

// testPeriodFailsFixture returns a fixture whose read of the test period fails.
func testPeriodFailsFixture(t *testing.T) accessFixture {
	t.Helper()

	return newAccessFixtureAll(t, accessFixtureParts{
		entries:  func(st *sqlite.Store) auditStore { return st },
		passkeys: nil, tweak: nil, links: noGitHostLinks,
		ports: accessPorts{collections: nil, settings: nil, authzSettings: nil}, now: nil, logger: nil,
		noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: "",
		groupCountFails: false, testPeriod: failTestPeriod,
		beforeTokenWrite: nil,
	})
}

// TestBreakGlassListFailsClosedOnTestPeriodRead is the row of the HTTP
// handler: a read of the test period that fails makes the list answer an
// error. The list never shows the default period in place of the stored one.
func TestBreakGlassListFailsClosedOnTestPeriodRead(t *testing.T) {
	t.Parallel()

	failing := testPeriodFailsFixture(t)
	failing.seedSessionAdmin(t, "admin")

	rec := failing.freshPasskeyClient(t, "admin").do(http.MethodGet, breakGlassPath, nil)
	if rec.Code < http.StatusInternalServerError || strings.Contains(rec.Body.String(), "testPeriod") {
		t.Fatalf("list = %d %s, want a server error with no period", rec.Code, rec.Body.String())
	}
}

// TestBreakGlassAddFailsClosedOnTestPeriodRead is the row of the HTTP
// handler for the add: a read of the test period that fails stops the add
// before the write. No account is stored, and the refusal has an audit entry.
func TestBreakGlassAddFailsClosedOnTestPeriodRead(t *testing.T) {
	t.Parallel()

	f := testPeriodFailsFixture(t)
	f.seedSessionAdmin(t, "admin")

	client := f.freshPasskeyClient(t, "admin")
	before := len(serverEntries(t, f.store))

	rec := client.do(http.MethodPost, breakGlassPath, []byte(breakGlassAddBody))
	if rec.Code < http.StatusInternalServerError {
		t.Fatalf("add = %d %s, want a server error", rec.Code, rec.Body.String())
	}

	_, err := f.store.GetPrincipalBySubject(t.Context(), "break-glass:recovery")
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("read the account after the refused add = %v, want principal.ErrNotFound", err)
	}

	entries := serverEntries(t, f.store)
	if len(entries) != before+1 || entries[0].Outcome != audit.OutcomeFailure {
		t.Fatalf("audit entries = %d, want one failure entry of the refused add", len(entries)-before)
	}
}

// listBreakGlassTests reads the list of the break-glass accounts.
func listBreakGlassTests(t *testing.T, f accessFixture) breakGlassTestListDoc {
	t.Helper()

	rec := f.freshPasskeyClient(t, "admin").do(http.MethodGet, breakGlassPath, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", rec.Code, rec.Body.String())
	}

	var list breakGlassTestListDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode the list %q: %v", rec.Body.String(), err)
	}

	return list
}

// plusPeriod returns the wire time at plus the default test period.
func plusPeriod(t *testing.T, at string) string {
	t.Helper()

	parsed, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		t.Fatalf("parse the time %q: %v", at, err)
	}

	return parsed.Add(principal.DefaultBreakGlassTestPeriod).UTC().Format(time.RFC3339Nano)
}

// recordSignIn stores a session of the principal id made at at: the store
// records the sign-in in the same write.
func recordSignIn(t *testing.T, st *sqlite.Store, id string, at time.Time) {
	t.Helper()

	ss := session.Session{
		CreatedAt: at, LastSeenAt: at, AuthTime: at, EndedAt: time.Time{}, ID: session.NewID(),
		PrincipalID: id, Provider: session.LocalProviderID, EndReason: "", SignInReason: "", SourceIP: "192.0.2.1",
		UserAgent: "test", Generation: 0,
	}

	e := audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "break-glass:recovery", IDPSubject: "", TokenID: "",
		Action: "server:sign-in", Object: session.FullRef(id, ss.ID), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	if _, err := st.CreateSession(t.Context(), ss, sha256.Sum256([]byte(ss.ID)), e); err != nil {
		t.Fatalf("record a sign-in of %s: %v", id, err)
	}
}
