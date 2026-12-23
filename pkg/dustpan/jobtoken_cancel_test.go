package dustpan_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// cancelJob cancels job-1, age before the clock of the server: the job record and the
// record of its token hold the state canceling and the time of the cancel.
func (e gateEnv) cancelJob(t *testing.T, age time.Duration) {
	t.Helper()

	at := e.now.Add(-age)

	e.jobs.update(t, "job-1", func(j *job.Job) {
		j.State = job.StateCanceling
		j.StateChangedAt = at
	})

	m := e.jobMatch(t)
	m.Claim.JobState = job.StateCanceling
	m.Claim.JobStateChangedAt = at

	matches := maps.Clone(e.tokens.matches)
	matches[m.Token.Digest] = m
	e.tokens.matches = matches
}

// denied counts the denied entries of acme.
func (e gateEnv) denied(t *testing.T) int {
	t.Helper()

	return e.deniedIn(t, "acme")
}

// deniedIn counts the denied entries of the audit log scope.
func (e gateEnv) deniedIn(t *testing.T, scope namespace.Name) int {
	t.Helper()

	list, err := e.f.store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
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

// tfeReq is a request to the TFE-compatible API for the workspace of e.
func (e gateEnv) tfeReq(method, suffix string) gateReq {
	return gateReq{
		method: method, path: "/api/v2/workspaces/" + e.wsID + suffix, body: "", scheme: schemeBearer, user: "",
	}
}

// unlockOf returns the request that releases the lock of write.
func unlockOf(e gateEnv, write lockedWrite) gateReq {
	if write.name == "tfe declare" {
		return e.tfeReq(http.MethodPost, "/actions/unlock")
	}

	return tofuReq("UNLOCK", "web", `{"ID":"job-lock"}`)
}

// TestCanceledApplyWritesItsStateAndUnlocks proves that a canceled apply job writes
// state under its lock and releases the lock, until the longest grace after the
// cancel. After it the token authenticates nothing, and the state stays.
func TestCanceledApplyWritesItsStateAndUnlocks(t *testing.T) {
	t.Parallel()

	for _, tc := range lockedWrites() {
		for _, limit := range []struct {
			name string
			age  time.Duration
			live bool
		}{
			{"at once", 0, true},
			{"at the end of the grace", runner.SessionCancelBound, true},
			{"after the grace", runner.SessionCancelBound + time.Second, false},
		} {
			t.Run(tc.name+"/"+limit.name, func(t *testing.T) {
				t.Parallel()

				e := setupJobTokenStateGate(t)
				e.setApplyPhase(t, "job-1")

				if status, body := e.send(t, e.token, tc.lock(e)); status != http.StatusOK {
					t.Fatalf("lock = %d %s, want 200", status, body)
				}

				if !limit.live {
					checkEndedToken(t, e, tc, limit.age)

					return
				}

				checkLastWrite(t, e, tc, limit.age)
			})
		}
	}
}

// checkLastWrite cancels the job of e with the age age, and checks that the token
// writes and unlocks.
func checkLastWrite(t *testing.T, e gateEnv, tc lockedWrite, age time.Duration) {
	t.Helper()

	e.cancelJob(t, age)

	if status, body := e.send(t, e.token, tc.write(e)); status != tc.written {
		t.Fatalf("write = %d %s, want %d", status, body, tc.written)
	}

	if status, body := e.send(t, e.token, unlockOf(e, tc)); status != http.StatusOK {
		t.Fatalf("unlock = %d %s, want 200", status, body)
	}
}

// checkEndedToken cancels the job of e with the age age, and checks that the token
// neither writes nor unlocks.
func checkEndedToken(t *testing.T, e gateEnv, tc lockedWrite, age time.Duration) {
	t.Helper()

	before := e.currentVersion(t)
	e.cancelJob(t, age)

	for name, req := range map[string]gateReq{"write": tc.write(e), "unlock": unlockOf(e, tc)} {
		if status, body := e.send(t, e.token, req); status != http.StatusUnauthorized {
			t.Errorf("%s = %d %s, want 401", name, status, body)
		}
	}

	if after := e.currentVersion(t); after != before {
		t.Errorf("current version = %s, want %s", after, before)
	}
}

// TestCanceledPlanUnlocksAndWritesNothing proves that a canceled plan job releases
// its lock and writes no state.
func TestCanceledPlanUnlocksAndWritesNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range lockedWrites() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			before := e.currentVersion(t)

			if status, body := e.send(t, e.token, tc.lock(e)); status != http.StatusOK {
				t.Fatalf("lock = %d %s, want 200", status, body)
			}

			e.cancelJob(t, 0)

			status, body := e.send(t, e.token, tc.write(e))
			checkGateAnswer(t, status, body, http.StatusForbidden)

			if after := e.currentVersion(t); after != before {
				t.Errorf("current version = %s, want %s", after, before)
			}

			if status, body = e.send(t, e.token, unlockOf(e, tc)); status != http.StatusOK {
				t.Fatalf("unlock = %d %s, want 200", status, body)
			}
		})
	}
}

// TestCanceledJobDoesNothingElse sends each other request of a job token after the
// cancel, with an authorizer that allows everything and every override on. Each one
// is refused with a denied entry.
func TestCanceledJobDoesNothingElse(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// locked reports whether an administrator holds the lock.
		locked bool
		req    func(e gateEnv) gateReq
	}{
		{"a new lock", false, func(gateEnv) gateReq { return tofuReq("LOCK", "web", `{"ID":"new-lock"}`) }},
		{"a new lock through the TFE API", false, func(e gateEnv) gateReq {
			return e.tfeReq(http.MethodPost, "/actions/lock")
		}},
		{"a read of the state", false, func(gateEnv) gateReq { return tofuReq(http.MethodGet, "web", "") }},
		{"a read of the workspace", false, func(e gateEnv) gateReq { return e.tfeReq(http.MethodGet, "") }},
		{"a read of the current state", false, func(e gateEnv) gateReq {
			return e.tfeReq(http.MethodGet, "/current-state-version")
		}},
		{"a read of the outputs", false, func(e gateEnv) gateReq {
			return e.tfeReq(http.MethodGet, "/current-state-version-outputs")
		}},
		{"a list of the units", false, func(gateEnv) gateReq {
			return gateReq{
				method: http.MethodGet, path: "/api/v2/organizations/acme/workspaces/web", body: "",
				scheme: schemeBearer, user: "",
			}
		}},
		{"a write with no lock", false, func(gateEnv) gateReq { return tofuReq(http.MethodPost, "web", gateState) }},
		{"a forced unlock", true, func(gateEnv) gateReq { return tofuReq("UNLOCK", "web", `{"ID":"admin-lock"}`) }},
		{"a forced unlock through the TFE API", true, func(e gateEnv) gateReq {
			return e.tfeReq(http.MethodPost, "/actions/force-unlock")
		}},
		{"a write of another workspace", false, func(gateEnv) gateReq {
			return tofuReq(http.MethodPost, "other?ID=x", gateState)
		}},
		{"an unlock of another workspace", false, func(gateEnv) gateReq { return tofuReq("UNLOCK", "other", `{"ID":"x"}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.seedWorkspace(t, "other")
			e.setApplyPhase(t, "job-1")

			if tc.locked {
				e.adminLock(t)
			}

			before, denied := e.currentVersion(t), e.denied(t)

			e.cancelJob(t, 0)

			status, body := e.send(t, e.token, tc.req(e))
			if status != http.StatusForbidden && status != http.StatusNotFound {
				t.Fatalf("answer = %d %s, want 403 or 404", status, body)
			}

			if after := e.currentVersion(t); after != before {
				t.Errorf("current version = %s, want %s", after, before)
			}

			if got := e.denied(t); got != denied+1 {
				t.Errorf("denied entries = %d, want %d", got, denied+1)
			}
		})
	}
}

// TestCanceledJobReadsNothingAtTheStartOfATool sends the reads that OpenTofu and the
// Pulumi CLI make at their start through the whole chain of the server. A job that runs
// gets each answer. After the cancel, each one is refused with a denied entry.
func TestCanceledJobReadsNothingAtTheStartOfATool(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, path, scheme string
		scope              namespace.Name
		refused            int
	}{
		{
			"the entitlements", "/api/v2/organizations/acme/entitlement-set", schemeBearer, "acme",
			http.StatusNotFound,
		},
		{"the user", "/api/user", schemeToken, audit.ServerScope, http.StatusForbidden},
		{
			"the default organization", "/api/user/organizations/default", schemeToken, audit.ServerScope,
			http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			req := gateReq{method: http.MethodGet, path: tc.path, body: "", scheme: tc.scheme, user: ""}

			if status, body := e.send(t, e.token, req); status != http.StatusOK {
				t.Fatalf("answer of a job that runs = %d %s, want 200", status, body)
			}

			denied := e.deniedIn(t, tc.scope)

			e.cancelJob(t, 0)

			if status, body := e.send(t, e.token, req); status != tc.refused {
				t.Fatalf("answer of a canceling job = %d %s, want %d", status, body, tc.refused)
			}

			if got := e.deniedIn(t, tc.scope); got != denied+1 {
				t.Errorf("denied entries = %d, want %d", got, denied+1)
			}
		})
	}
}

// TestCanceledJobDeclaresNoStateWithoutItsLock proves that a canceled apply job gets a
// conflict for a declare with no lock, and that the state stays.
func TestCanceledJobDeclaresNoStateWithoutItsLock(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.setApplyPhase(t, "job-1")
	before := e.currentVersion(t)
	e.cancelJob(t, 0)

	status, body := e.send(t, e.token, lockedWrites()[1].write(e))
	if status != http.StatusConflict {
		t.Fatalf("declare = %d %s, want 409", status, body)
	}

	if after := e.currentVersion(t); after != before {
		t.Errorf("current version = %s, want %s", after, before)
	}
}

// TestCanceledJobStartsNoPulumiUpdate proves that the token of a canceled job creates
// no update of its stack, and that a started update of its stack does not start.
func TestCanceledJobStartsNoPulumiUpdate(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"/update", "/preview", "/refresh", "/destroy"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.bindJobToStack(t)
			e.setApplyPhase(t, "job-1")

			id := createPulumiUpdate(t, e.f, "/api/stacks/acme/web/prod"+kind)
			e.cancelJob(t, 0)

			// Each kind of update starts at the same route.
			for _, suffix := range []string{kind, "/update/" + id} {
				status, body := e.send(t, e.token, pulumiReq(http.MethodPost, suffix, `{}`))
				if status != http.StatusForbidden {
					t.Errorf("POST %s = %d %s, want 403", suffix, status, body)
				}
			}
		})
	}
}

// setApplyStep gives the apply phase of job-1 one step that ended at the time
// ended, or that runs when ended is the zero time.
func (e gateEnv) setApplyStep(t *testing.T, ended time.Time) {
	t.Helper()

	e.jobs.update(t, "job-1", func(j *job.Job) {
		var step job.StepRecord

		step.Name, step.Token, step.StartedAt, step.FinishedAt = "apply", 1, e.now.Add(-time.Hour), ended

		j.Phases[1].Steps = []job.StepRecord{step}
	})
}

// encryptCase is one request of job-1 after its cancel.
type encryptCase struct {
	name    string
	prepare func(t *testing.T, e gateEnv)
	age     time.Duration
	suffix  string
	status  int
}

func encryptCases() []encryptCase {
	running := func(t *testing.T, e gateEnv) {
		t.Helper()
		e.setApplyStep(t, time.Time{})
	}

	return []encryptCase{
		{"a running step", running, 0, "prod/encrypt", http.StatusOK},
		{"a batch of a running step", running, 0, "prod/batch-encrypt", http.StatusOK},
		{"at the end of the grace", running, runner.SessionCancelBound, "prod/encrypt", http.StatusOK},
		{
			"after the grace", running, runner.SessionCancelBound + time.Second,
			"prod/encrypt", http.StatusUnauthorized,
		},
		{"another stack", running, 0, "dev/encrypt", http.StatusForbidden},
		{"decrypt", running, 0, "prod/decrypt", http.StatusForbidden},
		{"a batch decrypt", running, 0, "prod/batch-decrypt", http.StatusForbidden},
		{"a step that ended", func(t *testing.T, e gateEnv) {
			t.Helper()
			e.setApplyStep(t, e.now)
		}, 0, "prod/encrypt", http.StatusForbidden},
		{"no step", func(t *testing.T, _ gateEnv) { t.Helper() }, 0, "prod/encrypt", http.StatusForbidden},
		{"a plan phase", func(t *testing.T, e gateEnv) {
			t.Helper()
			e.setApplyStep(t, time.Time{})
			e.jobs.update(t, "job-1", func(j *job.Job) {
				j.Phases[0].Steps, j.Phases[1].Steps, j.Current = j.Phases[1].Steps, nil, 0
			})
		}, 0, "prod/encrypt", http.StatusForbidden},
	}
}

// TestCanceledApplyEncryptsForItsStack sends requests for secrets with the token of a
// canceled job through the whole server. Only the encryption for the stack of the job
// passes, while its apply step runs and the grace did not pass.
func TestCanceledApplyEncryptsForItsStack(t *testing.T) {
	t.Parallel()

	for _, tc := range encryptCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.bindJobToStack(t)
			e.setApplyPhase(t, "job-1")
			mustDo(t, e.f, call{
				method: http.MethodPost, path: "/api/stacks/acme/web", body: `{"stackName":"dev"}`,
			}, http.StatusOK)
			tc.prepare(t, e)
			e.cancelJob(t, tc.age)

			before := e.denied(t)

			status, body := e.send(t, e.token, encryptReq(tc.suffix))
			if status != tc.status {
				t.Fatalf("POST %s = %d %s, want %d", tc.suffix, status, body, tc.status)
			}

			if refused := status == http.StatusForbidden; refused != (e.denied(t) > before) {
				t.Errorf("a denied entry = %v, want %v", !refused, refused)
			}
		})
	}
}

// TestEndedJobEncryptsNothing proves that a confirmed end stops the encryption at once,
// also when the record of the step has no end.
func TestEndedJobEncryptsNothing(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")
	e.setApplyStep(t, time.Time{})
	e.cancelJob(t, 0)
	e.jobs.update(t, "job-1", func(j *job.Job) { j.State = job.StateCanceled })

	status, body := e.send(t, e.token, encryptReq("prod/encrypt"))
	if status != http.StatusForbidden && status != http.StatusUnauthorized {
		t.Fatalf("encrypt = %d %s, want a refusal", status, body)
	}
}

// encryptReq returns a request to a secrets route of the project acme/web, with a body
// that is valid for the route.
func encryptReq(suffix string) gateReq {
	_, route, _ := strings.Cut(suffix, "/")

	return gateReq{
		method: http.MethodPost, path: "/api/stacks/acme/web/" + suffix, scheme: schemeToken, user: "",
		body: map[string]string{
			"encrypt": `{"plaintext":"aGk="}`, "batch-encrypt": `{"plaintexts":["aGk="]}`,
			"decrypt": `{"ciphertext":"aGk="}`, "batch-decrypt": `{"ciphertexts":["aGk="]}`,
		}[route],
	}
}

// foreignLock is a lock of acme/web that alice holds, the person who started job-1, and
// that job-1 did not take.
type foreignLock struct {
	name string
	// take takes the lock with the ID job-lock, or with an ID that the server gives.
	take func(t *testing.T, e gateEnv)
}

func foreignLocks() []foreignLock {
	byOtherJob := func(style lockedWrite) func(t *testing.T, e gateEnv) {
		return func(t *testing.T, e gateEnv) {
			t.Helper()

			if status, body := e.send(t, e.addJobToken(t, "job-3"), style.lock(e)); status != http.StatusOK {
				t.Fatalf("lock of job-3 = %d %s, want 200", status, body)
			}
		}
	}

	return []foreignLock{
		{"the lock of the person", func(t *testing.T, e gateEnv) {
			t.Helper()

			// An HTTP lock of a person records no token and no job.
			w, err := e.f.store.GetWorkspaceByID(t.Context(), workspace.ID(e.wsID))
			if err != nil {
				t.Fatalf("read the workspace: %v", err)
			}

			w.Revision++
			w.Lock = workspace.Lock{
				LockedAt: e.now, ID: "job-lock", Holder: "alice", Reason: "", TokenID: "", JobID: "",
			}

			if err = e.f.store.SaveWorkspace(t.Context(), w, e.fence(t)); err != nil {
				t.Fatalf("lock of alice: %v", err)
			}
		}},
		{"the HTTP lock of another job", byOtherJob(lockedWrites()[0])},
		{"the TFE lock of another job", byOtherJob(lockedWrites()[1])},
	}
}

// lockID returns the ID of the current lock of acme/web.
func (e gateEnv) lockID(t *testing.T) string {
	t.Helper()

	w, err := e.f.store.GetWorkspaceByID(t.Context(), workspace.ID(e.wsID))
	if err != nil {
		t.Fatalf("read the workspace: %v", err)
	}

	return w.Lock.ID
}

// TestAJobUsesOnlyItsOwnLock sends each write and each unlock of a job under a lock that
// the same person holds and that the job did not take, before and after a cancel. The
// state and the lock stay, and each refusal has a denied entry.
func TestAJobUsesOnlyItsOwnLock(t *testing.T) {
	t.Parallel()

	calls := map[string]func(e gateEnv, held string) gateReq{
		"write": func(_ gateEnv, held string) gateReq {
			return tofuReq(http.MethodPost, "web?ID="+url.QueryEscape(held), gateState)
		},
		"declare":    func(e gateEnv, _ string) gateReq { return lockedWrites()[1].write(e) },
		"unlock":     func(_ gateEnv, held string) gateReq { return tofuReq("UNLOCK", "web", `{"ID":"`+held+`"}`) },
		"tfe unlock": func(e gateEnv, _ string) gateReq { return e.tfeReq(http.MethodPost, "/actions/unlock") },
	}

	for _, lock := range foreignLocks() {
		for name, call := range calls {
			for _, canceled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/canceled %t", lock.name, name, canceled), func(t *testing.T) {
					t.Parallel()

					e := setupJobTokenStateGate(t)
					e.setApplyPhase(t, "job-1")
					lock.take(t, e)

					if canceled {
						e.cancelJob(t, 0)
					}

					checkForeignLockStays(t, e, call(e, e.lockID(t)))
				})
			}
		}
	}
}

// checkForeignLockStays sends req with the token of job-1, and wants a refusal with one
// denied entry, the same state and the same lock.
func checkForeignLockStays(t *testing.T, e gateEnv, req gateReq) {
	t.Helper()

	before, held, denied := e.currentVersion(t), e.lockID(t), e.denied(t)

	if status, body := e.send(t, e.token, req); status < http.StatusBadRequest {
		t.Errorf("answer = %d %s, want a refusal", status, body)
	}

	if got := e.denied(t); got != denied+1 {
		t.Errorf("denied entries = %d, want %d", got, denied+1)
	}

	if after := e.currentVersion(t); after != before {
		t.Errorf("current version = %s, want %s", after, before)
	}

	if after := e.lockID(t); after != held {
		t.Errorf("lock = %q, want %q", after, held)
	}
}

// declaredVersion is the data of the answer to a declared state version.
type declaredVersion struct {
	Attributes map[string]any `json:"attributes"`
}

// declareUpload declares the state gateState with the token of job-1, and returns the
// path of the upload URL.
func (e gateEnv) declareUpload(t *testing.T) string {
	t.Helper()

	// The TFE wire format declares the MD5 of the state.
	sum := blob.DigestBytes([]byte(gateState)).MD5

	req := e.tfeReq(http.MethodPost, "/state-versions")
	req.body = `{"data":{"type":"state-versions","attributes":{"serial":2,"lineage":"l1","md5":"` +
		hex.EncodeToString(sum[:]) + `"}}}`

	status, body := e.send(t, e.token, req)
	if status != http.StatusCreated {
		t.Fatalf("declare = %d %s, want 201", status, body)
	}

	var doc struct {
		Data declaredVersion `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the declare: %v", err)
	}

	raw, ok := doc.Data.Attributes["hosted-state-upload-url"].(string)
	if !ok {
		t.Fatalf("the declare holds no upload URL: %s", body)
	}

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse the upload URL: %v", err)
	}

	return u.RequestURI()
}

// TestTheUploadURLOfACanceledJobEndsWithItsGrace proves that a version that the job
// declared in time takes no state after the grace. The upload URL carries no job token,
// so only the job of the version can stop the upload.
func TestTheUploadURLOfACanceledJobEndsWithItsGrace(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		age    time.Duration
		status int
		denied int
	}{
		{"in the grace", time.Minute, http.StatusOK, 0},
		{"after the grace", runner.SessionCancelBound + time.Second, http.StatusForbidden, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.setApplyPhase(t, "job-1")

			if status, body := e.send(t, e.token, lockedWrites()[1].lock(e)); status != http.StatusOK {
				t.Fatalf("lock = %d %s, want 200", status, body)
			}

			upload := gateReq{
				method: http.MethodPut,
				path:   e.declareUpload(t),
				body:   gateState,
				scheme: schemeBearer,
				user:   "",
			}
			before, denied := e.currentVersion(t), e.denied(t)

			e.cancelJob(t, tc.age)

			if status, body := e.send(t, "no-token", upload); status != tc.status {
				t.Fatalf("upload = %d %s, want %d", status, body, tc.status)
			}

			if changed := e.currentVersion(t) != before; changed != (tc.status == http.StatusOK) {
				t.Errorf("the state changed = %t", changed)
			}

			if got := e.denied(t) - denied; got != tc.denied {
				t.Errorf("denied entries = %d, want %d", got, tc.denied)
			}
		})
	}
}
