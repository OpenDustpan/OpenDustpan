package tofuhttp_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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
		Authenticator:  bindingAuth{},
		Authorizer:     userAuthz{},
		Logger:         slog.New(slog.DiscardHandler),
		Workspaces:     units,
		Namespaces:     fakeNamespaces{},
		Audit:          entries,
		Gate:           nil,
		OnAuditFailure: nil,
		AddressGate:    nil,
		DenialLimiter:  nil,
		StateGuard:     newFakeGuard(gate.ResultAllow, nil),
		Placer:         testPlacer(),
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

			entries := newTestAudit()

			rec := do(newBindingHandler(t, units, guard, entries), "UNLOCK", unitPath,
				lockBody(lockOne, "alice"), bearer("bind-job-a"))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}

			if tc.status != http.StatusOK {
				checkForcedDenials(t, entries, 1)
			}

			if held := units.ws.Lock.Locked(); held != (tc.status != http.StatusOK) {
				t.Fatalf("lock held = %t after status %d", held, rec.Code)
			}
		})
	}
}

// jobUnlocks is a workspace port that records the job that the context of each
// unlock names.
type jobUnlocks struct{ *passingUnits }

// newJobUnlocks returns a port over units. It records the job of a force-unlock too.
func newJobUnlocks(units *passingUnits) *jobUnlocks {
	units.onForce = func(ctx context.Context) error {
		units.jobs = append(units.jobs, workspace.JobFrom(ctx))

		return nil
	}

	return &jobUnlocks{units}
}

func (u *jobUnlocks) UnlockLock(
	ctx context.Context, id workspace.ID, lockID, holder string,
) (workspace.Workspace, error) {
	u.jobs = append(u.jobs, workspace.JobFrom(ctx))

	return u.passingUnits.UnlockLock(ctx, id, lockID, holder)
}

// LockWithIDForJob records the job of the request.
func (u *jobUnlocks) LockWithIDForJob(
	ctx context.Context, id workspace.ID, req workspace.LockRequest,
) (workspace.Workspace, error) {
	u.jobs = append(u.jobs, req.JobID)

	return u.passingUnits.LockWithIDForJob(ctx, id, req)
}

// TestJobUnlockNamesTheJob sends an UNLOCK with a job token while the
// authorizer and the guard allow it. The service checks the job that the
// context names, so an unlock that names no job would skip that check. The handler
// refuses a force-unlock by a job alone: the answer is 403 with one denied entry,
// and no unlock reaches the service.
func TestJobUnlockNamesTheJob(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, lockJob  string
		status, denied int
	}{
		{"the lock of the job", "job-a", http.StatusOK, 0},
		{"a force-unlock", "job-b", http.StatusForbidden, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: tc.lockJob,
			}
			entries := newTestAudit()

			h := newBindingHandler(t, newJobUnlocks(units), newFakeGuard(gate.ResultAllow, nil), entries)

			rec := do(h, "UNLOCK", unitPath, lockBody(lockOne, "alice"), bearer("bind-job-a"))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}

			if tc.status == http.StatusOK {
				checkWriteNamesJob(t, units)
			} else if len(units.jobs) != 0 {
				t.Fatalf("jobs of the unlocks = %q, want no call of the service", units.jobs)
			}

			checkForcedDenials(t, entries, tc.denied)
		})
	}
}

// checkForcedDenials fails t unless the audit log holds want denied
// unit:write-forced entries.
func checkForcedDenials(t *testing.T, entries *testAudit, want int) {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action == string(identity.ActionUnitWriteForced) && e.Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	if denied != want {
		t.Fatalf("audit entries %+v, want %d denied unit:write-forced", listing.Entries, want)
	}
}

// phaseAuthz refuses the forced writes of a job token, as the rule of job
// tokens does.
type phaseAuthz struct{ userAuthz }

func (a phaseAuthz) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if p.JobID != "" && action == identity.ActionUnitWriteForced {
		return fmt.Errorf("%w: %w", identity.ErrJobTokenPhase,
			&identity.DeniedError{Subject: p.Subject, Action: action, Object: obj})
	}

	return a.userAuthz.Authorize(ctx, p, action, obj)
}

// TestARefusedForceUnlockIsAudited sends an UNLOCK of the lock of another job.
// The rule of job tokens refuses it. The answer has the text of the phase, the
// lock stays, and the audit log holds one denied entry.
func TestARefusedForceUnlockIsAudited(t *testing.T) {
	t.Parallel()

	units := newFakeUnits(true)
	units.ws.Lock = workspace.Lock{
		LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: "job-b",
	}
	entries := newTestAudit()

	h, err := tofuhttp.NewHandler(tofuhttp.Config{
		Authenticator:  bindingAuth{},
		Authorizer:     phaseAuthz{userAuthz{}},
		Logger:         slog.New(slog.DiscardHandler),
		Workspaces:     units,
		Namespaces:     fakeNamespaces{},
		Audit:          entries,
		Gate:           nil,
		OnAuditFailure: nil,
		AddressGate:    nil,
		DenialLimiter:  nil,
		StateGuard:     newFakeGuard(gate.ResultAllow, nil),
		Placer:         testPlacer(),
	})
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}

	rec := do(h, "UNLOCK", unitPath, lockBody(lockOne, "alice"), bearer("bind-job-a"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), identity.JobTokenPhaseText) {
		t.Fatalf("answer = %d %s, want 403 with the text of the phase", rec.Code, rec.Body)
	}

	if !units.ws.Lock.Locked() {
		t.Fatal("the refused UNLOCK released the lock")
	}

	checkForcedDenials(t, entries, 1)
}

// repeatedJobUnlock checks repeats against the same clock that dated the release.
type repeatedJobUnlock struct {
	*jobUnlocks

	now time.Time
}

func (u *repeatedJobUnlock) RepeatsRelease(w workspace.Workspace, q workspace.ReleaseRepeat) bool {
	return w.RepeatsRelease(u.now, q)
}

// TestServiceSeesEachJobMark locks, writes state and repeats an unlock as a
// principal with only one mark of a job token, while the authorizer and the guard
// allow it. The service gets a job that no job has, so it does not take the caller
// for a person. The write runs in a free workspace, because the handler refuses a
// job under the lock of a person.
func TestServiceSeesEachJobMark(t *testing.T) {
	t.Parallel()

	for _, caller := range []string{"bind-only-job-id", "bind-only-job-credential"} {
		for _, tc := range []struct{ name, method, target, holder, body string }{
			{"lock", "LOCK", unitPath, "alice", lockBody(lockOne, "alice")},
			{"write", http.MethodPost, unitPath, "", jobWriteState},
			{"unlock", "UNLOCK", unitPath, "", lockBody(lockOne, "alice")},
		} {
			t.Run(caller+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				units := &repeatedJobUnlock{jobUnlocks: newJobUnlocks(&passingUnits{
					fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil,
				}), now: time.Unix(1, 0).UTC()}
				units.ws.Lock = workspace.Lock{
					LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: tc.holder, Reason: "", TokenID: "", JobID: "",
				}

				if tc.method == "UNLOCK" {
					units.ws.LastRelease = workspace.Release{
						At:     units.now,
						LockID: lockOne,
						Holder: "alice",
						By:     "alice",
						Kind:   workspace.ReleaseNormal,
					}
				}

				h := newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), newTestAudit())

				rec := do(h, tc.method, tc.target, tc.body, bearer(caller))
				if len(units.jobs) != 1 || units.jobs[0] != "invalid-job-token" {
					t.Fatalf("jobs of the calls = %q after status %d, want the invalid mark", units.jobs, rec.Code)
				}
			})
		}
	}
}

// TestJobChecksBeforeLockID makes the lock ID wrong. A job that does not
// own the lock still gets the same 403 as a job that knows the ID. The
// handler must not pass a partial job token to the unlock service either.
func TestJobChecksBeforeLockID(t *testing.T) {
	t.Parallel()

	for _, caller := range []string{"bind-job-a", "bind-only-job-id", "bind-only-job-credential"} {
		for _, id := range []string{lockOne, "wrong-id"} {
			t.Run(caller+"/"+id, func(t *testing.T) {
				t.Parallel()

				units := newJobUnlocks(
					&passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil},
				)
				units.ws.Lock = workspace.Lock{
					LockedAt: units.ws.CreatedAt,
					ID:       lockOne,
					Holder:   "alice",
					Reason:   "",
					TokenID:  "",
					JobID:    "",
				}
				entries := newTestAudit()
				h := newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), entries)
				rec := do(h, "UNLOCK", unitPath, lockBody(id, "alice"), bearer(caller))
				if rec.Code != http.StatusForbidden || len(units.jobs) != 0 || !units.ws.Lock.Locked() {
					t.Fatalf("answer %d, jobs %q, lock %+v", rec.Code, units.jobs, units.ws.Lock)
				}
				checkForcedDenials(t, entries, 1)
			})
		}
	}
}

// changedLock lets the handler see the lock of the job, then refuses the
// release as the service does if another job has taken the lock.
type changedLock struct{ *fakeUnits }

func (changedLock) UnlockLock(context.Context, workspace.ID, string, string) (workspace.Workspace, error) {
	return workspace.Workspace{}, workspace.ErrLockTokenMismatch
}

func TestJobUnlockRefusedAfterTheRead(t *testing.T) {
	t.Parallel()
	units := changedLock{newFakeUnits(true)}
	units.ws.Lock = workspace.Lock{
		LockedAt: units.ws.CreatedAt,
		ID:       lockOne,
		Holder:   "alice",
		Reason:   "",
		TokenID:  "",
		JobID:    "job-a",
	}
	entries := newTestAudit()
	h := newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), entries)
	rec := do(h, "UNLOCK", unitPath, lockBody(lockOne, "alice"), bearer("bind-job-a"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), identity.JobTokenWriteText) {
		t.Fatalf("answer %d, want the job refusal: %s", rec.Code, rec.Body)
	}
	checkForcedDenials(t, entries, 1)
}
