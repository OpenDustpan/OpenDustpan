package dustpan_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// lockedWrite is one write of state through a real route, by a caller that
// holds the lock. lock takes the lock and write writes under it.
type lockedWrite struct {
	name    string
	lock    func(e gateEnv) gateReq
	write   func(e gateEnv) gateReq
	written int
}

func lockedWrites() []lockedWrite {
	return []lockedWrite{
		{
			name: "opentofu http backend",
			lock: func(gateEnv) gateReq { return tofuReq("LOCK", "web", `{"ID":"job-lock"}`) },
			write: func(gateEnv) gateReq {
				return tofuReq(http.MethodPost, "web?ID=job-lock", gateState)
			},
			written: http.StatusOK,
		},
		{
			name: "tfe declare",
			lock: func(e gateEnv) gateReq {
				return gateReq{
					method: http.MethodPost, path: "/api/v2/workspaces/" + e.wsID + "/actions/lock", body: "",
					scheme: schemeBearer, user: "",
				}
			},
			write: func(e gateEnv) gateReq {
				return gateReq{
					method: http.MethodPost, path: "/api/v2/workspaces/" + e.wsID + "/state-versions",
					body: `{"data":{"type":"state-versions","attributes":{"serial":2,"lineage":"l1",` +
						`"md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`,
					scheme: schemeBearer, user: "",
				}
			},
			written: http.StatusCreated,
		},
	}
}

// deniedStateWrites counts the denied unit:write entries of acme.
func (e gateEnv) deniedStateWrites(t *testing.T) int {
	t.Helper()

	list, err := e.f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range list.Entries {
		if list.Entries[i].Action == string(identity.ActionUnitWrite) &&
			list.Entries[i].Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	return denied
}

// currentVersion reads the ID of the current state version of acme/web.
func (e gateEnv) currentVersion(t *testing.T) string {
	t.Helper()

	return e.dataID(t, "/api/v2/workspaces/"+e.wsID+"/current-state-version")
}

// TestJobTokenPlanPhaseWritesNoStateUnderItsLock takes the lock with the job
// token of a plan phase, which the job model allows, and then writes state
// under that lock. The write answers 403 with one denied audit entry, and the
// current state stays.
func TestJobTokenPlanPhaseWritesNoStateUnderItsLock(t *testing.T) {
	t.Parallel()

	for _, tc := range lockedWrites() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			before := e.currentVersion(t)

			if status, body := e.send(t, e.token, tc.lock(e)); status != http.StatusOK {
				t.Fatalf("lock = %d %s, want 200", status, body)
			}

			status, body := e.send(t, e.token, tc.write(e))
			checkGateAnswer(t, status, body, http.StatusForbidden)

			if got := e.deniedStateWrites(t); got != 1 {
				t.Errorf("denied unit:write entries = %d, want 1", got)
			}

			if after := e.currentVersion(t); after != before {
				t.Errorf("current version = %s, want %s", after, before)
			}
		})
	}
}

// TestJobTokenApplyPhaseWritesStateUnderItsLock proves that a job writes state
// under its lock after it passed change.apply, and also while a cancel of the
// job runs, so that an apply that stops keeps the state of its resources.
func TestJobTokenApplyPhaseWritesStateUnderItsLock(t *testing.T) {
	t.Parallel()

	for _, tc := range lockedWrites() {
		for _, state := range []job.State{job.StateRunning, job.StateCanceling} {
			t.Run(tc.name+"/"+string(state), func(t *testing.T) {
				t.Parallel()

				e := setupJobTokenStateGate(t)
				e.setApplyPhase(t, "job-1")

				if status, body := e.send(t, e.token, tc.lock(e)); status != http.StatusOK {
					t.Fatalf("lock = %d %s, want 200", status, body)
				}

				e.jobs.update(t, "job-1", func(j *job.Job) { j.State = state })

				status, body := e.send(t, e.token, tc.write(e))
				checkGateAnswer(t, status, body, tc.written)
			})
		}
	}
}

// TestJobTokenThatReturnsToAPlanPhaseWritesNoState proves that the server
// reads the phase at each write and not at the lock.
func TestJobTokenThatReturnsToAPlanPhaseWritesNoState(t *testing.T) {
	t.Parallel()

	for _, tc := range lockedWrites() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.setApplyPhase(t, "job-1")

			if status, body := e.send(t, e.token, tc.lock(e)); status != http.StatusOK {
				t.Fatalf("lock = %d %s, want 200", status, body)
			}

			e.setPhase(t, "job-1", 0)

			status, body := e.send(t, e.token, tc.write(e))
			checkGateAnswer(t, status, body, http.StatusForbidden)
		})
	}
}

// TestAnotherJobWritesNoStateUnderAJobLock takes the lock through the HTTP
// backend with the job token of job-1, and writes state with the job token of
// job-2. One person started both jobs, so both tokens have the subject that
// holds the lock, and job-2 names the lock ID. Each API refuses the write as a
// lock conflict with one denied audit entry, also after job-1 ended, and the
// current state stays. It fails when the lock does not store job-1.
func TestAnotherJobWritesNoStateUnderAJobLock(t *testing.T) {
	t.Parallel()

	refused := map[string]int{"opentofu http backend": http.StatusLocked, "tfe declare": http.StatusConflict}

	for _, tc := range lockedWrites() {
		for _, state := range []job.State{job.StateRunning, job.StateFailed} {
			t.Run(tc.name+"/job-1 "+string(state), func(t *testing.T) {
				t.Parallel()
				checkAnotherJobRefused(t, tc, state, refused[tc.name])
			})
		}
	}
}

// checkAnotherJobRefused locks acme/web as job-1, puts job-1 in state and
// proves that the write tc of job-2 answers want, with one denied audit entry,
// and leaves the current state.
func checkAnotherJobRefused(t *testing.T, tc lockedWrite, state job.State, want int) {
	t.Helper()

	e := setupJobTokenStateGate(t)
	e.setApplyPhase(t, "job-1")

	other := e.addJobToken(t, "job-2")
	before := e.currentVersion(t)

	if status, body := e.send(t, e.token, tofuReq("LOCK", "web", `{"ID":"job-lock"}`)); status != http.StatusOK {
		t.Fatalf("lock = %d %s, want 200", status, body)
	}

	e.jobs.update(t, "job-1", func(j *job.Job) { j.State = state })

	if status, body := e.send(t, other, tc.write(e)); status != want {
		t.Errorf("write of job-2 = %d %s, want %d", status, body, want)
	}

	if got := e.deniedStateWrites(t); got != 1 {
		t.Errorf("denied unit:write entries = %d, want 1", got)
	}

	if after := e.currentVersion(t); after != before {
		t.Errorf("current version = %s, want %s", after, before)
	}
}

// TestJobRunThroughTheHTTPBackend sends the requests of one apply of OpenTofu
// with a job token, with the LOCK and the UNLOCK that OpenTofu repeats when an
// answer is lost. Each one succeeds, and the workspace is free at the end.
func TestJobRunThroughTheHTTPBackend(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.setApplyPhase(t, "job-1")

	const lockBody = `{"ID":"job-lock"}`

	for _, r := range []gateReq{
		tofuReq("LOCK", "web", lockBody),
		tofuReq("LOCK", "web", lockBody),
		tofuReq(http.MethodGet, "web", ""),
		tofuReq(http.MethodPost, "web?ID=job-lock", gateState),
		tofuReq(http.MethodPost, "web?ID=job-lock", strings.Replace(gateState, `"serial":2`, `"serial":3`, 1)),
		tofuReq("UNLOCK", "web", lockBody),
		tofuReq("UNLOCK", "web", lockBody),
		tofuReq("LOCK", "web", `{"ID":"next-lock"}`),
	} {
		if status, body := e.send(t, e.token, r); status != http.StatusOK {
			t.Fatalf("%s %s = %d %s, want 200", r.method, r.path, status, body)
		}
	}
}

// deniedEntries counts the denied entries of acme for each action.
func (e gateEnv) deniedEntries(t *testing.T) int {
	t.Helper()

	list, err := e.f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range list.Entries {
		if list.Entries[i].Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	return denied
}

// lockAction is a POST of the lock action name of the TFE-compatible API.
func (e gateEnv) lockAction(name string) gateReq {
	return gateReq{
		method: http.MethodPost, path: "/api/v2/workspaces/" + e.wsID + "/actions/" + name, body: "",
		scheme: schemeBearer, user: "",
	}
}

// TestAnotherJobNeverEndsAJobLock sends the attack of a second job of the same
// person. The refused LOCK tells job-2 the lock ID of job-1. Job-2 then repeats
// the LOCK with this ID and ends the lock by each route. Each request gets the
// lock conflict, and each release one denied entry. Job-1 then writes its state
// and ends its own lock. It fails when a release or a repeated LOCK does not
// compare the job.
func TestAnotherJobNeverEndsAJobLock(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.setApplyPhase(t, "job-1")

	other := e.addJobToken(t, "job-other")

	const held = `{"ID":"job-lock"}`

	if status, body := e.send(t, e.token, tofuReq("LOCK", "web", held)); status != http.StatusOK {
		t.Fatalf("lock of job-1 = %d %s, want 200", status, body)
	}

	status, body := e.send(t, other, tofuReq("LOCK", "web", `{"ID":"other-lock"}`))
	if status != http.StatusLocked || !strings.Contains(body, "job-lock") {
		t.Fatalf("lock of job-2 = %d %s, want 423 with the lock ID", status, body)
	}

	for _, tc := range []struct {
		name         string
		req          gateReq
		want, denied int
	}{
		{name: "repeated LOCK", req: tofuReq("LOCK", "web", held), want: http.StatusLocked, denied: 0},
		{name: "UNLOCK", req: tofuReq("UNLOCK", "web", held), want: http.StatusConflict, denied: 1},
		{name: "tfe unlock", req: e.lockAction("unlock"), want: http.StatusConflict, denied: 1},
		{name: "tfe force-unlock", req: e.lockAction("force-unlock"), want: http.StatusConflict, denied: 1},
	} {
		before := e.deniedEntries(t)

		if status, body = e.send(t, other, tc.req); status != tc.want {
			t.Errorf("%s of job-2 = %d %s, want %d", tc.name, status, body, tc.want)
		}

		if got := e.deniedEntries(t) - before; got != tc.denied {
			t.Errorf("%s of job-2 writes %d denied entries, want %d", tc.name, got, tc.denied)
		}
	}

	for _, r := range []gateReq{
		tofuReq(http.MethodPost, "web?ID=job-lock", gateState), tofuReq("UNLOCK", "web", held),
	} {
		if status, body = e.send(t, e.token, r); status != http.StatusOK {
			t.Fatalf("%s of job-1 = %d %s, want 200", r.method, status, body)
		}
	}
}

// TestAPersonEndsAJobLockByItsID proves that the way out of a person stays: the
// administrator, who does not hold the lock of the job, ends it by its ID.
func TestAPersonEndsAJobLockByItsID(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.setApplyPhase(t, "job-1")

	const held = `{"ID":"job-lock"}`

	if status, body := e.send(t, e.token, tofuReq("LOCK", "web", held)); status != http.StatusOK {
		t.Fatalf("lock = %d %s, want 200", status, body)
	}

	if status, body := tofuDoPath(t, e.f, "UNLOCK", "/tofu/state/acme/web", held); status != http.StatusOK {
		t.Fatalf("unlock by a person = %d %s, want 200", status, body)
	}
}

// TestAJobNeverEndsTheLockOfAnotherPerson sends each release of a job for a
// lock that the administrator holds and that names no job. The grant of the job
// has unit:write-forced and both switches are on. In the plan phase and in the
// apply phase each release gets the lock conflict with the holder and the way
// out, and one denied entry. A refused LOCK shows this holder to the job before,
// so the answer tells it nothing new. The lock stays, and the administrator
// ends it. It fails when a release lets a job end a lock that names no job.
func TestAJobNeverEndsTheLockOfAnotherPerson(t *testing.T) {
	t.Parallel()

	for _, apply := range []bool{false, true} {
		t.Run(fmt.Sprintf("apply phase %t", apply), func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			if apply {
				e.setApplyPhase(t, "job-1")
			}

			e.adminLock(t)

			holder := e.lockHolderShownToAJob(t)

			for _, r := range []gateReq{
				tofuReq("UNLOCK", "web", `{"ID":"admin-lock"}`), e.lockAction("unlock"), e.lockAction("force-unlock"),
			} {
				e.checkJobReleaseRefused(t, r, holder)
			}

			if after := e.lockHolderShownToAJob(t); after != holder {
				t.Errorf("holder = %s, want %s", after, holder)
			}

			status, body := tofuDoPath(t, e.f, "UNLOCK", "/tofu/state/acme/web", `{"ID":"admin-lock"}`)
			if status != http.StatusOK {
				t.Fatalf("unlock by the administrator = %d %s, want 200", status, body)
			}
		})
	}
}

// checkJobReleaseRefused sends the release r with the token of the job. It
// checks the 409 with the holder and the way out, and the one denied entry.
func (e gateEnv) checkJobReleaseRefused(t *testing.T, r gateReq, holder string) {
	t.Helper()

	before := e.deniedEntries(t)

	status, body := e.send(t, e.token, r)
	if status != http.StatusConflict || !strings.Contains(body, holder) ||
		!strings.Contains(body, tofuunit.JobUnlockText) {
		t.Errorf("%s %s = %d %s, want 409 with the holder %s and the way out",
			r.method, r.path, status, body, holder)
	}

	if got := e.deniedEntries(t) - before; got != 1 {
		t.Errorf("%s %s writes %d denied entries, want 1", r.method, r.path, got)
	}
}

// lockHolderShownToAJob sends a LOCK of the job for the workspace that the
// administrator locked, and returns the holder that the 423 names.
func (e gateEnv) lockHolderShownToAJob(t *testing.T) string {
	t.Helper()

	status, body := e.send(t, e.token, tofuReq("LOCK", "web", `{"ID":"job-lock"}`))

	var info map[string]any

	if err := json.Unmarshal([]byte(body), &info); err != nil {
		t.Fatalf("lock info %s: %v", body, err)
	}

	who, ok := info["Who"].(string)
	if status != http.StatusLocked || info["ID"] != "admin-lock" || !ok || who == "" {
		t.Fatalf("lock of the job = %d %s, want 423 with the lock and its holder", status, body)
	}

	return who
}
