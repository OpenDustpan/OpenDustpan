package servertest_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
)

// maxLostCommits bounds the commits of one request. A request that commits
// more often than this fails the test, so the loop always ends.
const maxLostCommits = 20

// otherToken is the token of the second administrator of the test.
const otherToken = "other-0123456789abcdef0123456789abcdef"

// commitLoser is a query tracer that loses the answer of one COMMIT of a
// request. It counts only the commits of a goroutine that serves an HTTP
// request, so a background loop of the server never takes the fault.
type commitLoser struct {
	mu      sync.Mutex
	cluster *servertest.Cluster
	// left is the number of commits until the one that loses its answer, or 0
	// when nothing is armed.
	left int
}

var _ pgx.QueryTracer = (*commitLoser)(nil)

// TraceQueryStart implements pgx.QueryTracer.
func (l *commitLoser) TraceQueryStart(
	ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData,
) context.Context {
	if data.SQL != "commit" || !servesRequest() {
		return ctx
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.left == 0 {
		return ctx
	}

	l.left--
	if l.left == 0 {
		l.cluster.LoseAnswer(0, conn.PgConn().Conn().LocalAddr().String())
	}

	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (*commitLoser) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// arm loses the answer of commit n of the next request, counted from 1.
func (l *commitLoser) arm(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.left = n
}

// disarm stops the count and reports whether a commit lost its answer.
func (l *commitLoser) disarm() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	fired := l.left == 0
	l.left = 0

	return fired
}

// servesRequest reports whether the calling goroutine serves an HTTP request.
func servesRequest() bool {
	pcs := make([]uintptr, maxTraceFrames)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])

	for {
		frame, more := frames.Next()
		if strings.HasPrefix(frame.Function, serveFrame) {
			return true
		}

		if !more {
			return false
		}
	}
}

// lostLab is one server whose commits can lose their answer, with a client.
type lostLab struct {
	*rtHarness

	loser *commitLoser
	units int
}

// newLostLab starts the server and creates the namespace acme.
func newLostLab(t *testing.T) *lostLab {
	t.Helper()

	authn, err := identity.NewStaticTokens(servertest.Token, otherToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	loser := &commitLoser{mu: sync.Mutex{}, cluster: nil, left: 0}
	cluster := servertest.StartWithStore(
		t, 1, []postgres.Option{postgres.WithQueryTracer(loser)}, dustpan.WithAuthenticator(authn),
	)
	loser.cluster = cluster

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)

	// The lab uses only the request helpers of the harness.
	h := new(rtHarness)
	h.t = t
	h.cluster = cluster
	h.client = &http.Client{Transport: transport, Timeout: requestLimit}

	h.call(http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`, http.StatusCreated)

	return &lostLab{rtHarness: h, loser: loser, units: 0}
}

// nextName returns a unit name that the lab did not use before.
func (l *lostLab) nextName() string {
	l.units++

	return "u" + strconv.Itoa(l.units)
}

// freshStack gives the lab a new stack.
func (l *lostLab) freshStack() {
	l.stack = l.nextName()
	l.createStack(l.stack)
}

// freshWorkspace gives the lab a new workspace and returns its name.
func (l *lostLab) freshWorkspace() string {
	name := l.nextName()
	l.workspace = l.createWorkspace(name)
	l.serial = 0

	return name
}

// wireRequest is one request of a tool. The same value sends the same request
// again.
type wireRequest struct {
	method string
	path   string
	auth   string
	body   string
	agent  string
}

// do sends the request and returns the status and the body.
func (l *lostLab) do(q wireRequest) (int, string) {
	l.t.Helper()

	header := http.Header{}
	if q.auth != "" {
		header.Set("Authorization", q.auth)
	}

	if q.agent != "" {
		header.Set("User-Agent", q.agent)
	}

	return l.sendHeader(q.method, l.cluster.URL(0)+q.path, header, q.body)
}

// want sends the request and fails the test on another status.
func (l *lostLab) want(q wireRequest, status int) string {
	l.t.Helper()

	got, answer := l.do(q)
	if got != status {
		l.t.Fatalf("%s %s = %d %s, want %d", q.method, q.path, got, answer, status)
	}

	return answer
}

// basic returns the Authorization header of the HTTP backend of OpenTofu.
func basic(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("tofu:"+token))
}

// tofuRequest returns a request of the HTTP backend for a workspace.
func tofuRequest(method, name, query, token, body string) wireRequest {
	return wireRequest{
		method: method, path: "/tofu/state/acme/" + name + query, auth: basic(token), body: body, agent: "",
	}
}

// tofuLock returns the lock info that OpenTofu sends with LOCK and UNLOCK.
func tofuLock(id string) string {
	return `{"ID":"` + id + `","Operation":"OperationTypeApply","Info":"","Who":"ci","Version":"1.13.1",` +
		`"Created":"2026-10-13T00:00:00Z","Path":""}`
}

// tfeRequest returns a POST of the TFE-compatible API.
func tfeRequest(path, body string) wireRequest {
	return wireRequest{method: http.MethodPost, path: path, auth: "Bearer " + servertest.Token, body: body, agent: ""}
}

// updateRequest returns a request with the lease token of a running update.
func updateRequest(method string, run updateRun, suffix, body string) wireRequest {
	return wireRequest{
		method: method, path: run.path + suffix, auth: "update-token " + run.lease, body: body, agent: "",
	}
}

// lostWrite is one write of a tool-compatible API.
type lostWrite struct {
	name string
	// prepare makes a new unit and returns the write under test.
	prepare func(l *lostLab) wireRequest
	// success is the status of the write.
	success int
	// refused is the status that a repeat may get after a commit, or 0. It
	// marks a write that the tool does not send again, or that must fail closed.
	refused int
	// next runs what the user runs after the command. It fails the test when
	// the unit does not work.
	next func(l *lostLab, q wireRequest)
}

// TestLostCommitAnswer proves the answer of each write of the tool-compatible
// APIs when the database ran a COMMIT and the server did not get its answer, as
// at a failover. For each write, the test loses the answer of each commit of
// the request in turn, on a new unit. The server answers 503, or the success of
// the write when the lost commit is not a part of it. Then the tool sends the
// same request again, and the user runs the next command.
func TestLostCommitAnswer(t *testing.T) {
	t.Parallel()

	for _, write := range slices.Concat(pulumiWrites(), tfeWrites(), tofuWrites()) {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()

			loseEachCommit(t, write)
		})
	}
}

// TestLostCommitAnswerOfARead proves the same rule for a read of secret values.
// Such a read commits one time, for its audit entry. When the commit loses its
// answer, the read answers 503 and no content, and the same read then succeeds.
func TestLostCommitAnswerOfARead(t *testing.T) {
	t.Parallel()

	for _, read := range secretReads() {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()

			loseEachCommit(t, read)
		})
	}
}

// versionMember finds the ID of a state version in an answer.
var versionMember = regexp.MustCompile(`"id":"(sv-[^"]+)"`)

// secretReads returns a read of secret values of each tool-compatible API.
func secretReads() []lostWrite {
	none := func(*lostLab, wireRequest) {}

	return []lostWrite{
		{
			name: "http backend read state",
			prepare: func(l *lostLab) wireRequest {
				name := l.freshWorkspace()
				wholeRun(l)

				return tofuRequest(http.MethodGet, name, "", servertest.Token, "")
			},
			success: http.StatusOK, refused: 0, next: none,
		},
		{
			name: "tfe download state",
			prepare: func(l *lostLab) wireRequest {
				l.freshWorkspace()
				wholeRun(l)

				q := tfeRequest("/api/v2/workspaces/"+l.workspace+"/current-state-version", "")
				q.method = http.MethodGet

				match := versionMember.FindStringSubmatch(l.want(q, http.StatusOK))
				if match == nil {
					l.t.Fatal("the workspace has no current state version")
				}

				q.path = "/api/v2/state-versions/" + match[1] + "/download"

				return q
			},
			success: http.StatusOK, refused: 0, next: none,
		},
		{
			name: "pulumi decrypt",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()

				var answer struct {
					Ciphertext string `json:"ciphertext"`
				}

				path := "/api/stacks/acme/web/" + l.stack
				l.decode(l.want(pulumiRequest(path+"/encrypt", `{"plaintext":"cGxhaW4="}`), http.StatusOK), &answer)

				return pulumiRequest(path+"/decrypt", `{"ciphertext":"`+answer.Ciphertext+`"}`)
			},
			success: http.StatusOK, refused: 0, next: none,
		},
	}
}

// lostTally counts the answers of one write over its lost commits.
type lostTally struct {
	unavailable int
	refused     int
}

// loseEachCommit runs the write once for each of its commits.
func loseEachCommit(t *testing.T, write lostWrite) {
	t.Helper()

	lab := newLostLab(t)
	tally := lostTally{unavailable: 0, refused: 0}

	for n := 1; loseCommit(lab, write, n, &tally); n++ {
		if n == maxLostCommits {
			t.Fatalf("the request commits %d times or more", maxLostCommits)
		}
	}

	if tally.unavailable == 0 {
		t.Error("no lost commit gave 503: the test lost no commit of the write itself")
	}

	if write.refused != 0 && tally.refused == 0 {
		t.Errorf("no repeat gave %d: remove the exception from the table and from the guide", write.refused)
	}
}

// loseCommit runs the write on a new unit and loses the answer of its commit
// n. It then repeats the write and runs the next command. It returns false when
// the write has fewer than n commits, so that no fault occurred.
func loseCommit(lab *lostLab, write lostWrite, n int, tally *lostTally) bool {
	lab.t.Helper()

	q := write.prepare(lab)

	lab.loser.arm(n)
	status, answer := lab.do(q)

	if !lab.loser.disarm() {
		if status != write.success {
			lab.t.Fatalf("with no fault: %d %s, want %d", status, answer, write.success)
		}

		return false
	}

	if status == http.StatusServiceUnavailable {
		tally.unavailable++
	} else if status != write.success {
		lab.t.Fatalf("commit %d lost: %d %s, want 503 or %d", n, status, answer, write.success)
	}

	repeat, answer := lab.do(q)
	if repeat != write.success && (write.refused == 0 || repeat != write.refused) {
		lab.t.Fatalf("commit %d lost, repeat: %d %s, want %d", n, repeat, answer, write.success)
	}

	if repeat == write.refused {
		tally.refused++
	}

	lab.t.Logf("commit %d lost: %d, repeat: %d", n, status, repeat)
	write.next(lab, q)

	return true
}

// TestRepeatedStateWriteAddsNoRow sends the same state write of the HTTP
// backend two times with no fault. The first one adds a version and its change
// event. The repeat succeeds, and the database gets no second version and no
// second event for it. It gets no audit entry and no notification either. The
// test counts only the rows that name the workspace, because the scheduled work
// of the server writes rows of its own at any time.
func TestRepeatedStateWriteAddsNoRow(t *testing.T) {
	t.Parallel()

	lab := newLostLab(t)
	name := lab.freshWorkspace()
	lab.want(tofuRequest("LOCK", name, "", servertest.Token, tofuLock("first")), http.StatusOK)

	write := tofuRequest(http.MethodPost, name, "?ID=first", servertest.Token, firstState)
	before := lab.writeRows(name)

	lab.want(write, http.StatusOK)

	after := lab.writeRows(name)
	if after.versions != before.versions+1 || after.events != before.events+1 {
		t.Fatalf("the first write: %+v, then %+v, want one more version and one more event", before, after)
	}

	lab.want(write, http.StatusOK)

	if got := lab.writeRows(name); got != after {
		t.Fatalf("the repeat: %+v, then %+v, want no new row", after, got)
	}
}

// TestRepeatedStateWriteAfterAChange sends a state write again after the
// installation changed between the two requests. A caller that lost its grant is
// refused, and so is a caller that no longer holds the lock while a manual lock
// covers the workspace. A manual lock does not stop the holder of the tool lock:
// a repeat under that lock succeeds as the next write under it does. No repeat
// adds a row.
func TestRepeatedStateWriteAfterAChange(t *testing.T) {
	t.Parallel()

	lab := newLostLab(t)
	manualLock := func(name string) {
		lab.call(http.MethodPut, "/api/inventory/unit-lock?unit="+url.QueryEscape("opentofu:acme/"+name),
			`{"reason":"audit"}`, http.StatusOK)
	}

	for _, tc := range []struct {
		name string
		// change runs between the two writes.
		change func(name string, caller grantedToken)
		query  string
		status int
	}{
		{
			"the caller lost the grant", func(_ string, caller grantedToken) {
				lab.call(http.MethodDelete, "/api/server/grants/"+caller.grant, "", http.StatusNoContent)
			}, "?ID=first", http.StatusForbidden,
		},
		{
			"a manual lock after the unlock", func(name string, caller grantedToken) {
				lab.want(tofuRequest("UNLOCK", name, "", caller.secret, tofuLock("first")), http.StatusOK)
				manualLock(name)
			}, "?ID=first", http.StatusConflict,
		},
		{
			// The switches and the role allow a write with no lock, so only the
			// manual lock refuses it.
			"a manual lock and an unlocked write", func(name string, caller grantedToken) {
				lab.want(tofuRequest("UNLOCK", name, "", caller.secret, tofuLock("first")), http.StatusOK)

				lab.call(http.MethodPut, "/api/dustpan/v1/namespaces/acme/override-switches",
					`{"allowForcedWrites":false,"allowUnlockedWrites":true}`, http.StatusOK)
				lab.call(http.MethodPut, "/api/v2/workspaces/"+lab.workspace+"/override-switches",
					`{"allow-forced-writes":false,"allow-unlocked-writes":true}`, http.StatusOK)
				manualLock(name)
			}, "", http.StatusLocked,
		},
		{
			"a manual lock under the tool lock", func(name string, _ grantedToken) { manualLock(name) },
			"?ID=first", http.StatusOK,
		},
	} {
		name := lab.freshWorkspace()
		caller := lab.grantedCaller("caller-" + name)

		lab.want(tofuRequest("LOCK", name, "", caller.secret, tofuLock("first")), http.StatusOK)
		lab.want(tofuRequest(http.MethodPost, name, "?ID=first", caller.secret, firstState), http.StatusOK)

		after := lab.writeRows(name)

		tc.change(name, caller)

		status, answer := lab.do(tofuRequest(http.MethodPost, name, tc.query, caller.secret, firstState))
		if status != tc.status {
			t.Errorf("%s: the repeat = %d %s, want %d", tc.name, status, answer, tc.status)
		}

		if got := lab.writeRows(name); got.versions != after.versions {
			t.Errorf("%s: %d versions, then %d, want no new one", tc.name, after.versions, got.versions)
		}

		if tc.status == http.StatusOK {
			next := strings.Replace(firstState, `"serial":1`, `"serial":2`, 1)
			lab.want(tofuRequest(http.MethodPost, name, "?ID=first", caller.secret, next), http.StatusOK)
		}
	}
}

// grantedToken is a token of a principal, with the ID of the one grant of it.
type grantedToken struct{ grant, secret string }

// grantedCaller makes a service principal with the role admin on the namespace.
func (l *lostLab) grantedCaller(subject string) grantedToken {
	l.t.Helper()

	var caller, grant struct {
		ID string `json:"id"`
	}

	l.decode(l.call(http.MethodPost, "/api/server/principals",
		`{"subject":"`+subject+`","kind":"service"}`, http.StatusCreated), &caller)
	l.decode(l.call(http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:`+caller.ID+`","role":"admin"}`, http.StatusCreated), &grant)

	var token struct {
		Secret string `json:"secret"`
	}

	l.decode(l.call(http.MethodPost, "/api/server/principals/"+caller.ID+"/tokens",
		`{"name":"ci"}`, http.StatusCreated), &token)

	return grantedToken{grant: grant.ID, secret: token.Secret}
}

// writeRows counts the rows of one workspace that a state write can add.
type writeRows struct {
	versions, events, audits, notifications int
}

// writeRows reads the counts of the workspace of the lab, which is called name,
// from the database.
func (l *lostLab) writeRows(name string) writeRows {
	l.t.Helper()

	conn, err := pgx.Connect(l.t.Context(), l.cluster.SchemaURL())
	if err != nil {
		l.t.Fatalf("connect: %v", err)
	}

	var rows writeRows

	err = conn.QueryRow(l.t.Context(), `SELECT
		(SELECT count(*) FROM state_versions WHERE workspace_id = $1),
		(SELECT count(*) FROM inventory_changes WHERE unit_id = $1),
		(SELECT count(*) FROM audit_entries WHERE object_id = $1 OR object = $2),
		(SELECT count(*) FROM notifications WHERE object_id = $1 OR object = $2)`,
		l.workspace, "opentofu:acme/"+name).
		Scan(&rows.versions, &rows.events, &rows.audits, &rows.notifications)
	if err = errors.Join(err, conn.Close(l.t.Context())); err != nil {
		l.t.Fatalf("count the rows: %v", err)
	}

	return rows
}

// updatePathOf returns the update path of the stack of the lab.
func (l *lostLab) updatePathOf() string {
	return "/api/stacks/acme/web/" + l.stack + "/update"
}

// pulumiRequest returns a POST with the token of the user.
func pulumiRequest(path, body string) wireRequest {
	return wireRequest{method: http.MethodPost, path: path, auth: "token " + servertest.Token, body: body, agent: ""}
}

// wholeUpdate runs one update from the start to the end.
func wholeUpdate(l *lostLab) {
	l.t.Helper()

	run := l.startUpdate()
	l.save(run, 1)
	l.complete(run)
}

// checkpoint returns the save of a checkpoint with the sequence number seq.
func checkpoint(run updateRun, seq int) wireRequest {
	return updateRequest(http.MethodPatch, run, "/checkpointverbatim",
		`{"version":3,"untypedDeployment":{"version":3,"deployment":`+deployment(3)+
			`},"sequenceNumber":`+strconv.Itoa(seq)+`}`)
}

// runOf returns the update that a request with a lease token names.
func runOf(q wireRequest, suffix string) updateRun {
	return updateRun{
		path: strings.TrimSuffix(q.path, suffix), lease: strings.TrimPrefix(q.auth, "update-token "),
	}
}

// journalAgent is the User-Agent of a Pulumi CLI that sends journals.
const journalAgent = "pulumi-cli/1 (v3.268.0; linux)"

// journalEntry returns a batch with the begin and the success entry of one
// resource, with the sequence IDs first and first+1.
func journalEntry(run updateRun, first int) wireRequest {
	id := strconv.Itoa(first)
	head := `{"version":1,"operationID":` + id + `,"removeOld":null,"removeNew":null,`

	q := updateRequest(http.MethodPatch, run, "/journalentries",
		`{"entries":[`+head+`"kind":0,"sequenceID":`+id+`},`+
			head+`"kind":1,"sequenceID":`+strconv.Itoa(first+1)+
			`,"state":{"urn":"urn:pulumi:dev::web::aws:s3/bucket:Bucket::r`+id+
			`","custom":true,"type":"aws:s3/bucket:Bucket","id":"r`+id+`","inputs":{},"outputs":{}}}]}`)
	q.agent = journalAgent

	return q
}

// startJournal starts an update that takes journal batches.
func startJournal(l *lostLab) updateRun {
	l.t.Helper()

	var created struct {
		UpdateID string `json:"updateID"`
	}

	l.decode(l.want(pulumiRequest(l.updatePathOf(), "{}"), http.StatusOK), &created)

	start := pulumiRequest(l.updatePathOf()+"/"+created.UpdateID, `{"journalVersion":2}`)
	start.agent = journalAgent

	var started struct {
		Token          string `json:"token"`
		JournalVersion int    `json:"journalVersion"`
	}

	l.decode(l.want(start, http.StatusOK), &started)

	if started.JournalVersion == 0 {
		l.t.Fatal("the server offers no journal")
	}

	return updateRun{path: start.path, lease: started.Token}
}

// pulumiWrites returns the writes of the Pulumi Cloud-compatible API.
func pulumiWrites() []lostWrite {
	return []lostWrite{
		{
			// The CLI does not send the creation again. The user sees that the
			// stack exists, and the next update works.
			name: "pulumi create stack",
			prepare: func(l *lostLab) wireRequest {
				l.stack = l.nextName()

				return pulumiRequest("/api/stacks/acme/web", `{"stackName":"`+l.stack+`"}`)
			},
			success: http.StatusOK, refused: http.StatusConflict,
			next: func(l *lostLab, _ wireRequest) { wholeUpdate(l) },
		},
		{
			name: "pulumi create update",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()

				return pulumiRequest(l.updatePathOf(), "{}")
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, _ wireRequest) { wholeUpdate(l) },
		},
		{
			// The CLI does not send the start again. The update runs without
			// its CLI until its lease ends or the user runs `pulumi cancel`.
			name: "pulumi start update",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()

				var created struct {
					UpdateID string `json:"updateID"`
				}

				l.decode(l.want(pulumiRequest(l.updatePathOf(), "{}"), http.StatusOK), &created)

				return pulumiRequest(l.updatePathOf()+"/"+created.UpdateID, "{}")
			},
			success: http.StatusOK, refused: http.StatusConflict,
			next: func(l *lostLab, q wireRequest) {
				l.want(pulumiRequest(q.path+"/cancel", ""), http.StatusOK)
				wholeUpdate(l)
			},
		},
		{
			name: "pulumi checkpoint",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()

				return checkpoint(l.startUpdate(), 1)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) {
				run := runOf(q, "/checkpointverbatim")
				l.save(run, 2)
				l.complete(run)
				wholeUpdate(l)
			},
		},
		{
			name: "pulumi journal batch",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()

				return journalEntry(startJournal(l), 1)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) {
				run := runOf(q, "/journalentries")
				l.want(journalEntry(run, 3), http.StatusOK)
				l.complete(run)
				wholeUpdate(l)
			},
		},
		{
			name: "pulumi event batch",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()

				return updateRequest(http.MethodPost, l.startUpdate(), "/events/batch",
					`{"events":[{"sequence":0,"timestamp":1,"diagnosticEvent":{"message":"line","severity":"info"}}]}`)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) {
				l.complete(runOf(q, "/events/batch"))
				wholeUpdate(l)
			},
		},
		{
			name: "pulumi renew lease",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()

				return updateRequest(http.MethodPost, l.startUpdate(), "/renew_lease", `{"duration":300}`)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) {
				l.complete(runOf(q, "/renew_lease"))
				wholeUpdate(l)
			},
		},
		{
			name: "pulumi complete",
			prepare: func(l *lostLab) wireRequest {
				l.freshStack()
				run := l.startUpdate()
				l.save(run, 1)

				return updateRequest(http.MethodPost, run, "/complete", `{"status":"succeeded"}`)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, _ wireRequest) { wholeUpdate(l) },
		},
	}
}

// wholeRun locks the workspace, writes a state version and unlocks it.
func wholeRun(l *lostLab) {
	l.t.Helper()

	l.lock()
	l.upload()
	l.unlock()
}

// actionPath returns the path of an action on the workspace of the lab.
func (l *lostLab) actionPath(action string) string {
	return "/api/v2/workspaces/" + l.workspace + "/actions/" + action
}

// declareState returns the declaration of the first state version.
func declareState(l *lostLab) wireRequest {
	return tfeRequest("/api/v2/workspaces/"+l.workspace+"/state-versions",
		`{"data":{"attributes":{"serial":1,"lineage":"round-trips","md5":"`+stateSums()[0]+`"}}}`)
}

// firstState is the content of the first state version. Its MD5 sum is the
// first one of stateSums.
const firstState = `{"version":4,"terraform_version":"1.9.0","serial":1,` +
	`"lineage":"round-trips","outputs":{},"resources":[]}`

// tfeWrites returns the writes of the TFE-compatible API.
func tfeWrites() []lostWrite {
	return []lostWrite{
		{
			// The answer stays a refusal: the server cannot tell a retry from a
			// second run of the same principal. The remedy is a force-unlock.
			name: "tfe lock",
			prepare: func(l *lostLab) wireRequest {
				l.freshWorkspace()

				return tfeRequest(l.actionPath("lock"), `{"reason":"run"}`)
			},
			success: http.StatusOK, refused: http.StatusConflict,
			next: func(l *lostLab, _ wireRequest) {
				l.want(tfeRequest(l.actionPath("force-unlock"), ""), http.StatusOK)
				wholeRun(l)
			},
		},
		{
			name: "tfe unlock",
			prepare: func(l *lostLab) wireRequest {
				l.freshWorkspace()
				l.lock()

				return tfeRequest(l.actionPath("unlock"), "")
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, _ wireRequest) { wholeRun(l) },
		},
		{
			name: "tfe force-unlock",
			prepare: func(l *lostLab) wireRequest {
				l.freshWorkspace()
				l.lock()

				q := tfeRequest(l.actionPath("force-unlock"), "")
				q.auth = "Bearer " + otherToken

				return q
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, _ wireRequest) {
				// The holder learns that another principal broke the lock.
				l.want(tfeRequest(l.actionPath("unlock"), ""), http.StatusConflict)
				wholeRun(l)
			},
		},
		{
			name: "tfe declare state version",
			prepare: func(l *lostLab) wireRequest {
				l.freshWorkspace()
				l.lock()

				return declareState(l)
			},
			success: http.StatusCreated, refused: 0,
			next: func(l *lostLab, _ wireRequest) {
				l.upload()
				l.unlock()
				wholeRun(l)
			},
		},
		{
			name: "tfe upload state",
			prepare: func(l *lostLab) wireRequest {
				l.freshWorkspace()
				l.lock()

				return tfeUpload(l)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, _ wireRequest) {
				l.serial = 1
				l.unlock()
				wholeRun(l)
			},
		},
	}
}

// tfeUpload declares the first state version and returns its upload.
func tfeUpload(l *lostLab) wireRequest {
	l.t.Helper()

	answer := l.want(declareState(l), http.StatusCreated)

	match := uploadURLMember.FindStringSubmatch(answer)
	if match == nil {
		l.t.Fatalf("state version answer %s has no upload URL", answer)
	}

	at := strings.Index(match[1], "/api/v2/")
	if at < 0 {
		l.t.Fatalf("upload URL %q names no route", match[1])
	}

	return wireRequest{method: http.MethodPut, path: match[1][at:], auth: "", body: firstState, agent: ""}
}

// tofuRun runs one whole command of the HTTP backend with a new lock.
func tofuRun(l *lostLab, name string) {
	l.t.Helper()

	lock := tofuLock("next")
	l.want(tofuRequest("LOCK", name, "", servertest.Token, lock), http.StatusOK)
	l.want(tofuRequest("UNLOCK", name, "", servertest.Token, lock), http.StatusOK)
}

// nameOf returns the workspace that a request of the HTTP backend names.
func nameOf(q wireRequest) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(q.path, "/tofu/state/acme/"), "?")

	return name
}

// tofuWrites returns the writes of the HTTP backend.
func tofuWrites() []lostWrite {
	first := tofuLock("first")

	return []lostWrite{
		{
			name: "http backend lock",
			prepare: func(l *lostLab) wireRequest {
				return tofuRequest("LOCK", l.freshWorkspace(), "", servertest.Token, first)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) {
				l.want(tofuRequest("UNLOCK", nameOf(q), "", servertest.Token, first), http.StatusOK)
				tofuRun(l, nameOf(q))
			},
		},
		{
			name: "http backend unlock",
			prepare: func(l *lostLab) wireRequest {
				name := l.freshWorkspace()
				l.want(tofuRequest("LOCK", name, "", servertest.Token, first), http.StatusOK)

				return tofuRequest("UNLOCK", name, "", servertest.Token, first)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) { tofuRun(l, nameOf(q)) },
		},
		{
			name: "http backend force-unlock",
			prepare: func(l *lostLab) wireRequest {
				name := l.freshWorkspace()
				l.want(tofuRequest("LOCK", name, "", servertest.Token, first), http.StatusOK)

				return tofuRequest("UNLOCK", name, "", otherToken, first)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) {
				// The holder learns that another principal broke the lock.
				l.want(tofuRequest("UNLOCK", nameOf(q), "", servertest.Token, first), http.StatusConflict)
				tofuRun(l, nameOf(q))
			},
		},
		{
			name: "http backend write state",
			prepare: func(l *lostLab) wireRequest {
				name := l.freshWorkspace()
				l.want(tofuRequest("LOCK", name, "", servertest.Token, first), http.StatusOK)

				return tofuRequest(http.MethodPost, name, "?ID=first", servertest.Token, firstState)
			},
			success: http.StatusOK, refused: 0,
			next: func(l *lostLab, q wireRequest) {
				l.want(tofuRequest("UNLOCK", nameOf(q), "", servertest.Token, first), http.StatusOK)

				got := l.want(tofuRequest(http.MethodGet, nameOf(q), "", servertest.Token, ""), http.StatusOK)
				if got != firstState {
					l.t.Fatalf("state = %s, want %s", got, firstState)
				}

				tofuRun(l, nameOf(q))
			},
		},
	}
}
