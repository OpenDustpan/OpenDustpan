package dustpan_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/stack"
)

// webProd is the path of the stack that the tests of this file use.
const webProd = "/api/stacks/acme/web/prod"

// forEachStore runs test on a server with the namespace acme over each
// built-in store. The PostgreSQL case needs the URL of a database.
func forEachStore(t *testing.T, test func(t *testing.T, f fixture)) {
	t.Helper()

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()

		test(t, newDatabaseFixture(t, "sqlite:"+sqlitetest.Path(t)))
	})

	t.Run("postgres", func(t *testing.T) {
		t.Parallel()

		base := os.Getenv(postgresURLEnv)
		if base == "" {
			t.Skipf("set %s to run the PostgreSQL case", postgresURLEnv)
		}

		test(t, newDatabaseFixture(t, isolatedPostgresURL(t, base)))
	})
}

// newDatabaseFixture starts a server over the built-in store of database, with
// the namespace acme.
func newDatabaseFixture(t *testing.T, database string) fixture {
	t.Helper()

	// The test database uses sslmode=disable, so the open needs the opt-in.
	st, err := dustpan.OpenStore(t.Context(), database, dustpan.WithStoreInsecureTransport())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	srv, err := dustpan.NewServer(append(builtinServerOptions(t), dustpan.WithBuiltinStore(st),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil))...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)

	f := fixture{store: nil, server: ts, srv: srv}

	status, body := serveServerAPI(t, f, http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`)
	if status != http.StatusCreated {
		t.Fatalf("create namespace: status %d, body %s", status, body)
	}

	return f
}

// hostileDeployment is the deployment that an update tries to save.
const hostileDeployment = `{"manifest":{},"resources":[],"metadata":{"mark":"hostile"}}`

// startPulumi creates an update at the route kind with body, starts it with an
// offer of journaling, and returns it with the journal version that the server
// chose.
func startPulumi(t *testing.T, f fixture, kind, body string) (gateUpdate, int) {
	t.Helper()

	var created struct {
		UpdateID string `json:"updateID"`
	}

	status, answer := f.do(t, http.MethodPost, webProd+"/"+kind, adminToken, body)

	err := json.Unmarshal([]byte(answer), &created)
	if err != nil || status != http.StatusOK || created.UpdateID == "" {
		t.Fatalf("create %s: status %d, body %s, %v", kind, status, answer, err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		f.server.URL+webProd+"/update/"+created.UpdateID, strings.NewReader(`{"journalVersion":1}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "token "+adminToken)
	req.Header.Set("User-Agent", "pulumi-cli/1 (v3.268.0; linux)")

	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatalf("start %s: %v", kind, err)
	}

	var started struct {
		Token          string `json:"token"`
		JournalVersion int    `json:"journalVersion"`
	}

	decodeErr := json.NewDecoder(resp.Body).Decode(&started)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatalf("close body: %v", closeErr)
	}

	if decodeErr != nil || resp.StatusCode != http.StatusOK || started.Token == "" {
		t.Fatalf("start %s: status %d, %v", kind, resp.StatusCode, decodeErr)
	}

	return gateUpdate{id: created.UpdateID, lease: "update-token " + started.Token}, started.JournalVersion
}

// stateSave is one route that saves state for a running update.
type stateSave struct{ name, suffix, body string }

// checkpointSaves returns the checkpoint routes in an order that a mutating
// update accepts: the delta applies to the verbatim save before it.
func checkpointSaves() []stateSave {
	// The verbatim route takes the deployment with its envelope.
	const envelope = `{"version":3,"deployment":` + hostileDeployment + `}`

	sum := sha256.Sum256([]byte(envelope))
	edit := `{"Span":{"uri":"","start":{"line":1,"column":1,"offset":0},"end":{"line":1,"column":1,"offset":0}},"NewText":""}`

	return []stateSave{
		{"checkpoint", "/checkpoint", envelope},
		{
			"verbatim checkpoint", "/checkpointverbatim",
			`{"version":3,"sequenceNumber":1,"untypedDeployment":` + envelope + `}`,
		},
		{
			"checkpoint delta", "/checkpointdelta",
			fmt.Sprintf(`{"version":3,"checkpointHash":%q,"sequenceNumber":2,"deploymentDelta":[%s]}`,
				hex.EncodeToString(sum[:]), edit),
		},
	}
}

// journalSave returns the journal route with one batch.
func journalSave() stateSave {
	return stateSave{
		"journal entries", "/journalentries",
		`{"entries":[{"version":1,"kind":0,"sequenceID":1,"operationID":1,"removeOld":null,"removeNew":null}]}`,
	}
}

// sendSave sends the save s with the lease of u and checks its status.
func sendSave(t *testing.T, f fixture, u gateUpdate, s stateSave, want int) {
	t.Helper()

	status, body := doWithAuth(t, f, authRequest{
		method: http.MethodPatch, path: webProd + "/update/" + u.id + s.suffix, auth: u.lease, body: s.body,
	})
	if status != want {
		t.Errorf("%s = %d %s, want %d", s.name, status, body, want)
	}
}

// endPulumi ends u with the status succeeded.
func endPulumi(t *testing.T, f fixture, u gateUpdate) {
	t.Helper()

	status, body := doWithAuth(t, f, authRequest{
		method: http.MethodPost, path: webProd + "/update/" + u.id + "/complete", auth: u.lease,
		body: `{"status":"succeeded"}`,
	})
	if status != http.StatusOK {
		t.Fatalf("complete = %d %s, want 200", status, body)
	}
}

// stackState returns what the API shows of the state of the stack: the export
// and the history.
func stackState(t *testing.T, f fixture) string {
	t.Helper()

	var out strings.Builder

	for _, suffix := range []string{"/export", "/updates"} {
		status, body := f.do(t, http.MethodGet, webProd+suffix, adminToken, "")
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d %s", suffix, status, body)
		}

		out.WriteString(body + "\n")
	}

	return out.String()
}

// TestDryRunSavesNoState proves, on both stores, that an update that a client
// created as a preview or with the option dryRun cannot save state. Such a
// create meets no gate, so each route that saves state must refuse it. The
// client offers journaling and sends a valid body to each route. Then it ends
// the update, or cancels it, and the state and the history of the stack do not
// change.
func TestDryRunSavesNoState(t *testing.T) {
	t.Parallel()

	const dryRun = `{"options":{"dryRun":true}}`

	forEachStore(t, func(t *testing.T, f fixture) {
		t.Helper()

		savePulumiCheckpoint(t, f)

		cancel := func(u gateUpdate) {
			mustDo(t, f, call{
				method: http.MethodPost, path: webProd + "/update/" + u.id + "/cancel", body: "",
			}, http.StatusOK)
		}

		for _, tc := range []struct{ kind, body string }{
			{"update", dryRun}, {"refresh", dryRun}, {"destroy", dryRun}, {"preview", `{}`}, {"preview", dryRun},
		} {
			refuseEachSave(t, f, tc.kind, tc.body, func(u gateUpdate) { endPulumi(t, f, u) })
			refuseEachSave(t, f, tc.kind, tc.body, cancel)
		}
	})
}

// refuseEachSave creates and starts an update that writes no state, sends each
// save, ends the update with end and checks that the state did not change.
func refuseEachSave(t *testing.T, f fixture, kind, body string, end func(gateUpdate)) {
	t.Helper()

	before := stackState(t, f)

	u, journal := startPulumi(t, f, kind, body)
	if journal != 0 {
		t.Errorf("%s %s: journal version = %d, want 0", kind, body, journal)
	}

	for _, s := range append(checkpointSaves(), journalSave()) {
		sendSave(t, f, u, s, http.StatusConflict)
	}

	end(u)

	if after := stackState(t, f); after != before {
		t.Fatalf("%s %s changed the state:\n%s\nwant\n%s", kind, body, after, before)
	}
}

// TestUpdateSavesStateControl is the control of TestDryRunSavesNoState: the
// same requests save state when the create has no dry run, so the refusals of
// that test are not the result of bad bodies.
func TestUpdateSavesStateControl(t *testing.T) {
	t.Parallel()

	forEachStore(t, func(t *testing.T, f fixture) {
		t.Helper()

		savePulumiCheckpoint(t, f)

		u, _ := startPulumi(t, f, "update", `{"options":{"dryRun":false}}`)
		for _, s := range checkpointSaves() {
			sendSave(t, f, u, s, http.StatusOK)
		}

		endPulumi(t, f, u)

		if state := stackState(t, f); !strings.Contains(state, "hostile") {
			t.Fatalf("state after the update = %s, want the saved deployment", state)
		}

		u, journal := startPulumi(t, f, "update", `{}`)
		if journal != 1 {
			t.Fatalf("journal version = %d, want 1", journal)
		}

		sendSave(t, f, u, journalSave(), http.StatusOK)
	})
}

// TestJobTokenUpdateCreateMeetsTheGate proves that a deny gate refuses the
// update create with the job token of a phase that passed the apply decision,
// with a decision record and a denied entry that names the job. A write that
// the job model refuses writes no record, and a gate in evaluate mode writes
// the record and lets the create go on.
func TestJobTokenUpdateCreateMeetsTheGate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		mode    gate.Mode
		apply   bool
		status  int
		records int
	}{
		{"plan phase", gate.ModeEnforce, false, http.StatusForbidden, 0},
		{"apply phase and a deny gate", gate.ModeEnforce, true, http.StatusForbidden, 1},
		{"apply phase and evaluate mode", gate.ModeEvaluate, true, http.StatusOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := setupJobTokenStateGate(t)
			env.bindJobToStack(t)

			if tc.apply {
				env.setApplyPhase(t, "job-1")
			}

			env.putStackGate(t, tc.mode)

			status, body := env.send(t, env.token, pulumiReq(http.MethodPost, "/update", `{}`))
			checkGateAnswer(t, status, body, tc.status)

			recs, err := env.f.store.Records().Query(t.Context(), "acme", gate.RecordQuery{
				Point: gate.PointStateWrite, From: env.now.Add(-time.Hour), To: env.now.Add(time.Hour), Limit: 10,
			})
			// The seed of the fixture took a lock of a workspace, which has a
			// record of its own.
			recs = slices.DeleteFunc(recs, func(r gate.Record) bool {
				return r.Units[0].Unit.String() != "pulumi:acme/web/prod"
			})

			if err != nil || len(recs) != tc.records {
				t.Fatalf("decision records = %+v, %v, want %d", recs, err, tc.records)
			}

			named := strings.Contains(body, "decision record gdr-")
			if want := tc.status == http.StatusForbidden && tc.records != 0; named != want {
				t.Errorf("body %s: names a decision record = %v, want %v", body, named, want)
			}

			if tc.status == http.StatusForbidden {
				checkGateDeniedEntry(t, env, "job-1", "pulumi:acme/web/prod")
			}
		})
	}
}

// TestJobTokenStartOfAnotherUpdate starts and cancels an update that the job did not
// make: the update of its starter, and the update of a second job of its starter.
// Each phase and each kind gets 403, and the update stays as it was. The starter and
// the second job then start their own update.
func TestJobTokenStartOfAnotherUpdate(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"update", "preview"} {
		for name, apply := range map[string]bool{"plan phase": false, "apply phase": true} {
			t.Run(kind+" in the "+name, func(t *testing.T) {
				t.Parallel()

				env := setupJobTokenStateGate(t)
				env.bindJobToStack(t)
				env.setApplyPhase(t, "job-1")

				second := env.addJobToken(t, "job-other")
				env.storeJob(t, "job-other", env.jobMatch(t).Token.Unit)
				env.claimNext(t)

				updates := map[string]string{
					adminToken: env.createByPerson(t, kind, `{}`),
					second:     env.createWith(t, second, kind, `{}`),
				}

				if !apply {
					env.setPhase(t, "job-1", 0)
				}

				for owner, id := range updates {
					env.checkUpdateOfAnother(t, owner, id, kind)
				}
			})
		}
	}
}

// checkUpdateOfAnother proves that job-1 cannot start or cancel the update id of
// kind, and that the holder of the token owner still can start it. The update ends
// before the function returns, so that the next one can start.
func (e gateEnv) checkUpdateOfAnother(t *testing.T, owner, id, kind string) {
	t.Helper()

	start := pulumiReq(http.MethodPost, "/update/"+id, `{}`)
	cancel := pulumiReq(http.MethodPost, "/update/"+id+"/cancel", "")

	for _, req := range []gateReq{start, cancel} {
		status, body := e.send(t, e.token, req)
		checkOwnWorkAnswer(t, status, body)
	}

	if status, body := e.send(t, owner, start); status != http.StatusOK {
		t.Fatalf("start by the owner = %d %s, want the update not started before", status, body)
	}

	// A preview does not hold the stack, so nothing must end.
	if kind == "preview" {
		return
	}

	if status, body := e.send(t, adminToken, cancel); status != http.StatusOK {
		t.Fatalf("cancel by the person = %d %s, want 200", status, body)
	}
}

// TestJobTokenStartMeetsTheGate has a job create an update before the gate exists.
// Then the job starts it: the lease of the start would save state, so the start
// meets the job model and the gates of the job. A refused start gives no lease
// and leaves the update as it was.
func TestJobTokenStartMeetsTheGate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		kind   string
		create string
		mode   gate.Mode
		apply  bool
		status int
	}{
		{"plan phase", "update", `{}`, gate.ModeEvaluate, false, http.StatusForbidden},
		{"plan phase and a dry run", "update", `{"options":{"dryRun":true}}`, gate.ModeEnforce, false, http.StatusOK},
		{"apply phase and a deny gate", "update", `{}`, gate.ModeEnforce, true, http.StatusForbidden},
		{"apply phase and a gate on refresh", "refresh", `{}`, gate.ModeEnforce, true, http.StatusForbidden},
		{"apply phase and a gate on destroy", "destroy", `{}`, gate.ModeEnforce, true, http.StatusForbidden},
		{"apply phase and evaluate mode", "update", `{}`, gate.ModeEvaluate, true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := setupJobTokenStateGate(t)
			env.bindJobToStack(t)

			id := env.createByJob(t, tc.kind, tc.create)
			start := pulumiReq(http.MethodPost, "/update/"+id, `{}`)
			env.putStackGateOn(t, tc.mode, gateOperationOf(tc.kind))

			if tc.apply {
				env.setApplyPhase(t, "job-1")
			}

			status, body := env.send(t, env.token, start)
			if status != tc.status || strings.Contains(body, `"token"`) != (status == http.StatusOK) {
				t.Fatalf("start with the job token = %d %s, want %d", status, body, tc.status)
			}

			if tc.status != http.StatusOK {
				checkGateDeniedEntry(t, env, "job-1", "pulumi:acme/web/prod")
				env.checkNotStarted(t, stack.UpdateID(id))
			}
		})
	}
}

// gateOperationOf returns the operation kind at the gates of the route kind.
func gateOperationOf(kind string) string {
	if kind == "update" {
		return "apply"
	}

	return kind
}

// checkNotStarted checks that the update id did not start and did not end.
func (e gateEnv) checkNotStarted(t *testing.T, id stack.UpdateID) {
	t.Helper()

	u, err := e.f.store.GetUpdate(t.Context(), stack.Ref{Namespace: "acme", Project: "web", Stack: "prod"}, id)
	if err != nil || u.Status != stack.StatusNotStarted || u.EndReason != "" {
		t.Fatalf("update = %+v, %v, want the update of the person not started and not ended", u, err)
	}
}

// createByPerson creates an update of kind with the token of a person and
// returns its ID.
func (e gateEnv) createByPerson(t *testing.T, kind, body string) string {
	t.Helper()

	return e.createWith(t, adminToken, kind, body)
}

// createWith creates an update of kind of acme/web/prod with token, and returns its
// ID.
func (e gateEnv) createWith(t *testing.T, token, kind, body string) string {
	t.Helper()

	var created struct {
		UpdateID string `json:"updateID"`
	}

	status, answer := e.send(t, token, pulumiReq(http.MethodPost, "/"+kind, body))
	if err := json.Unmarshal([]byte(answer), &created); err != nil || status != http.StatusOK {
		t.Fatalf("create = %d %s, %v", status, answer, err)
	}

	return created.UpdateID
}

// putStackGate saves a deny gate for the operation kind apply on the stack
// acme/web/prod.
func (e gateEnv) putStackGate(t *testing.T, mode gate.Mode) {
	t.Helper()

	e.putStackGateOn(t, mode, "apply")
}

// putStackGateOn saves a deny gate for operation on the stack acme/web/prod.
func (e gateEnv) putStackGateOn(t *testing.T, mode gate.Mode, operation string) {
	t.Helper()

	scope, err := gate.UnitScope("acme", "pulumi", "web/prod")
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}

	n, err := e.f.store.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("namespace acme: %v", err)
	}

	g := gate.Gate{
		Scope: scope, ID: "no-up", Version: 0, DecisionPoint: gate.PointStateWrite,
		Condition: `context.operation.kind == "` + operation + `"`, Unless: "", Outcome: gate.OutcomeDeny,
		Message: "Updates are frozen for the test.", Mode: mode, OnError: gate.OnErrorFail, Final: false,
		CheckedWith: gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
		State:       "", Reads: nil,
	}

	entry := audit.Entry{
		At: e.now, Namespace: "acme", Subject: "root", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-gates", Object: "acme", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	if _, err := e.f.store.Gates().Put(t.Context(), g, 0, n.Fence(), entry); err != nil {
		t.Fatalf("put gate: %v", err)
	}
}

// hostileToken is a job token that must not change the stack acme/web/prod.
type hostileToken struct {
	name string
	// make moves the jobs of the server and returns the token.
	make func(t *testing.T, e gateEnv) string
}

// hostileTokens returns a token of the plan phase of the job of the stack, and
// tokens of each phase of a job that holds another unit.
func hostileTokens() []hostileToken {
	other := func(phase int) func(*testing.T, gateEnv) string {
		return func(t *testing.T, e gateEnv) string {
			t.Helper()

			// job-2 is made before job-1 moves to the stack, so it holds the
			// workspace acme/web.
			token := e.addJobToken(t, "job-2")
			e.setPhase(t, "job-2", phase)
			e.bindJobToStack(t)
			e.setApplyPhase(t, "job-1")

			return token
		}
	}

	return []hostileToken{
		{"plan phase", func(t *testing.T, e gateEnv) string {
			t.Helper()
			e.bindJobToStack(t)
			e.setPhase(t, "job-1", 0)

			return e.token
		}},
		{"plan phase of a job of another unit", other(0)},
		{"apply phase of a job of another unit", other(1)},
	}
}

// updateWrites returns the create of each kind of update that writes state, the
// start of the update waiting, and each write route of the update running with a
// body that its lease accepts. A route of the running update comes two times:
// with the token in place of the access token and in place of the lease.
func updateWrites(waiting, running string) []gateReq {
	writes := []gateReq{
		pulumiReq(http.MethodPost, "/cancel", ""),
		pulumiReq(http.MethodPost, "/complete", `{"status":"succeeded"}`),
		pulumiReq(http.MethodPost, "/renew_lease", `{"token":"","duration":300}`),
		pulumiReq(http.MethodPost, "/events/batch", `{"events":[]}`),
		pulumiReq(http.MethodPatch, journalSave().suffix, journalSave().body),
	}

	saves := checkpointSaves()
	writes = slices.Grow(writes, len(saves))

	for _, s := range saves {
		writes = append(writes, pulumiReq(http.MethodPatch, s.suffix, s.body))
	}

	creates := []gateReq{
		pulumiReq(http.MethodPost, "/update", `{}`),
		pulumiReq(http.MethodPost, "/refresh", `{}`),
		pulumiReq(http.MethodPost, "/destroy", `{}`),
		pulumiReq(http.MethodPost, "/update/"+waiting, `{}`),
	}

	out := slices.Grow(creates, len(writes)+len(writes))

	for _, r := range writes {
		r.path = strings.Replace(r.path, webProd, webProd+"/update/"+running, 1)
		lease := r
		lease.scheme = schemeLease
		out = append(out, r, lease)
	}

	return out
}

// TestJobTokenWritesNoUpdateOfAnother sends a hostile job token to each write
// route of a Pulumi update: the create, the start, and each route of the update
// that a person runs, with the token in place of the access token and in place
// of the lease. Each request is refused, and the
// update of the person then saves its state and ends as usual.
func TestJobTokenWritesNoUpdateOfAnother(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileTokens() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := setupJobTokenStateGate(t)
			token := tc.make(t, env)

			waiting := env.createByPerson(t, "update", `{}`)
			running := env.startStackUpdate(t)

			for _, r := range updateWrites(waiting, running.id) {
				env.checkRefused(t, token, r)
			}

			sendSave(t, env.f, running, checkpointSaves()[0], http.StatusOK)
			endPulumi(t, env.f, running)
		})
	}
}

// checkRefused sends r with token and fails the test when the answer is not 401
// or 403.
func (e gateEnv) checkRefused(t *testing.T, token string, r gateReq) {
	t.Helper()

	status, body := e.send(t, token, r)
	if status != http.StatusForbidden && status != http.StatusUnauthorized {
		t.Errorf("%s %s with the scheme %s = %d %s, want 401 or 403", r.method, r.path, r.scheme, status, body)
	}
}
