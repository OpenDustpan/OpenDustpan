package tofuhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// bindingAuth knows tokens of the one subject alice: two stored access tokens,
// a job token of job-a, a broken job token that names no job, and an access token
// with no token ID.
type bindingAuth struct{}

func (bindingAuth) AuthenticateToken(_ context.Context, raw string) (identity.Principal, error) {
	p := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject: "alice", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		Kind: "", Credential: identity.CredentialAccessToken, JobID: "",
	}

	switch raw {
	case "bind-token-a":
		p.TokenID = "tok-a"
	case "bind-token-b":
		p.TokenID = "tok-b"
	case "bind-job-a":
		p.Credential = identity.CredentialJobToken
		p.JobID = "job-a"
	case "bind-job-none":
		p.Credential = identity.CredentialJobToken
	case "bind-no-id":
	default:
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return p, nil
}

// passingUnits accepts each state write with no lock check, as if the check
// of the domain failed, and keeps the token that each write names.
type passingUnits struct {
	*fakeUnits

	mu     sync.Mutex
	writes int
	tokens []string
	// jobs holds the job that the context of each write names.
	jobs []string
}

func (u *passingUnits) WriteState(
	ctx context.Context, _ workspace.ID, _ workspace.StreamInput, _ workspace.StreamAuthority, body io.Reader,
) (workspace.StateVersion, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.writes++
	u.tokens = append(u.tokens, workspace.LockTokenFrom(ctx))
	u.jobs = append(u.jobs, workspace.JobFrom(ctx))

	var none workspace.StateVersion

	if _, err := io.Copy(io.Discard, body); err != nil {
		return none, fmt.Errorf("drain body: %w", err)
	}

	return none, nil
}

// newBindingHandler returns a handler over units with the authenticator of
// the binding tests.
func newBindingHandler(t *testing.T, units *passingUnits, guard *fakeGuard, entries *testAudit) http.Handler {
	t.Helper()

	h, err := tofuhttp.NewHandler(tofuhttp.Config{
		AddressGate:   nil,
		Authenticator: bindingAuth{}, Authorizer: userAuthz{}, Logger: slog.New(slog.DiscardHandler),
		Workspaces: units, Namespaces: fakeNamespaces{}, Audit: entries, Gate: nil, OnAuditFailure: nil,
		DenialLimiter: nil, StateGuard: guard, Placer: testPlacer(),
	})
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}

	return h
}

// TestStateWriteUnderABoundLockNeedsItsTokenOrJob locks the unit with a lock
// that stores the token or the job that took it, as a lock of the TFE API
// does, and writes state with the ID of that lock from callers of the same
// subject. The workspace port accepts each write, so the handler is the only
// check. Only the token or the job that took the lock writes. Each other
// caller gets 423 with the lock info, one denied unit:write entry, no guard
// check and no write. A lock that stores no token and no job keeps the
// subject rule for a caller with no job. It fails when the handler stops
// comparing the binding of the lock.
func TestStateWriteUnderABoundLockNeedsItsTokenOrJob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, lockToken, lockJob, caller string
		refused                          bool
	}{
		{name: "the token that took the lock", lockToken: "tok-a", lockJob: "", caller: "bind-token-a", refused: false},
		{name: "another token of the subject", lockToken: "tok-a", lockJob: "", caller: "bind-token-b", refused: true},
		{name: "a caller with no token ID", lockToken: "tok-a", lockJob: "", caller: "bind-no-id", refused: true},
		{name: "the job that took the lock", lockToken: "", lockJob: "job-a", caller: "bind-job-a", refused: false},
		{name: "another job of the subject", lockToken: "", lockJob: "job-b", caller: "bind-job-a", refused: true},
		{
			name:      "an access token under a job lock",
			lockToken: "",
			lockJob:   "job-a",
			caller:    "bind-token-a",
			refused:   true,
		},
		{name: "a job token under a token lock", lockToken: "tok-a", lockJob: "", caller: "bind-job-a", refused: true},
		{name: "a lock with no binding", lockToken: "", lockJob: "", caller: "bind-token-b", refused: false},
		{name: "a job under a lock of no job", lockToken: "", lockJob: "", caller: "bind-job-a", refused: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "",
				TokenID: tc.lockToken, JobID: tc.lockJob,
			}
			guard := newFakeGuard(gate.ResultAllow, nil)
			entries := newTestAudit()

			rec := do(newBindingHandler(t, units, guard, entries), http.MethodPost, unitPath+"?ID="+lockOne,
				`{"version":4,"serial":1,"lineage":"L","outputs":{},"resources":[]}`, bearer(tc.caller))

			if !tc.refused {
				if rec.Code != http.StatusOK || units.writes != 1 {
					t.Fatalf("status %d with %d writes, want 200 and 1: %s", rec.Code, units.writes, rec.Body)
				}

				return
			}

			if rec.Code != http.StatusLocked || units.writes != 0 || len(guard.checks()) != 0 ||
				!strings.Contains(rec.Body.String(), lockOne) {
				t.Fatalf("status %d with %d writes and %d checks, want 423 with the lock info, no write, no check: %s",
					rec.Code, units.writes, len(guard.checks()), rec.Body)
			}

			checkBindingDenial(t, entries)
		})
	}
}

// TestStateWritePassesTheTokenOfTheCaller proves that the handler names the
// stored token of the caller to the workspace service, so the service checks
// the binding of the lock again. It fails when the handler stops passing the
// token: the service then sees a caller with no token.
func TestStateWritePassesTheTokenOfTheCaller(t *testing.T) {
	t.Parallel()

	units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
	units.ws.Lock = workspace.Lock{
		LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "tok-a", JobID: "",
	}

	rec := do(newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), newTestAudit()),
		http.MethodPost, unitPath+"?ID="+lockOne,
		`{"version":4,"serial":1,"lineage":"L","outputs":{},"resources":[]}`, bearer("bind-token-a"))

	if rec.Code != http.StatusOK || len(units.tokens) != 1 || units.tokens[0] != "tok-a" {
		t.Fatalf("status %d, tokens %q, want 200 and [tok-a]: %s", rec.Code, units.tokens, rec.Body)
	}
}

// TestStateWriteAuditsTheBindingRefusalOfTheService makes the workspace
// service refuse a write with ErrLockTokenMismatch while the handler sees a
// lock with no binding, as when the lock changed between the two reads. The
// write answers 423 and writes one denied unit:write entry. It fails when the
// handler stops writing the entry of a refusal of the service.
func TestStateWriteAuditsTheBindingRefusalOfTheService(t *testing.T) {
	t.Parallel()

	units := newFakeUnits(true)
	units.ws.Lock = workspace.Lock{
		LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: "",
	}
	units.writeErr = workspace.ErrLockTokenMismatch
	entries := newTestAudit()

	h, err := tofuhttp.NewHandler(tofuhttp.Config{
		AddressGate:   nil,
		Authenticator: bindingAuth{}, Authorizer: userAuthz{}, Logger: slog.New(slog.DiscardHandler),
		Workspaces: units, Namespaces: fakeNamespaces{}, Audit: entries, Gate: nil, OnAuditFailure: nil,
		DenialLimiter: nil, StateGuard: newFakeGuard(gate.ResultAllow, nil), Placer: testPlacer(),
	})
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}

	rec := do(h, http.MethodPost, unitPath+"?ID="+lockOne,
		`{"version":4,"serial":1,"lineage":"L","outputs":{},"resources":[]}`, bearer("bind-token-b"))
	if rec.Code != http.StatusLocked {
		t.Fatalf("status %d, want 423: %s", rec.Code, rec.Body)
	}

	checkBindingDenial(t, entries)
}

// checkBindingDenial checks that the audit log holds one denied unit:write
// entry with the reason of the binding of the lock.
func checkBindingDenial(t *testing.T, entries *testAudit) {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action == string(identity.ActionUnitWrite) && e.Outcome == audit.OutcomeDenied &&
			strings.HasPrefix(e.Reason, "the lock was taken with another token or job") {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("audit entries %+v, want one denied unit:write entry of the binding", listing.Entries)
	}
}

// deniedLockEntries counts the denied unit:lock entries of an unlock by a job
// that did not take the lock.
func deniedLockEntries(t *testing.T, entries *testAudit) int {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action == string(identity.ActionUnitLock) && e.Outcome == audit.OutcomeDenied &&
			strings.HasPrefix(e.Reason, "the lock does not name the job of the token") {
			denied++
		}
	}

	return denied
}

// TestUnlockByAJobNeedsItsOwnLock unlocks with the ID of the lock. The
// workspace port compares only the subject, so the handler is the only check
// of the job. A job ends only its own lock: each other lock, whoever holds it,
// gives 403 with the holder and the way out and one denied entry, and the lock
// stays. The person of the job still unlocks by the
// ID. It fails when the handler stops comparing the job.
func TestUnlockByAJobNeedsItsOwnLock(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, holder, lockJob, caller string
		refused                       bool
	}{
		{name: "the job of the lock", holder: "alice", lockJob: "job-a", caller: "bind-job-a", refused: false},
		{name: "another job", holder: "alice", lockJob: "job-b", caller: "bind-job-a", refused: true},
		{name: "another job of another person", holder: "bob", lockJob: "job-b", caller: "bind-job-a", refused: true},
		{name: "the lock of the person of the job", holder: "alice", lockJob: "", caller: "bind-job-a", refused: true},
		{name: "the lock of another person", holder: "bob", lockJob: "", caller: "bind-job-a", refused: true},
		{name: "no job and a lock of no job", holder: "alice", lockJob: "", caller: "bind-job-none", refused: true},
		{name: "no job and a lock of a job", holder: "alice", lockJob: "job-b", caller: "bind-job-none", refused: true},
		{name: "the person of the job", holder: "alice", lockJob: "job-b", caller: "bind-token-a", refused: false},
		{name: "a person who forces", holder: "bob", lockJob: "", caller: "bind-token-a", refused: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt,
				ID:       lockOne,
				Holder:   tc.holder,
				Reason:   "",
				TokenID:  "",
				JobID:    tc.lockJob,
			}
			entries := newTestAudit()

			rec := do(newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), entries),
				"UNLOCK", unitPath, lockBody(lockOne, "alice"), bearer(tc.caller))

			want, wantDenied := http.StatusOK, 0
			if tc.refused {
				want, wantDenied = http.StatusForbidden, 1
			}

			if rec.Code != want || units.ws.Lock.Locked() != tc.refused {
				t.Fatalf("status %d with the lock %+v, want %d: %s", rec.Code, units.ws.Lock, want, rec.Body)
			}

			if got := deniedLockEntries(t, entries); got != wantDenied {
				t.Fatalf("denied entries = %d, want %d", got, wantDenied)
			}

			if tc.refused {
				checkJobUnlockText(t, rec.Body.Bytes(), tc.holder)
			}
		})
	}
}

// checkJobUnlockText checks that the lock info of a refused UNLOCK of a job
// names the holder and says who ends the lock.
func checkJobUnlockText(t *testing.T, body []byte, holder string) {
	t.Helper()

	var info map[string]any

	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatalf("lock info %s: %v", body, err)
	}

	if info["ID"] != lockOne || info["Who"] != holder || info["Info"] != tofuunit.JobUnlockText {
		t.Fatalf("lock info = %v, want %s of %s with the way out", info, lockOne, holder)
	}
}

// TestForceUnlockAuditsTheJobRefusalOfTheService lets the handler see a lock
// that names the job under another holder, so the handler has no reason to
// refuse, while the service refuses the force-unlock. The answer is 403 with the
// way out and one denied entry. It fails when the handler stops
// writing the entry of a refusal of the service.
func TestForceUnlockAuditsTheJobRefusalOfTheService(t *testing.T) {
	t.Parallel()

	units := newFakeUnits(true)
	units.forceErr = workspace.ErrLockTokenMismatch
	units.ws.Lock = workspace.Lock{
		LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "bob", Reason: "", TokenID: "", JobID: "job-a",
	}
	entries := newTestAudit()

	h, err := tofuhttp.NewHandler(tofuhttp.Config{
		AddressGate:   nil,
		Authenticator: bindingAuth{}, Authorizer: userAuthz{}, Logger: slog.New(slog.DiscardHandler),
		Workspaces: units, Namespaces: fakeNamespaces{}, Audit: entries, Gate: nil, OnAuditFailure: nil,
		DenialLimiter: nil, StateGuard: newFakeGuard(gate.ResultAllow, nil), Placer: testPlacer(),
	})
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}

	rec := do(h, "UNLOCK", unitPath, lockBody(lockOne, "bob"), bearer("bind-job-a"))
	if rec.Code != http.StatusForbidden || deniedLockEntries(t, entries) != 1 {
		t.Fatalf("status %d with %d denied entries, want 403 and 1: %s",
			rec.Code, deniedLockEntries(t, entries), rec.Body)
	}

	checkJobUnlockText(t, rec.Body.Bytes(), "bob")
}
