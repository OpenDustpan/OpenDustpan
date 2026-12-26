package dustpan_test

import (
	"net/http"
	"testing"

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
