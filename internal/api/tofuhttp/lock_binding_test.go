package tofuhttp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// bindingAuth knows tokens of the one subject alice: two stored access tokens,
// a job token of job-a, an access token with no token ID, and two principals with
// only one mark of a job token.
type bindingAuth struct{}

func (bindingAuth) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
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
		jobattempt.Bind(ctx, p.JobID, identity.NewJobAttempt("op-a", 1))
	case "bind-job-no-attempt":
		p.Credential = identity.CredentialJobToken
		p.JobID = "job-a"
	case "bind-job-other-attempt":
		p.Credential = identity.CredentialJobToken
		p.JobID = "job-a"
		jobattempt.Bind(ctx, "job-b", identity.NewJobAttempt("op-b", 1))
	case "bind-only-job-id":
		p.JobID = "job-a"
	case "bind-only-job-credential":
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
func newBindingHandler(
	t *testing.T, units tofuhttp.WorkspaceService, guard *fakeGuard, entries *testAudit,
) http.Handler {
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
// subject rule. It fails when the handler stops comparing the binding of the
// lock.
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
		{name: "a job under a lock with no binding", lockToken: "", lockJob: "", caller: "bind-job-a", refused: true},
		{
			name:      "a job token under a lock with no binding",
			lockToken: "",
			lockJob:   "",
			caller:    "bind-job-a",
			refused:   true,
		},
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

// TestStateWriteAuditsTheRefusalOfAClaim makes the workspace service refuse a
// write for a live claim. Each refusal writes one denied unit:write entry.
func TestStateWriteAuditsTheRefusalOfAClaim(t *testing.T) {
	t.Parallel()

	held := &workspace.WholeUnitHeldError{Claim: "clm-1", Job: "job-a", Case: workspace.StrictDataSource}

	for name, tc := range map[string]struct {
		err    error
		status int
		reason string
	}{
		"a strict claim holds the workspace": {held, http.StatusLocked, "an apply holds the workspace"},
		"the claim ended":                    {workspace.ErrClaimEnded, http.StatusConflict, "the apply claim ended"},
		"the base is superseded": {
			workspace.ErrBaseSuperseded, http.StatusConflict,
			"another version became current after the base of the claim",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			units := newFakeUnits(true)
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: "",
			}
			units.writeErr = tc.err
			entries := newTestAudit()

			h, err := tofuhttp.NewHandler(tofuhttp.Config{
				Authenticator: bindingAuth{}, Authorizer: userAuthz{}, Logger: slog.New(slog.DiscardHandler),
				Workspaces: units, Namespaces: fakeNamespaces{}, Audit: entries, Gate: nil, OnAuditFailure: nil,
				DenialLimiter: nil, AddressGate: nil, StateGuard: newFakeGuard(gate.ResultAllow, nil),
				Placer: testPlacer(),
			})
			if err != nil {
				t.Fatalf("new handler: %v", err)
			}

			rec := do(h, http.MethodPost, unitPath+"?ID="+lockOne,
				`{"version":4,"serial":1,"lineage":"L","outputs":{},"resources":[]}`, bearer("bind-token-a"))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}

			if errors.Is(tc.err, workspace.ErrClaimEnded) && !strings.Contains(rec.Body.String(), "claim.ended") {
				t.Fatalf("missing claim.ended: %s", rec.Body)
			}
			checkDenial(t, entries, tc.reason)
		})
	}
}

// checkBindingDenial checks that the audit log holds one denied unit:write
// entry with the reason of the binding of the lock.
func checkBindingDenial(t *testing.T, entries *testAudit) {
	t.Helper()

	checkDenial(t, entries, "the lock was taken with another token or job")
}

// checkDenial checks that the audit log holds one denied unit:write entry with
// the reason.
func checkDenial(t *testing.T, entries *testAudit, reason string) {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action == string(identity.ActionUnitWrite) && e.Outcome == audit.OutcomeDenied &&
			strings.HasPrefix(e.Reason, reason) {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("audit entries %+v, want one denied unit:write entry with the reason %q", listing.Entries, reason)
	}
}

// TestStateWriteOfAJobNeedsItsAttempt writes state from the job that holds the lock.
// The workspace port accepts each write, so the handler is the only check. A request
// with no attempt of the job gets 403, one denied unit:write entry and no write.
func TestStateWriteOfAJobNeedsItsAttempt(t *testing.T) {
	t.Parallel()

	for caller, want := range map[string]int{
		"bind-job-a":             http.StatusOK,
		"bind-job-no-attempt":    http.StatusForbidden,
		"bind-job-other-attempt": http.StatusForbidden,
	} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: "job-a",
			}
			entries := newTestAudit()

			rec := do(
				newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), entries),
				http.MethodPost,
				unitPath+"?ID="+lockOne,
				`{"version":4,"serial":1,"lineage":"L","outputs":{},"resources":[]}`,
				bearer(caller),
			)
			if rec.Code != want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, want, rec.Body)
			}

			if want == http.StatusOK {
				return
			}

			if units.writes != 0 {
				t.Fatalf("%d writes, want none", units.writes)
			}

			checkDenial(t, entries, "the job may not write the state of the workspace")
		})
	}
}

// changedLockUnits shows a lock to the handler, and refuses each unlock with err, as
// for a lock that changed after the read of the handler.
type changedLockUnits struct {
	*fakeUnits

	err error
}

func (u changedLockUnits) UnlockLock(
	context.Context, workspace.ID, string, string,
) (workspace.Workspace, error) {
	return workspace.Workspace{}, u.err
}

// TestUnlockOfALockThatChanged shows the lock of job-a to the handler, while the
// service refuses the unlock. A job gets 403 and a denied unit:write-forced entry
// when another caller holds the lock now. A person keeps 409 and a denied unit:lock
// entry, and so does a job on a free workspace or under a new lock of its own. Each
// refusal has one denied entry.
func TestUnlockOfALockThatChanged(t *testing.T) {
	t.Parallel()

	lockOf := func(id, holder, job string) workspace.Lock {
		return workspace.Lock{
			LockedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), ID: id, Holder: holder,
			Reason: "", TokenID: "", JobID: job,
		}
	}
	refusedBy := func(lock workspace.Lock, err error) error {
		return &workspace.LockRefusedError{Lock: lock, Err: err}
	}

	for _, tc := range []struct {
		name, caller string
		err          error
		forbidden    bool
	}{
		{
			"a new lock of another job", "bind-job-a",
			refusedBy(lockOf("lock-2", "alice", "job-b"), workspace.ErrLockMismatch), true,
		},
		{
			"a new lock of a person", "bind-job-a",
			refusedBy(lockOf("lock-2", "bob", ""), workspace.ErrLockMismatch), true,
		},
		{
			"the same ID and another job", "bind-job-a",
			refusedBy(lockOf(lockOne, "alice", "job-b"), workspace.ErrLockTokenMismatch), true,
		},
		{"a refusal with no lock", "bind-job-a", workspace.ErrLockedByOther, true},
		{
			"a new lock of the same job", "bind-job-a",
			refusedBy(lockOf("lock-2", "alice", "job-a"), workspace.ErrLockMismatch), false,
		},
		{"a free workspace", "bind-job-a", refusedBy(lockOf("", "", ""), workspace.ErrLockMismatch), false},
		{
			"a person", "bind-token-a",
			refusedBy(lockOf("lock-2", "bob", "job-b"), workspace.ErrLockMismatch), false,
		},
		{
			"a person and the same ID", "bind-token-a",
			refusedBy(lockOf(lockOne, "bob", ""), workspace.ErrLockedByOther), false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			units := changedLockUnits{fakeUnits: newFakeUnits(true), err: tc.err}
			units.ws.Lock = lockOf(lockOne, "alice", "job-a")
			entries := newTestAudit()

			rec := do(newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), entries),
				"UNLOCK", unitPath, lockBody(lockOne, "alice"), bearer(tc.caller))

			want, action := http.StatusConflict, identity.ActionUnitLock
			if tc.forbidden {
				want, action = http.StatusForbidden, identity.ActionUnitWriteForced
			}

			if rec.Code != want || strings.Contains(rec.Body.String(), identity.JobTokenWriteText) != tc.forbidden {
				t.Fatalf("answer = %d %s, want %d", rec.Code, rec.Body, want)
			}

			checkOnlyDenial(t, entries, action)
		})
	}
}

// checkOnlyDenial fails t unless the audit log holds one denied entry, for action.
func checkOnlyDenial(t *testing.T, entries *testAudit, action identity.Action) {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var denied []string

	for i := range listing.Entries {
		if listing.Entries[i].Outcome == audit.OutcomeDenied {
			denied = append(denied, listing.Entries[i].Action)
		}
	}

	if len(denied) != 1 || denied[0] != string(action) {
		t.Fatalf("denied actions = %q, want only %q", denied, action)
	}
}
