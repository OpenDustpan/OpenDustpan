//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRunnerRefusesRevokedJoinAndRetiredKey checks both sides of enrollment.
// The runner uses a signed join and the production client loop.
func TestRunnerRefusesRevokedJoinAndRetiredKey(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			checkRunnerCredentials(t, env)
		})
	}
}

func checkRunnerCredentials(t *testing.T, env *e2e.Env) {
	t.Helper()

	poolID := makeLoopPool(t, env)
	rec := newLoopRecorder(t, env)
	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace
	pool := base + "/runner-pools/" + poolID
	change := func(name, path string) {
		t.Helper()
		env.APIStepA(t.Context(), t, e2e.APIStepSpec{
			UserAgent: loopAgent, Name: name, Method: http.MethodPost, Path: path,
			Body: "", Want: http.StatusNoContent, Scheme: "token", Check: nil,
		})
	}

	unknown := runner.JoinTokenPrefix + strings.Repeat("0", 64)
	missing := joinDenial{subject: "unverified-runner", reason: "token-unknown"}
	audit := runnerAuditCounts(t, env)
	resp, _ := sendLoopJoin(t, env, rec, poolID, unknown)
	checkJoinError(t, resp, http.StatusNotFound, protocol.ErrorNotFound, runner.ErrNotFound)
	audit.checkJoinRefusal(t, env)
	checkLoopMembers(t, env, pool)
	checkJoinDenials(t, env, missing)
	checkJoinedRunners(t, env)

	token := makeLoopToken(t, env, poolID)
	change("revoke the unused join token", pool+"/join-tokens/"+token.ID+"/revoke")
	view := joinView{env: env, tokens: []string{token.Token}}
	revoked := view.tokenRow(t, poolID, token.ID)
	audit = runnerAuditCounts(t, env)
	resp, _ = sendLoopJoin(t, env, rec, poolID, token.Token)
	checkJoinError(t, resp, http.StatusUnauthorized, protocol.ErrorTokenUsed, runner.ErrTokenUsed)
	audit.checkJoinRefusal(t, env)
	checkLoopMembers(t, env, pool)
	checkJoinDenials(t, env, joinDenial{subject: token.ID, reason: "token-used"}, missing)
	checkJoinedRunners(t, env)

	if revoked["revokedAt"] == "" || revoked["usedAt"] != "" || revoked["usedBy"] != "" ||
		!maps.Equal(revoked, view.tokenRow(t, poolID, token.ID)) {
		t.Fatal("refused join changed the revoked token or recorded its use")
	}
	rn := joinLoopRunner(t, env, rec, poolID)
	rec.runnerID = rn.id
	checkLoopMembers(t, env, pool, loopMember{ID: rn.id, Draining: false})
	path := base + "/runners/" + rn.id
	change("drain the runner", path+"/drain")
	checkLoopMembers(t, env, pool, loopMember{ID: rn.id, Draining: true})
	change("retire the runner", path+"/retire")
	checkLoopMembers(t, env, pool)

	if err := runClaimLoop(t, env, rn, rec); !errors.Is(err, client.ErrRetired) {
		t.Fatalf("retired loop = %v, want ErrRetired", err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	if len(rec.unsigned) != 0 || len(rec.works) != 0 || len(rec.refused) == 0 {
		t.Fatal("expected a signed refusal and no work after retirement")
	}
}

func runnerAuditEntries(t *testing.T, env *e2e.Env, scope string) []auditListItem {
	t.Helper()
	entries, err := fetchAuditEntries(t.Context(), env, scope)
	if err != nil {
		t.Fatal("cannot read runner audit")
	}
	return entries
}

type runnerAuditSize struct{ server, namespace int }

func runnerAuditCounts(t *testing.T, env *e2e.Env) runnerAuditSize {
	t.Helper()
	return runnerAuditSize{
		server:    len(runnerAuditEntries(t, env, "@server")),
		namespace: len(runnerAuditEntries(t, env, e2e.Namespace)),
	}
}

func (before runnerAuditSize) checkJoinRefusal(t *testing.T, env *e2e.Env) {
	t.Helper()
	after := runnerAuditCounts(t, env)
	if after.server != before.server+1 || after.namespace != before.namespace {
		t.Fatal("want only one server audit entry for the refused join")
	}
}

type joinDenial struct {
	subject, reason string
}

type joinSuccess struct {
	subject, pool, runner string
}

func checkJoinDenials(t *testing.T, env *e2e.Env, want ...joinDenial) {
	t.Helper()

	entries, err := fetchAuditEntries(t.Context(), env, "@server")
	if err != nil {
		t.Fatal("could not read server join audit entries")
	}

	var got []joinDenial
	for i := range entries {
		entry := &entries[i]
		if entry.Action == "runner:join" {
			t.Fatal("join audit recorded outside the namespace")
		}

		if entry.Action == "runner.join.refused" {
			if entry.Outcome != "denied" {
				t.Fatal("wrong join refusal outcome")
			}

			// The server appends the route to the reason.
			reason, ok := strings.CutSuffix(entry.Reason, " on POST "+protocol.PathJoin)
			if !ok {
				t.Fatal("unexpected join denial route")
			}
			got = append(got, joinDenial{subject: entry.Subject, reason: reason})
		}
	}

	if !slices.Equal(got, want) {
		t.Fatalf("join refusal audit count = %d, want %d with matching subjects and reasons", len(got), len(want))
	}
}

func checkJoinedRunners(t *testing.T, env *e2e.Env, want ...joinSuccess) {
	t.Helper()

	entries, err := fetchAuditEntries(t.Context(), env, e2e.Namespace)
	if err != nil {
		t.Fatal("could not read namespace join audit entries")
	}

	var got []joinSuccess
	for i := range entries {
		entry := &entries[i]
		if entry.Action == "runner.join.refused" {
			t.Fatal("join refusal recorded outside the server scope")
		}

		if entry.Action == "runner:join" {
			if entry.Outcome != "success" || joinChange(entry, "event") != "runner-joined" {
				t.Fatal("unexpected join audit event or outcome")
			}

			got = append(
				got,
				joinSuccess{subject: entry.Subject, pool: entry.ObjectID, runner: joinChange(entry, "runner")},
			)
		}
	}

	if !slices.Equal(got, want) {
		t.Fatalf("join audit count = %d, want %d with matching identities", len(got), len(want))
	}
}

func joinChange(entry *auditListItem, key string) string {
	for _, change := range entry.Changes {
		if change.Key == key {
			return change.New
		}
	}

	return ""
}

type loopMember struct {
	ID       string `json:"id"`
	Draining bool   `json:"draining"`
}

func checkLoopMembers(t *testing.T, env *e2e.Env, pool string, want ...loopMember) {
	t.Helper()

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: loopAgent,
		Name:      "list active runners",
		Method:    http.MethodGet,
		Path:      pool + "/runners",
		Body:      "",
		Want:      http.StatusOK,
		Scheme:    "token",
		Check: func(body string) error {
			var list struct {
				Runners []loopMember `json:"runners"`
			}
			if err := json.Unmarshal([]byte(body), &list); err != nil || list.Runners == nil {
				return fmt.Errorf("%w: missing runner list", errRunnerLoop)
			}
			if !slices.Equal(list.Runners, want) {
				return fmt.Errorf("%w: unexpected runner membership", errRunnerLoop)
			}

			return nil
		},
	})
}

// TestRunnerProgramCancelDrainRetire keeps the same process after a cancel.
// Drain must let its next plan finish and stop the process without a signal.
func TestRunnerProgramCancelDrainRetire(t *testing.T) {
	t.Parallel()

	runnerCancelDrainRetire(t, programRunners(t, e2e.OpenTofu()))
}

// TestMachineRunnerCancelDrainRetire drives the production loop in process
// with the launcher binary and OpenTofu.
func TestMachineRunnerCancelDrainRetire(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	runnerCancelDrainRetire(t, machineRunners)
}

func runnerCancelDrainRetire(t *testing.T, kind realRunnerKind) {
	t.Helper()

	runs := tofuRuns()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)
	cli, err := sharedFetcher(t).Install(ctx, runs.tool, runs.tool.Single())
	if err != nil {
		t.Fatalf("install OpenTofu: %v", err)
	}

	launcher := buildLauncherBinary(t)
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			pool := realRunSetup(t, env)
			runs.prepare(t, env)
			held := newHeldFile(t, runs.held(t))
			start := kind(t, env, &realRunnerParts{
				cli: cli, launcher: launcher, code: realRunCode(t, runs, held.server.URL), pool: pool,
			})
			host := start("host-1", nil)
			realRunCancels(t, env, runs, held, host)
			held.drain()
			drainAfterCancel(t, env, host, held, pool)
		})
	}
}

func drainAfterCancel(t *testing.T, env *e2e.Env, host realRunner, held *heldFile, pool string) {
	t.Helper()

	unit := tofuRuns().unit
	id := realRunStart(t, env, unit, "")
	held.waitForRequest(t, env, id)
	checkDrainPlan(t, env, id, "running", host.ID())

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace
	members := base + "/runner-pools/" + pool
	control := func(action string) {
		t.Helper()
		checkControlResponse(t, env, env.AdminToken(), controlRequest{
			path: base + "/runners/" + host.ID() + "/" + action,
			key:  "program-" + action, status: http.StatusNoContent, replay: false,
		})
	}
	control("drain")
	checkLoopMembers(t, env, members, loopMember{ID: host.ID(), Draining: true})
	next := realRunStart(t, env, unit, "")
	waitForDrainSignal(t, "a drain heartbeat with a claim", func() bool {
		return activeDrainHeartbeat(env)
	})
	held.release()
	realRunWait(t, env, id)
	checkDrainPlan(t, env, id, "succeeded", host.ID())
	err := waitForRunnerDrain(t, host)
	if err != nil {
		t.Fatalf("drained runner: %v", err)
	}

	doc := realRunRead(t, env, next)
	if doc.State != "dispatched" || len(doc.Phases) != 1 || doc.Phases[0].Claims != 0 {
		t.Fatal("the next plan must stay dispatched with no claim")
	}
	before := len(runnerAuditEntries(t, env, e2e.Namespace))
	control("retire")
	checkLoopMembers(t, env, members)
	checkRetirementAudit(t, env, pool, host.ID(), before)
}

// Stop would ask the runner to exit. First observe the end of the process
// or the decision of the in-process loop to exit.
func waitForRunnerDrain(t *testing.T, host realRunner) error {
	t.Helper()

	if program, ok := host.(*e2e.RunnerProgram); ok {
		return program.Wait()
	}

	waitForDrainSignal(t, "the loop to end on drain", func() bool {
		return strings.Contains(host.Output(), "the runner drains: the loop ends")
	})

	return host.Stop()
}
