package dustpan_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// ownUnlock returns the request that releases the lock of the lock style name,
// as the tool that took the lock sends it.
func ownUnlock(t *testing.T, e gateEnv, name string) gateReq {
	t.Helper()

	switch name {
	case "opentofu http backend":
		return tofuReq("UNLOCK", "web", `{"ID":"job-lock"}`)
	case "tfe declare":
		return gateReq{
			method: http.MethodPost, path: "/api/v2/workspaces/" + e.wsID + "/actions/unlock", body: "",
			scheme: schemeBearer, user: "",
		}
	default:
		t.Fatalf("no unlock for the lock style %q", name)

		return gateReq{method: "", path: "", body: "", scheme: "", user: ""}
	}
}

// TestJobReleasesItsOwnLock proves that a job releases the lock that it took,
// also after its phase changed and while a cancel of the job runs. OpenTofu
// sends the unlock last, so a refusal would leave the workspace locked.
func TestJobReleasesItsOwnLock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		after func(t *testing.T, e gateEnv)
	}{
		{"a plan phase", func(*testing.T, gateEnv) {}},
		{"a cancel of the plan phase", func(t *testing.T, e gateEnv) {
			t.Helper()
			e.jobs.update(t, "job-1", func(j *job.Job) { j.State = job.StateCanceling })
		}},
		{"the next phase", func(t *testing.T, e gateEnv) {
			t.Helper()
			e.setApplyPhase(t, "job-1")
		}},
		{"a cancel of the apply phase", func(t *testing.T, e gateEnv) {
			t.Helper()
			e.setApplyPhase(t, "job-1")
			e.jobs.update(t, "job-1", func(j *job.Job) { j.State = job.StateCanceling })
		}},
	} {
		for _, style := range lockedWrites() {
			t.Run(style.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				e := setupJobTokenStateGate(t)

				if status, body := e.send(t, e.token, style.lock(e)); status != http.StatusOK {
					t.Fatalf("lock = %d %s, want 200", status, body)
				}

				tc.after(t, e)

				if status, body := e.send(t, e.token, ownUnlock(t, e, style.name)); status != http.StatusOK {
					t.Fatalf("unlock = %d %s, want 200", status, body)
				}

				// The next lock proves that the workspace is free.
				e.adminLock(t)
			})
		}
	}
}

// TestAPersonReleasesTheLockOfAnEndedJob proves that the lock of a job that
// ended does not stay for ever. The token of the job releases nothing after the
// job ended. A person who may force-unlock releases the lock.
func TestAPersonReleasesTheLockOfAnEndedJob(t *testing.T) {
	t.Parallel()

	for _, style := range lockedWrites() {
		t.Run(style.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)

			if status, body := e.send(t, e.token, style.lock(e)); status != http.StatusOK {
				t.Fatalf("lock = %d %s, want 200", status, body)
			}

			e.jobs.update(t, "job-1", func(j *job.Job) { j.State = job.StateCanceled })

			if status, body := e.send(t, e.token, ownUnlock(t, e, style.name)); status < http.StatusBadRequest {
				t.Fatalf("unlock by an ended job = %d %s, want a refusal", status, body)
			}

			release := gateReq{
				method: http.MethodPost, path: "/api/v2/workspaces/" + e.wsID + "/actions/force-unlock", body: "",
				scheme: schemeBearer, user: "",
			}
			if status, body := e.send(t, adminToken, release); status != http.StatusOK {
				t.Fatalf("force-unlock by a person = %d %s, want 200", status, body)
			}

			e.adminLock(t)
		})
	}
}
