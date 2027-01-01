//go:build e2e

package e2e_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// pulumiFreezeText is freezeMessage as a refusal of a Pulumi write shows it.
const pulumiFreezeText = "Writes to pulumi are frozen for the e2e check."

// pulumiGateRun holds what the steps of the Pulumi state.write scenario share.
type pulumiGateRun struct {
	t   *testing.T
	env *e2e.Env
	org string
}

// scope returns the unit scope of the Pulumi stack name in the e2e project.
func (g *pulumiGateRun) scope(name string) gate.Scope {
	g.t.Helper()

	s, err := gate.UnitScope(namespace.Name(g.org), "pulumi", e2e.Project+"/"+name)
	if err != nil {
		g.t.Fatalf("unit scope: %v", err)
	}

	return s
}

// qualified returns the name of the stack as the Pulumi CLI reads it.
func (g *pulumiGateRun) qualified(name string) string {
	return fmt.Sprintf("%s/%s/%s", g.org, e2e.Project, name)
}

// put saves a gate of the stack name at state.write for the operation kind
// op, with the outcome, in enforce mode.
func (g *pulumiGateRun) put(name, op string, outcome gate.Outcome) gate.ID {
	g.t.Helper()

	return g.putMode(name, op, outcome, gate.ModeEnforce)
}

// putMode saves the gate of put in the given mode.
func (g *pulumiGateRun) putMode(name, op string, outcome gate.Outcome, mode gate.Mode) gate.ID {
	return g.putGate(name, op, outcome, mode, `context.operation.kind == "`+op+`"`)
}

// putWith is put with the condition of the gate.
func (g *pulumiGateRun) putWith(name, op string, outcome gate.Outcome, condition string) gate.ID {
	return g.putGate(name, op, outcome, gate.ModeEnforce, condition)
}

func (g *pulumiGateRun) putGate(name, op string, outcome gate.Outcome, mode gate.Mode, condition string) gate.ID {
	g.t.Helper()

	saved := g.gateWith(name, op, outcome, mode, condition)
	// The gate on a cancel is saved while an update holds the lock of the
	// stack, so each save of this run accepts the held locks. A save with no
	// held lock ignores the flag.
	must(g.t, g.env.PutGateAcceptingHeldLocks(g.t.Context(), g.t, saved))

	return saved.ID
}

// gateOf returns the gate that putMode saves.
func (g *pulumiGateRun) gateOf(name, op string, outcome gate.Outcome, mode gate.Mode) gate.Gate {
	g.t.Helper()

	return g.gateWith(name, op, outcome, mode, `context.operation.kind == "`+op+`"`)
}

// gateWith returns the gate with the condition of the gate.
func (g *pulumiGateRun) gateWith(
	name, op string, outcome gate.Outcome, mode gate.Mode, condition string,
) gate.Gate {
	g.t.Helper()

	return gate.Gate{
		Scope: g.scope(name), ID: gate.ID("pulumi-" + op + "-" + string(outcome) + "-e2e"), Version: 0,
		DecisionPoint: gate.PointStateWrite,
		Condition:     condition, Unless: "", Outcome: outcome,
		Message: freezeMessage, Mode: mode, OnError: gate.OnErrorFail, Final: false,
		CheckedWith: gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
		State:       "", Reads: nil,
	}
}

// remove removes the gate id of the stack name.
func (g *pulumiGateRun) remove(name string, id gate.ID) {
	g.t.Helper()
	must(g.t, g.env.DeleteGate(g.t.Context(), g.t, g.scope(name), id))
}

// step runs one CLI step.
func (g *pulumiGateRun) step(s e2e.StepSpec) e2e.Result {
	g.t.Helper()

	return g.env.Step(g.t.Context(), g.t, s)
}

// cliRefused returns a check of the output of a Pulumi command that a deny
// gate refused: the CLI shows the status, the gate message, the error code
// and the ID of the decision record.
func cliRefused() func(e2e.Result) error {
	return func(r e2e.Result) error {
		out := strings.Join(strings.Fields(r.Stdout+" "+r.Stderr), " ")

		for _, want := range []string{"403", pulumiFreezeText, "gate.denied", "decision record gdr-"} {
			if !strings.Contains(out, want) {
				return fmt.Errorf("%w: the CLI output lacks %q: %s", errUnexpected, want, out)
			}
		}

		return nil
	}
}

// pulumiStateWriteGateScenario proves, with the real Pulumi CLI, the decision
// point state.write at the create of an update, a refresh and a destroy, a
// stack import, a restore of a checkpoint, a cancel of an update, a stack
// rename and a stack rm. For each one, a deny gate for its operation kind
// refuses it in the Pulumi error shape and changes nothing. A gate in evaluate
// mode lets an update through, and a warn gate lets each other write through,
// but for a refresh and a destroy, which have the refusal only. The restore has
// no CLI command, so its steps send the restore route.
func pulumiStateWriteGateScenario(t *testing.T, env *e2e.Env, org string) {
	t.Helper()

	// The steps write gates through the store of the in-process server, as the
	// OpenTofu scenario does. The server binary holds its database open, so in
	// the binary mode the steps do not run. The skip names the 403 lines of the
	// contract that only these steps produce.
	if e2e.UseBinaryServer() {
		stack := "/api/stacks/{namespace}/{project}/{stack}"
		env.SkipScenario(t, "pulumi state.write gates", "gate writes need the in-process server",
			e2e.Gap{Route: "DELETE " + stack, Status: http.StatusForbidden},
			e2e.Gap{Route: "POST " + stack + "/import", Status: http.StatusForbidden},
			e2e.Gap{Route: "POST " + stack + "/rename", Status: http.StatusForbidden},
			e2e.Gap{Route: "POST " + stack + "/update", Status: http.StatusForbidden},
			e2e.Gap{Route: "POST " + stack + "/refresh", Status: http.StatusForbidden},
			e2e.Gap{Route: "POST " + stack + "/destroy", Status: http.StatusForbidden},
			e2e.Gap{Route: "POST " + stack + "/update/{update}", Status: http.StatusForbidden},
			e2e.Gap{Route: "POST " + stack + "/update/{update}/cancel", Status: http.StatusForbidden})

		return
	}

	g := &pulumiGateRun{t: t, env: env, org: org}

	g.updateGate()
	g.startGate()
	g.importGate()
	g.restoreGate()
	g.removedResourceGate()
	g.cancelGate()
	g.renameAndRemoveGate()
}

// updateGate proves the gates at `pulumi up`, `pulumi refresh` and `pulumi
// destroy`. The commands run their preview first, so each step also proves that
// a preview meets no gate: its operation has no decision record.
func (g *pulumiGateRun) updateGate() {
	g.t.Helper()

	renamed := g.qualified("renamed")
	latest := latestHistoryVersion(g.t, g.env, g.org)

	for _, c := range []struct {
		command string
		kind    gate.OperationKind
	}{
		{"up", gate.OperationApply}, {"refresh", gate.OperationRefresh}, {"destroy", gate.OperationDestroy},
	} {
		before := len(g.updateRecords(c.kind))
		id := g.put("renamed", string(c.kind), gate.OutcomeDeny)
		g.step(failStep("gate: "+c.command+" stops at a deny gate", cliRefused(),
			c.command, "--yes", "--non-interactive", "--stack", renamed))
		g.remove("renamed", id)
		g.checkNewRecord(c.kind, before, gate.ResultDeny)
	}

	if got := latestHistoryVersion(g.t, g.env, g.org); got != latest {
		g.t.Fatalf("latest version = %d after the refused commands, want %d", got, latest)
	}

	before := len(g.updateRecords(gate.OperationApply))
	id := g.putMode("renamed", string(gate.OperationApply), gate.OutcomeDeny, gate.ModeEvaluate)
	g.step(step("gate: up goes on under a deny gate in evaluate mode", nil,
		"up", "--yes", "--non-interactive", "--stack", renamed))
	g.remove("renamed", id)

	rec := g.checkNewRecord(gate.OperationApply, before, gate.ResultAllow)
	if gates := rec.Units[0].Gates; !slices.ContainsFunc(gates, func(r gate.PolicyResult) bool {
		return r.Mode == gate.ModeEvaluate && r.Matched
	}) {
		g.t.Fatalf("gates of the decision record = %+v, want the matched gate in evaluate mode", gates)
	}

	if got := latestHistoryVersion(g.t, g.env, g.org); got != latest+1 {
		g.t.Fatalf("latest version = %d after the up, want %d", got, latest+1)
	}
}

// startGate proves the check at the start of an update. A proxy between the
// Pulumi CLI and the server holds the start request until a deny gate is saved.
// The CLI created the update before that, so only the start can refuse it. The
// refused update does not block the stack.
func (g *pulumiGateRun) startGate() {
	g.t.Helper()

	target, err := url.Parse(g.env.URL)
	if err != nil {
		g.t.Fatalf("parse the server URL: %v", err)
	}

	renamed := g.qualified("renamed")
	latest := latestHistoryVersion(g.t, g.env, g.org)
	before := len(g.updateRecords(gate.OperationApply))
	start := fmt.Sprintf("/api/stacks/%s/%s/renamed/update/", g.org, e2e.Project)
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = g.trustingTransport()

	var held atomic.Int32

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, isUpdate := strings.CutPrefix(r.URL.Path, start)
		if r.Method == http.MethodPost && isUpdate && !strings.Contains(id, "/") && held.Add(1) == 1 {
			freeze := g.gateOf("renamed", string(gate.OperationApply), gate.OutcomeDeny, gate.ModeEnforce)
			if putErr := g.env.PutGateAcceptingHeldLocks(r.Context(), g.t, freeze); putErr != nil {
				g.t.Errorf("save the gate before the start: %v", putErr)
			}
		}

		forward.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	// The preview of the command is an update of its own with a start of its
	// own, so the step skips it.
	refused := failStep("gate: up stops at a gate that a person saved after the create", cliRefused(),
		"up", "--yes", "--skip-preview", "--non-interactive", "--stack", renamed)
	refused.Env = []string{"PULUMI_BACKEND_URL=" + proxy.URL}
	g.step(refused)

	if held.Load() != 1 {
		g.t.Fatalf("start requests through the proxy = %d, want one", held.Load())
	}

	g.remove("renamed", g.gateOf("renamed", string(gate.OperationApply), gate.OutcomeDeny, gate.ModeEnforce).ID)

	// The create wrote a record with the result allow, and the start one with
	// the result deny.
	if recs := g.updateRecords(gate.OperationApply); len(recs) != before+2 || recs[0].Result != gate.ResultDeny ||
		recs[1].Result != gate.ResultAllow {
		g.t.Fatalf("decision records = %+v, want %d with a deny after an allow", recs, before+2)
	}

	g.step(step("gate: up works after the refused start", nil,
		"up", "--yes", "--non-interactive", "--stack", renamed))

	if got := latestHistoryVersion(g.t, g.env, g.org); got != latest+1 {
		g.t.Fatalf("latest version = %d after one refused start and one up, want %d", got, latest+1)
	}
}

// trustingTransport returns a transport that trusts the certificate of the test
// server.
func (g *pulumiGateRun) trustingTransport() *http.Transport {
	g.t.Helper()

	bundle, err := os.ReadFile(g.env.CABundle())
	if err != nil {
		g.t.Fatalf("read the CA bundle: %v", err)
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) {
		g.t.Fatal("the CA bundle holds no certificate")
	}

	return &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
}

// updateRecords returns the decision records of the renamed stack for the
// operation kind, newest first.
func (g *pulumiGateRun) updateRecords(kind gate.OperationKind) []gate.Record {
	g.t.Helper()

	recs, err := g.env.StateWriteRecords(g.t.Context(), namespace.Name(g.org))
	if err != nil {
		g.t.Fatalf("decision records: %v", err)
	}

	return slices.DeleteFunc(recs, func(r gate.Record) bool {
		return len(r.Units) != 1 || r.Units[0].Facts.Operation.Kind != kind ||
			r.Units[0].Unit.String() != "pulumi:"+g.org+"/"+e2e.Project+"/renamed"
	})
}

// checkNewRecord checks that one command wrote one decision record for the
// operation kind, after the count before, with the result, and returns it.
func (g *pulumiGateRun) checkNewRecord(kind gate.OperationKind, before int, want gate.Result) gate.Record {
	g.t.Helper()

	recs := g.updateRecords(kind)
	if len(recs) != before+1 || recs[0].Result != want {
		g.t.Fatalf("decision records for %s = %+v, want %d with the newest %s", kind, recs, before+1, want)
	}

	return recs[0]
}

// importGate proves the gates at `pulumi stack import`.
func (g *pulumiGateRun) importGate() {
	g.t.Helper()

	renamed := g.qualified("renamed")
	exported := g.step(step("gate: stack export before the import", nil, "stack", "export", "--stack", renamed))
	path := writeImportFile(g.t, exported.Stdout)
	latest := latestHistoryVersion(g.t, g.env, g.org)

	id := g.put("renamed", "state-import", gate.OutcomeDeny)
	g.step(failStep("gate: stack import stops at a deny gate", cliRefused(),
		"stack", "import", "--file", path, "--stack", renamed))
	g.remove("renamed", id)

	if got := latestHistoryVersion(g.t, g.env, g.org); got != latest {
		g.t.Fatalf("latest version = %d after a refused import, want %d", got, latest)
	}

	id = g.put("renamed", "state-import", gate.OutcomeWarn)
	g.step(step("gate: stack import goes on under a warn gate", nil,
		"stack", "import", "--file", path, "--stack", renamed))
	g.remove("renamed", id)

	if got := latestHistoryVersion(g.t, g.env, g.org); got != latest+1 {
		g.t.Fatalf("latest version = %d after the import, want %d", got, latest+1)
	}
}

// restoreGate proves the gates at the restore of a checkpoint.
func (g *pulumiGateRun) restoreGate() {
	g.t.Helper()

	ctx := g.t.Context()
	path := fmt.Sprintf("/api/stacks/%s/%s/renamed/restore/1", g.org, e2e.Project)
	renamed := g.qualified("renamed")
	latest := latestHistoryVersion(g.t, g.env, g.org)

	id := g.put("renamed", "rollback", gate.OutcomeDeny)

	status, body, err := g.env.APIStatus(ctx, http.MethodPost, path, "")
	if err != nil {
		g.t.Fatalf("POST %s: %v", path, err)
	}

	g.remove("renamed", id)

	var refused struct {
		Code      int    `json:"code"`
		Message   string `json:"message"`
		ErrorCode string `json:"errorCode"`
	}

	if err := json.Unmarshal([]byte(body), &refused); err != nil || status != http.StatusForbidden ||
		refused.Code != http.StatusForbidden || refused.ErrorCode != "gate.denied" ||
		!strings.Contains(refused.Message, pulumiFreezeText) ||
		!strings.Contains(refused.Message, "decision record gdr-") {
		g.t.Fatalf("POST %s = %d %s (%v), want 403 in the Pulumi shape with the gate message", path, status, body, err)
	}

	if got := latestHistoryVersion(g.t, g.env, g.org); got != latest {
		g.t.Fatalf("latest version = %d after a refused restore, want %d", got, latest)
	}

	id = g.put("renamed", "rollback", gate.OutcomeWarn)
	restoreStackVersion(g.t, g.env, g.org, 1, http.StatusOK)
	g.remove("renamed", id)

	// The restore wrote one audit entry with the decision record of the gate.
	checkRestoreAudit(g.t, func(path string) (int, string, error) {
		return g.env.APIStatus(ctx, http.MethodGet, path, "")
	}, restoreAuditWant{org: g.org, from: "1", version: strconv.Itoa(latest + 1), gatePrefix: "gdr-"})
	g.step(step("gate: stack history shows the restore", historyShowsKinds("restore"),
		"stack", "history", "--json", "--stack", renamed))
}

// removedResourceGate proves that a gate reads what an import and a restore
// remove from the state: a gate that forbids the removal of one resource stops
// the write that removes it, and lets a write that keeps it pass.
func (g *pulumiGateRun) removedResourceGate() {
	g.t.Helper()

	renamed := g.qualified("renamed")
	exported := g.step(step("gate: stack export with each resource", nil, "stack", "export", "--stack", renamed))
	cut := withoutLastResource(g.t, exported.Stdout)
	whole, less := writeImportFile(g.t, exported.Stdout), writeImportFile(g.t, cut.deployment)
	keeps := fmt.Sprintf("context.state.available && context.state.removed.contains(%q)", cut.urn)

	id := g.putWith("renamed", "state-import", gate.OutcomeDeny, keeps)
	g.step(failStep("gate: stack import that removes a kept resource stops", cliRefused(),
		"stack", "import", "--file", less, "--stack", renamed))
	g.step(step("gate: stack import that removes nothing goes on", nil,
		"stack", "import", "--file", whole, "--stack", renamed))
	g.remove("renamed", id)

	g.step(step("gate: stack import with no gate removes the resource", nil,
		"stack", "import", "--file", less, "--stack", renamed))
	without := latestHistoryVersion(g.t, g.env, g.org)
	g.step(step("gate: stack import puts the resource back", nil,
		"stack", "import", "--file", whole, "--stack", renamed))

	id = g.putWith("renamed", "rollback", gate.OutcomeDeny, keeps)
	restoreStackVersion(g.t, g.env, g.org, without, http.StatusForbidden)
	restoreStackVersion(g.t, g.env, g.org, without+1, http.StatusOK)
	g.remove("renamed", id)
}

// cutState is a deployment without its last resource, and the URN of that
// resource.
type cutState struct {
	deployment string
	urn        string
}

// withoutLastResource returns the deployment of export without its last
// resource, and the URN of that resource. No resource depends on the last one.
func withoutLastResource(t *testing.T, export string) cutState {
	t.Helper()

	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(export), &doc); err != nil {
		t.Fatalf("decode the export: %v", err)
	}

	var deployment map[string]json.RawMessage
	if err := json.Unmarshal(doc["deployment"], &deployment); err != nil {
		t.Fatalf("decode the deployment: %v", err)
	}

	var resources []json.RawMessage
	if err := json.Unmarshal(deployment["resources"], &resources); err != nil || len(resources) == 0 {
		t.Fatalf("the export has %d resources (%v), want one or more", len(resources), err)
	}

	var last struct {
		URN string `json:"urn"`
	}

	if err := json.Unmarshal(resources[len(resources)-1], &last); err != nil || last.URN == "" {
		t.Fatalf("the last resource has the URN %q: %v", last.URN, err)
	}

	deployment["resources"] = mustJSON(t, resources[:len(resources)-1])
	doc["deployment"] = mustJSON(t, deployment)

	return cutState{deployment: string(mustJSON(t, doc)), urn: last.URN}
}

// mustJSON encodes v.
func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()

	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	return b
}

// cancelGate proves the gates at `pulumi cancel`.
func (g *pulumiGateRun) cancelGate() {
	g.t.Helper()

	ctx := g.t.Context()
	renamed := g.qualified("renamed")

	g.env.StartHeldUpdate(ctx, g.t, g.org, e2e.Project, "renamed")

	id := g.put("renamed", "unlock", gate.OutcomeDeny)
	g.step(failStep("gate: cancel stops at a deny gate", cliRefused(), "cancel", "--yes", "--stack", renamed))
	g.remove("renamed", id)

	// The refused cancel left the update running, so an up is still blocked.
	g.step(failStep("gate: the update still runs after a refused cancel",
		outputContains("another update of this stack is in progress"),
		"up", "--yes", "--non-interactive", "--stack", renamed))

	id = g.put("renamed", "unlock", gate.OutcomeWarn)
	g.step(step("gate: cancel goes on under a warn gate", contains("has been canceled"),
		"cancel", "--yes", "--stack", renamed))
	g.remove("renamed", id)
}

// renameAndRemoveGate proves the gates at `pulumi stack rename` and at
// `pulumi stack rm` on a stack of its own.
func (g *pulumiGateRun) renameAndRemoveGate() {
	g.t.Helper()

	before, after := g.qualified("gated"), g.qualified("gated-renamed")

	g.step(step("gate: stack init for the rename", nil, "stack", "init", before, "--no-select"))

	id := g.put("gated", "rename", gate.OutcomeDeny)
	g.step(failStep("gate: stack rename stops at a deny gate", cliRefused(),
		"stack", "rename", after, "--stack", before))
	g.remove("gated", id)
	g.step(step("gate: the stack keeps its name after a refused rename", lacks(`"gated-renamed"`),
		"stack", "ls", "--json"))

	id = g.put("gated", "rename", gate.OutcomeWarn)
	g.step(step("gate: stack rename goes on under a warn gate", nil, "stack", "rename", after, "--stack", before))
	// A gate of a unit holds for the unit and not for its name, so the gate
	// follows the stack to its new name.
	g.remove("gated-renamed", id)

	id = g.put("gated-renamed", "delete", gate.OutcomeDeny)
	g.step(failStep("gate: stack rm stops at a deny gate", cliRefused(), "stack", "rm", "--yes", "--stack", after))
	g.remove("gated-renamed", id)
	g.step(step("gate: the stack is still there after a refused rm", contains(`gated-renamed`),
		"stack", "ls", "--json"))

	// The gate stays with the deleted stack: its name no longer names a unit,
	// so the gate route cannot find the gate by that name.
	g.put("gated-renamed", "delete", gate.OutcomeWarn)
	g.step(step("gate: stack rm goes on under a warn gate", nil, "stack", "rm", "--yes", "--stack", after))
	g.step(step("gate: the stack is gone after the rm", lacks(`gated-renamed`), "stack", "ls", "--json"))
}

// lacks returns a check that stdout does not hold text.
func lacks(text string) func(e2e.Result) error {
	return func(r e2e.Result) error {
		if strings.Contains(r.Stdout, text) {
			return fmt.Errorf("%w: stdout holds %q: %s", errUnexpected, text, r.Stdout)
		}

		return nil
	}
}

// latestHistoryVersion returns the highest version in the history of the
// renamed stack. The history route answers one page, so the test reads the
// version and not the count of updates.
func latestHistoryVersion(t *testing.T, env *e2e.Env, org string) int {
	t.Helper()

	latest := 0

	for _, u := range readHistory(t.Context(), t, env, org) {
		latest = max(latest, u.Version)
	}

	return latest
}
