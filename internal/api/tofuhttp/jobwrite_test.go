package tofuhttp_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const jobWriteState = `{"version":4,"serial":1,"lineage":"L","outputs":{},"resources":[]}`

// checkOneJobDenial fails t unless the audit log holds exactly one denied
// unit:write entry.
func checkOneJobDenial(t *testing.T, entries *testAudit) {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action == string(identity.ActionUnitWrite) && e.Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("audit entries %+v, want one denied unit:write entry", listing.Entries)
	}
}

// checkJobAnswer fails t unless the answer has the status and the write
// reached the workspace port writes times.
func checkJobAnswer(t *testing.T, rec *httptest.ResponseRecorder, units *passingUnits, status, writes int) {
	t.Helper()

	if rec.Code != status || units.writes != writes {
		t.Fatalf("status %d with %d writes, want %d and %d: %s", rec.Code, units.writes, status, writes, rec.Body)
	}
}

// checkWriteNamesJob fails t unless the context of the one write names job-a.
// The workspace service checks the job that the context names, so a write that
// names no job would skip the check of the service.
func checkWriteNamesJob(t *testing.T, units *passingUnits) {
	t.Helper()

	if len(units.jobs) != 1 || units.jobs[0] != "job-a" {
		t.Fatalf("jobs of the writes = %q, want job-a", units.jobs)
	}
}

// TestJobWriteUnderItsLockMeetsTheGuard writes state with a job token under
// the lock that the job holds. The workspace port accepts each write, so the
// handler is the only check. It fails when the handler stops asking the guard.
func TestJobWriteUnderItsLockMeetsTheGuard(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"the job model refuses", fmt.Errorf("%w: plan phase", identity.ErrDenied), true},
		{"the job model allows", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: "job-a",
			}
			guard, entries := newFakeGuard(gate.ResultAllow, tc.err), newTestAudit()

			rec := do(newBindingHandler(t, units, guard, entries), http.MethodPost, unitPath+"?ID="+lockOne,
				jobWriteState, bearer("bind-job-a"))

			seen := guard.checks()
			if len(seen) != 1 || seen[0].Principal.JobID != "job-a" || seen[0].PlanLock {
				t.Fatalf("guard checks = %+v, want one of job-a that is no plan lock", seen)
			}

			if !tc.refused {
				checkJobAnswer(t, rec, units, http.StatusOK, 1)

				checkWriteNamesJob(t, units)

				return
			}

			checkJobAnswer(t, rec, units, http.StatusForbidden, 0)

			if !strings.Contains(rec.Body.String(), "gate.denied") {
				t.Fatalf("body %s, want the code gate.denied", rec.Body)
			}

			checkOneJobDenial(t, entries)
		})
	}
}

// TestJobWriteAuditsTheRefusalOfTheService makes the workspace service refuse
// the job while the guard allows it. The write answers 403 and writes one
// denied unit:write entry.
func TestJobWriteAuditsTheRefusalOfTheService(t *testing.T) {
	t.Parallel()

	units := newFakeUnits(true)
	units.ws.Lock = workspace.Lock{
		LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: "job-a",
	}
	units.writeErr = workspace.ErrJobWrite
	entries := newTestAudit()

	h, err := tofuhttp.NewHandler(tofuhttp.Config{
		Authenticator: bindingAuth{}, Authorizer: userAuthz{}, Logger: slog.New(slog.DiscardHandler),
		Workspaces: units, Namespaces: fakeNamespaces{}, Audit: entries, Gate: nil, OnAuditFailure: nil,
		DenialLimiter: nil, StateGuard: newFakeGuard(gate.ResultAllow, nil), Placer: testPlacer(),
	})
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}

	rec := do(h, http.MethodPost, unitPath+"?ID="+lockOne, jobWriteState, bearer("bind-job-a"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403: %s", rec.Code, rec.Body)
	}

	checkOneJobDenial(t, entries)
}

// TestJobUnlocksOnlyItsOwnLock sends an UNLOCK with a job token. The workspace
// port releases each lock of the subject, so the handler is the only check. The
// unlock of a lock that the job did not take is a force-unlock, which the guard
// refuses here. It fails when the handler compares the subject alone.
func TestJobUnlocksOnlyItsOwnLock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, lockJob string
		status        int
	}{
		{"the lock of the job", "job-a", http.StatusOK},
		{"the lock of another job", "job-b", http.StatusForbidden},
		{"the lock of the person", "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: tc.lockJob,
			}
			guard := newFakeGuard(gate.ResultAllow, fmt.Errorf("%w: plan phase", identity.ErrDenied))

			rec := do(newBindingHandler(t, units, guard, newTestAudit()), "UNLOCK", unitPath,
				lockBody(lockOne, "alice"), bearer("bind-job-a"))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}

			if held := units.ws.Lock.Locked(); held != (tc.status != http.StatusOK) {
				t.Fatalf("lock held = %t after status %d", held, rec.Code)
			}
		})
	}
}
