package servertest_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
)

// This file holds the regression benchmark of database round trips: for each
// flow, the number of round trips that the server makes to PostgreSQL. A
// budget bounds each count from above, so a change that adds a round trip
// fails. For a request flow the budget also bounds the count from below, so a
// change that removes round trips must lower the budget, and the budgets only
// go down. The test log shows the measured count of each flow. Each flow runs
// on its own server, in a parallel subtest.
//
// The test runs on PostgreSQL only: the tracer is a pgx tracer. It does not see
// a loop inside the SQLite adapter.
//
// A backup and a restore have two checks, and neither one needs an edit when a
// migration adds a table with the usual cost. The count must be exactly the
// count of the cost model, a function of the table lists of pkg/backup and of
// the number of migrations (see costModel). The growth check runs the flow
// with a small and a large data set and requires that no statement grows with
// the rows. A backup reads the state versions, the workspaces and the data
// keys of a page of sealed blobs with one statement for each kind, so a page
// costs the same for 3 and for 30 state versions. The tracer does not count the claims and heartbeats of the durable
// runner, whose
// turn count follows the clock (see stackFacts), and the count leaves out the
// prepares and four statements whose count follows the clock or the pool (see
// counted). The servers of the flow have a long lease (see roundTripLease), so
// no sweep and no renewal runs in a flow. So a run on a slow machine counts
// the same as a run on a fast one.
//
// The growth rule sees a statement that grows with the stacks, the workspaces,
// and the rows that the seed makes for each one: updates, checkpoints, events,
// history, state versions, locks and audit entries. It does not see a statement
// that grows with a row that the seed does not make, such as outputs or
// secrets. Add the row to seedUnits when a new table needs a check.

// budgetSlack is the number of round trips that a count of a request flow may
// be below its budget before the test asks for a lower budget.
const budgetSlack = 3

// lateStartCheckTrips is the number of round trips of the check that the job service
// makes directly before it stores the job of a trigger fire: the subjects and the reach
// setting, and the grants, the access limits and the gates of the two actions.
const lateStartCheckTrips = 36

// eventBatchSize is the number of events in the batch of the event flow: the
// largest batch that the server takes.
const eventBatchSize = 1000

// warmCycles is the number of runs of a request flow before the measured run,
// so that the statement cache of each connection does not change the count.
const warmCycles = 3

// requestLimit bounds one request of a flow.
const requestLimit = 30 * time.Second

// settleLimit bounds the wait for a backup or a restore. settleEvery is the
// period of the poll of its state.
const (
	settleLimit = 2 * time.Minute
	settleEvery = 20 * time.Millisecond
)

// roundTripLease is the lease of the durable operations of the backup flow.
// The sweeps that mark ended backups and restores failed run once in each
// lease period, and the claims renew three times in it. A lease far above the
// length of a run keeps both timers out of the count, so the count follows
// the work of the flow and not the clock.
const roundTripLease = time.Hour

// traceMode selects which round trips the tracer counts.
type traceMode int

const (
	// traceOff counts nothing.
	traceOff traceMode = iota
	// traceRequest counts the round trips on the HTTP serve goroutine of a
	// request. A background poller runs on another goroutine, so it does not count.
	traceRequest
	// Each readiness check runs on its own goroutine. Count only the sink probe.
	traceSinkProbe
	// traceBackup counts the round trips with a pkg/backup frame on a
	// goroutine that does not serve a request. The poll of the status of an
	// operation serves a request, so it does not count.
	traceBackup
)

// Function name parts that the tracer reads in the stack of a round trip.
const (
	serveFrame      = "net/http.(*conn).serve"
	backupFrame     = "/pkg/backup."
	storeFrame      = "/internal/store/postgres."
	maxTraceFrames  = 96
	maxStatementLen = 110
)

// sqlName finds the name that sqlc puts in the first comment of a statement.
var sqlName = regexp.MustCompile(`^\s*--\s*name:\s*(\w+)`)

// stateSums returns the MD5 sum of the state document of each serial, from
// serial 1. The TFE-compatible API names a state version by the MD5 sum of its
// content. The table keeps the test free of an MD5 call. A test that needs more
// uploads than the table holds fails and asks for more entries.
func stateSums() []string {
	return []string{
		"02f7c7cea77e8c9d7becab0bdec9b105",
		"c9a63e560cf641678261447a86deacdc",
		"2952e01dd9e09cef866c14c52b8050d6",
		"401927323935d78616c453fbfdaef158",
		"874d860ad78c1759a3bba6cf98f604f6",
		"d300876b1617aeecc1ceafb5ae9d4683",
		"575773cfe0a1ef77351b5ef3246a2b71",
		"14703f8fe82aed0e74c11cb6f075cfab",
		"9882b71ab4702fa2103b44457cd24904",
		"7f57f0257a7deeb077d3effb3fc3736b",
		"60e3a4a3b6138fbb705a0edf7015f1a7",
		"bb798fc5e5b7187e266d1877923bebed",
		"56011973fcb9ca04513065894dae4887",
		"46033bb0d3c047936bd180a317a3920f",
		"b2fee75a8e7f4435bede5a1973a3f881",
		"ac1db9572622ed1ad745372d0162a141",
		"823562885c473f036b59dc94b07164fc",
		"7f00d1cf55ccac9d4f0e22a5734b8063",
		"cd05daf652c59feafc36c0ae38b43563",
		"e1c936e409652de6254face40fde67d0",
		"d4f7581c727e170cd001f29da90a3fde",
		"cbb103df4343c4105ecdddf6cb7ec935",
		"027756c75a185a8512dfe94de25895fc",
		"bbd295c9b4aabe66c5113cd0f7d8b51d",
	}
}

// uploadURLMember finds the capability URL in the answer of a state version create.
var uploadURLMember = regexp.MustCompile(`"hosted-state-upload-url":\s*"([^"]+)"`)

// roundTrip is one counted round trip.
type roundTrip struct {
	kind  string
	sql   string
	frame string
}

// roundTripTracer implements pgx.QueryTracer, pgx.BatchTracer,
// pgx.PrepareTracer and pgx.CopyFromTracer. It counts one round trip for each
// statement, batch, prepare and copy that the mode accepts.
type roundTripTracer struct {
	mu    sync.Mutex
	mode  traceMode
	trips []roundTrip
	// swapHook, when set, is the one-shot hook of the next statement that
	// locks the durable control tables of a swap. The tracer runs the hook on
	// the goroutine that sends the statement, before the statement goes out.
	swapHook func()
}

var (
	_ pgx.QueryTracer    = (*roundTripTracer)(nil)
	_ pgx.BatchTracer    = (*roundTripTracer)(nil)
	_ pgx.PrepareTracer  = (*roundTripTracer)(nil)
	_ pgx.CopyFromTracer = (*roundTripTracer)(nil)
)

func newRoundTripTracer() *roundTripTracer {
	return &roundTripTracer{mu: sync.Mutex{}, mode: traceOff, trips: nil, swapHook: nil}
}

// statementLabel shortens a statement to its sqlc name or its first characters.
func statementLabel(sql string) string {
	if m := sqlName.FindStringSubmatch(sql); m != nil {
		return m[1]
	}

	flat := strings.Join(strings.Fields(sql), " ")
	if len(flat) > maxStatementLen {
		flat = flat[:maxStatementLen] + "..."
	}

	return flat
}

// TraceQueryStart implements pgx.QueryTracer. A swap hook runs before the
// statement is recorded, so the hook adds no round trip of its own to the
// count.
func (r *roundTripTracer) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	if hook := r.takeSwapHook(data.SQL); hook != nil {
		hook()
	}

	r.record("query", data.SQL)

	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (*roundTripTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart implements pgx.BatchTracer. A batch is one round trip.
func (r *roundTripTracer) TraceBatchStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceBatchStartData,
) context.Context {
	r.record("batch", fmt.Sprintf("batch of %d statements", data.Batch.Len()))

	return ctx
}

// TraceBatchQuery implements pgx.BatchTracer. The batch start counted it.
func (*roundTripTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

// TraceBatchEnd implements pgx.BatchTracer.
func (*roundTripTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// TracePrepareStart implements pgx.PrepareTracer.
func (r *roundTripTracer) TracePrepareStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TracePrepareStartData,
) context.Context {
	r.record("prepare", data.SQL)

	return ctx
}

// TracePrepareEnd implements pgx.PrepareTracer.
func (*roundTripTracer) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

// TraceCopyFromStart implements pgx.CopyFromTracer.
func (r *roundTripTracer) TraceCopyFromStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceCopyFromStartData,
) context.Context {
	r.record("copy", "copy into "+strings.Join(data.TableName, "."))

	return ctx
}

// TraceCopyFromEnd implements pgx.CopyFromTracer.
func (*roundTripTracer) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

// stackFacts is what the tracer reads in the stack of a round trip.
type stackFacts struct {
	serving   bool
	sinkProbe bool
	backing   bool
	// polling is true for a round trip of a loop whose turn count follows the
	// clock: a claim attempt or a heartbeat of the durable runner.
	polling bool
	caller  string
}

// inspectStack reads the stack of the goroutine that makes a round trip: does
// it serve an HTTP request, does it run in pkg/backup, and which function of
// the store calls the driver.
func inspectStack() stackFacts {
	pcs := make([]uintptr, maxTraceFrames)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])

	var facts stackFacts

	for {
		frame, more := frames.Next()

		facts.sinkProbe = facts.sinkProbe || strings.HasSuffix(frame.Function, "/pkg/dustpan.(*sinkLagProbe).Ping")
		facts.serving = facts.serving || strings.HasPrefix(frame.Function, serveFrame)
		facts.backing = facts.backing || strings.Contains(frame.Function, backupFrame)
		facts.polling = facts.polling || isTimerLoopFrame(frame.Function)

		if facts.caller == "" && strings.Contains(frame.Function, storeFrame) {
			facts.caller = fmt.Sprintf("%s:%d", frame.Function[strings.LastIndex(frame.Function, "/")+1:], frame.Line)
		}

		if !more {
			return facts
		}
	}
}

// isTimerLoopFrame reports whether a function of a stack is a store function
// of a loop that follows the clock. A claim attempt of the runner of durable
// operations runs on a timer: an idle worker claims once in each poll period.
// A heartbeat also runs on a timer. The number of attempts and of
// beats is the length of the run, so each of them, and the transaction around
// it, do not count.
//
// The match is exact: Claim and Beat, and the closures inside them. A method
// whose name only starts with Claim, such as ClaimTick, is work that counts.
func isTimerLoopFrame(function string) bool {
	return strings.Contains(function, storeFrame) && timerLoopMethod.MatchString(function)
}

// timerLoopMethod finds the end of the name of a function that is Claim or Beat
// of the durable operations of the store, or a closure in one of them.
var timerLoopMethod = regexp.MustCompile(`\)\.(?:Claim|Beat)(?:\.func\d+(?:\.\d+)*)?$`)

// accepts reports whether a round trip with the facts counts in the mode.
func (m traceMode) accepts(facts stackFacts) bool {
	switch m {
	case traceSinkProbe:
		return facts.sinkProbe
	case traceRequest:
		return facts.serving
	case traceBackup:
		return facts.backing && !facts.serving && !facts.polling
	case traceOff:
		return false
	}

	return false
}

// begin clears the count and begins to count in mode.
func (r *roundTripTracer) begin(mode traceMode) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.mode = mode
	r.trips = nil
}

// end ends the count and returns the round trips that it saw.
func (r *roundTripTracer) end() []roundTrip {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.mode = traceOff

	return r.trips
}

// record counts one round trip when the stack of the caller fits the mode.
func (r *roundTripTracer) record(kind, sql string) {
	r.mu.Lock()
	mode := r.mode
	r.mu.Unlock()

	if mode == traceOff {
		return
	}

	facts := inspectStack()
	if !mode.accepts(facts) {
		return
	}

	r.mu.Lock()
	r.trips = append(r.trips, roundTrip{kind: kind, sql: statementLabel(sql), frame: facts.caller})
	r.mu.Unlock()
}

// setSwapHook sets hook as the one-shot hook of the next statement that locks
// the durable control tables of a swap. The hook runs on the goroutine that
// sends the statement, before the statement goes out.
func (r *roundTripTracer) setSwapHook(hook func()) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.swapHook = hook
}

// takeSwapHook returns the hook of the first statement that locks the durable
// control tables of a swap, and clears it. It returns nil for every other
// statement and after the hook ran once, so the hook runs at most one time.
func (r *roundTripTracer) takeSwapHook(sql string) func() {
	if !strings.HasPrefix(sql, "LOCK TABLE ") || !strings.Contains(sql, ".durable_operations,") {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	hook := r.swapHook
	r.swapHook = nil

	return hook
}

// storeOptions returns the options that give the store of a cluster the tracer.
func (r *roundTripTracer) storeOptions() []postgres.Option {
	return []postgres.Option{postgres.WithQueryTracer(r)}
}

// checkBudget fails the test when the count is above the budget, or more than
// budgetSlack below it. It prints the statements of the flow.
func checkBudget(t *testing.T, name string, trips []roundTrip, budget int) {
	t.Helper()

	got := len(trips)

	switch {
	case got > budget:
		t.Errorf("%s: %d round trips, budget %d\n%s", name, got, budget, listTrips(trips))
	case got < budget-budgetSlack:
		t.Errorf("%s: %d round trips, budget %d: lower the budget to %d\n%s", name, got, budget, got, listTrips(trips))
	default:
		t.Logf("%s: %d round trips, budget %d", name, got, budget)
	}
}

// withoutPrepares returns the round trips that are not a prepare. A prepare
// happens once for each statement on each connection of the pool. Under load
// the pool serves a request on a connection that the warm-up did not use, and
// that connection prepares its statements again, so the number of prepares
// changes from run to run. The statement list keeps them.
func withoutPrepares(trips []roundTrip) []roundTrip {
	return filterTrips(trips, func(trip roundTrip) bool { return trip.kind != "prepare" })
}

// withoutTimerReads returns the round trips that are not one of four
// statements whose count follows the clock and not the work of the flow. The
// statement list keeps them. The count uses this list. The growth rule uses
// withoutTimerLoops, which keeps the two cache reads, so a read of either one
// for each row shows.
//
//   - ClaimDurableOperation and EndExpiredCanceledDurableOperations: the runner
//     of durable operations claims on a timer. A backup or a restore holds a
//     pkg/backup frame while it runs, so each tick of the timer in the run counts
//     as a round trip of the flow. The number of ticks is the length of the run.
//   - GetAuditChainState and GetInstallationState: the audit chain gate and the
//     maintenance gate cache their stored state for a limit. The first request,
//     or step of an operation, after the limit passes reads the state again. The
//     number of reads is the number of times the limit passed in the run.
func withoutTimerReads(trips []roundTrip) []roundTrip {
	return filterTrips(withoutTimerLoops(trips), func(trip roundTrip) bool {
		return trip.sql != "GetAuditChainState" && trip.sql != "GetInstallationState"
	})
}

// withoutTimerLoops returns the round trips that are not a statement of a loop
// that only polls the clock: the claim and the cleanup of the runner of durable
// operations. No row count changes the number of these statements.
func withoutTimerLoops(trips []roundTrip) []roundTrip {
	return filterTrips(trips, func(trip roundTrip) bool {
		return trip.sql != "ClaimDurableOperation" && trip.sql != "EndExpiredCanceledDurableOperations"
	})
}

// filterTrips returns the round trips that keep accepts.
func filterTrips(trips []roundTrip, keep func(roundTrip) bool) []roundTrip {
	out := make([]roundTrip, 0, len(trips))

	for _, trip := range trips {
		if keep(trip) {
			out = append(out, trip)
		}
	}

	return out
}

// listTrips returns the statement list of a flow, in order.
func listTrips(trips []roundTrip) string {
	var sb strings.Builder

	for i, trip := range trips {
		fmt.Fprintf(&sb, "%4d %-7s %-45s %s\n", i+1, trip.kind, trip.sql, trip.frame)
	}

	return sb.String()
}

// rtHarness drives the requests of the round trip flows.
type rtHarness struct {
	t       *testing.T
	cluster *servertest.Cluster
	client  *http.Client
	tracer  *roundTripTracer
	// token is the secret that call sends. Empty means the bootstrap token.
	token string
	// bots counts the principals that storedTokens made.
	bots  int
	botID string
	// warm makes measure run its body with no count.
	warm bool
	// mode is the mode that measure counts in.
	mode traceMode
	// trips holds the round trips of the last measure.
	trips []roundTrip

	serial    int
	workspace string
	// jobID is the ID of the job of the last job session.
	jobID     string
	stack     string
	nextStack int
	// profileSeq numbers the profiles of the profile flows: each run of a
	// flow opens a new profile, so warm-up never conflicts.
	profileSeq int
	// releaseSeq numbers the provider releases of the registry flow: each run
	// publishes a new version, so warm-up never conflicts.
	releaseSeq int
	// jobPool is true after the runner pool of the job flows exists.
	jobPool bool
	// runnerKey and runnerID are the key and the ID of the runner of the job
	// session flows, after it joined.
	runnerKey ed25519.PrivateKey
	runnerID  string
	// sweepPoolID, sweepTarget and sweepRunner hold the sweep pool, the target
	// and the runner of the sweep poll and report flow, after the first run
	// creates them. Later runs reuse them and start a new sweep.
	sweepPoolID string
	sweepTarget string
	sweepRunner poolRunner
	// sweepSeq numbers the sweep targets of the flow: each run makes a new
	// target.
	sweepSeq int
}

// newRoundTripHarness starts a cluster whose store has the tracer, and a client
// for it.
func newRoundTripHarness(t *testing.T, mode traceMode, opts ...dustpan.Option) *rtHarness {
	t.Helper()

	tracer := newRoundTripTracer()
	cluster := servertest.StartWithStore(t, 1, tracer.storeOptions(), opts...)

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)

	h := &rtHarness{
		t:          t,
		cluster:    cluster,
		client:     &http.Client{Transport: transport, Timeout: requestLimit},
		tracer:     tracer,
		warm:       false,
		mode:       mode,
		token:      "",
		bots:       0,
		botID:      "",
		trips:      nil,
		serial:     0,
		workspace:  "",
		profileSeq: 0,
		releaseSeq: 0,
		jobID:      "",
		stack:      "",
		nextStack:  0,
		jobPool:    false,
		runnerKey:  nil,
		runnerID:   "",

		sweepPoolID: "",
		sweepTarget: "",
		sweepRunner: poolRunner{key: nil, id: ""},
		sweepSeq:    0,
	}

	h.call(http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`, http.StatusCreated)

	return h
}

// measure runs body, and counts its round trips unless the flow runs warm-up.
func (h *rtHarness) measure(body func()) {
	if h.warm {
		body()

		return
	}

	h.tracer.begin(h.mode)
	body()
	h.trips = h.tracer.end()
}

// send sends a request and returns the status and the body.
func (h *rtHarness) send(method, target, auth, body string) (int, string) {
	h.t.Helper()

	return h.sendWithKey(method, target, auth, body, "")
}

func (h *rtHarness) sendWithKey(method, target, auth, body, key string) (int, string) {
	h.t.Helper()

	header := http.Header{}
	if auth != "" {
		header.Set("Authorization", auth)
	}

	if key != "" {
		header.Set("Idempotency-Key", key)
	}

	return h.sendHeader(method, target, header, body)
}

// sendHeader is send with the headers of the request.
func (h *rtHarness) sendHeader(method, target string, header http.Header, body string) (int, string) {
	h.t.Helper()

	req, err := http.NewRequestWithContext(h.t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}

	req.Header = header

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, target, err)
	}

	data, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil || readErr != nil {
		h.t.Fatalf("read answer of %s %s: %v %v", method, target, readErr, closeErr)
	}

	return resp.StatusCode, string(data)
}

// call sends a request with the token of the admin and fails the test when the
// status is not want.
func (h *rtHarness) call(method, path, body string, want int) string {
	h.t.Helper()

	scheme := "token "
	if strings.HasPrefix(path, "/api/server/") || strings.HasPrefix(path, "/api/dustpan/") ||
		strings.HasPrefix(path, "/api/v2/") {
		scheme = "Bearer "
	}

	secret := servertest.Token
	if h.token != "" {
		secret = h.token
	}

	status, answer := h.send(method, h.cluster.URL(0)+path, scheme+secret, body)
	if status != want {
		h.t.Fatalf("%s %s = %d %s, want %d", method, path, status, answer, want)
	}

	return answer
}

// rtUnit is one unit of the answer of the unit list.
type rtUnit struct {
	UnitID string `json:"unitID"`
	Name   string `json:"name"`
}

// unitID returns the stable unit ID of the stack or workspace name of acme.
func (h *rtHarness) unitID(name string) string {
	h.t.Helper()

	var list struct {
		Units []rtUnit `json:"units"`
	}

	h.decode(h.call(http.MethodGet, "/api/dustpan/v1/namespaces/acme/units", "", http.StatusOK), &list)

	for _, u := range list.Units {
		if u.Name == name {
			return u.UnitID
		}
	}

	h.t.Fatalf("no unit %q in acme", name)

	return ""
}

// decode reads the JSON answer into v.
func (h *rtHarness) decode(answer string, v any) {
	h.t.Helper()

	if err := json.Unmarshal([]byte(answer), v); err != nil {
		h.t.Fatalf("decode %s: %v", answer, err)
	}
}

// storedTokens makes a service principal with the writer role on the namespace
// and two stored access tokens of it, and returns their secrets. The principal
// is one subject with two tokens: the lock binds to the token, not to the
// subject. Each call makes a new pair, so the flows of one test do not share
// them.
func (h *rtHarness) storedTokens() [2]string {
	h.t.Helper()

	return h.storedTokensWithRole("writer")
}

// storedTokensWithRole is storedTokens with the given role on the namespace.
func (h *rtHarness) storedTokensWithRole(role string) [2]string {
	h.t.Helper()

	// The setup runs as the bootstrap admin, also when an earlier flow cycle
	// left a stored token in h.token.
	h.token = ""
	h.bots++

	var bot struct {
		ID string `json:"id"`
	}

	h.decode(h.call(http.MethodPost, "/api/server/principals",
		`{"subject":"round-trips-bot-`+strconv.Itoa(h.bots)+`","kind":"service"}`, http.StatusCreated), &bot)
	h.botID = bot.ID

	h.call(http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:`+bot.ID+`","role":"`+role+`"}`, http.StatusCreated)

	secrets := make([]string, 0, 2)

	for _, name := range []string{"token-a", "token-b"} {
		var created struct {
			Secret string `json:"secret"`
		}

		h.decode(h.call(http.MethodPost, "/api/server/principals/"+bot.ID+"/tokens",
			`{"name":"`+name+`"}`, http.StatusCreated), &created)

		if created.Secret == "" {
			h.t.Fatalf("token %s answer has no secret", name)
		}

		secrets = append(secrets, created.Secret)
	}

	return [2]string{secrets[0], secrets[1]}
}

// createWorkspace creates the workspace name and returns its ID.
func (h *rtHarness) createWorkspace(name string) string {
	h.t.Helper()

	answer := h.call(http.MethodPost, "/api/v2/organizations/acme/workspaces",
		`{"data":{"type":"workspaces","attributes":{"name":"`+name+`"}}}`, http.StatusCreated)

	var doc workspaceAnswer

	h.decode(answer, &doc)

	if doc.Data.ID == "" {
		h.t.Fatalf("workspace answer %s has no id", answer)
	}

	return doc.Data.ID
}

// createStack creates the stack name in the project web.
func (h *rtHarness) createStack(name string) {
	h.t.Helper()

	h.call(http.MethodPost, "/api/stacks/acme/web", `{"stackName":"`+name+`"}`, http.StatusOK)
}

// nextProfileName returns the name of the next profile of the profile flows.
func (h *rtHarness) nextProfile() string {
	h.t.Helper()

	name := "prof-" + strconv.Itoa(h.profileSeq)
	h.profileSeq++

	return name
}

// createProfile creates the profile name with a small document.
func (h *rtHarness) createProfile(name string) {
	h.t.Helper()

	h.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/profiles",
		`{"name":"`+name+`","document":"schemaVersion: 1\nvalues:\n  region: eu-west-1\n"}`, http.StatusCreated)
}

// openProfile opens the profile name with the API consumer and returns the
// session ID of the open.
func (h *rtHarness) openProfile(name string) string {
	h.t.Helper()

	var opened struct {
		SessionID string `json:"sessionId"` //nolint:tagliatelle // The apidesc camelCase rule spells an ID as Id; sessionId is the wire name.
	}

	h.decode(h.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/profiles/"+name+"/open",
		`{"consumer":"api"}`, http.StatusCreated), &opened)

	if opened.SessionID == "" {
		h.t.Fatalf("the open of %s gave no session", name)
	}

	return opened.SessionID
}

// readSession reads the open session id.
func (h *rtHarness) readSession(id string) {
	h.t.Helper()

	h.call(http.MethodGet, "/api/dustpan/v1/namespaces/acme/profile-sessions/"+id, "", http.StatusOK)
}

func (h *rtHarness) ensureJobsPool() {
	h.t.Helper()
	if !h.jobPool {
		h.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/runner-pools",
			`{"name":"ci","purpose":"jobs"}`, http.StatusCreated)

		h.jobPool = true
	}
}

// startPlanJob starts a plan job on the workspace and returns its ID. The first
// call creates the runner pool of the job flows.
func (h *rtHarness) startPlanJob() string {
	h.t.Helper()

	h.ensureJobsPool()

	answer := h.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs",
		`{"unit":{"tool":"opentofu","name":"web"},"operation":"plan","pool":"ci",`+
			`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"round trips"}`,
		http.StatusCreated)

	var doc struct {
		ID string `json:"id"`
	}

	h.decode(answer, &doc)

	if doc.ID == "" {
		h.t.Fatalf("job answer %s has no id", answer)
	}

	return doc.ID
}

// lock locks the workspace.
func (h *rtHarness) lock() {
	h.t.Helper()

	h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/actions/lock",
		`{"data":{"attributes":{"reason":"round trips"}}}`, http.StatusOK)
}

// unlock unlocks the workspace.
func (h *rtHarness) unlock() {
	h.t.Helper()

	h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/actions/unlock", "", http.StatusOK)
}

// upload declares a state version and puts its content: two requests.
func (h *rtHarness) upload() {
	h.t.Helper()

	h.serial++

	sums := stateSums()
	if h.serial > len(sums) {
		h.t.Fatalf("the flows upload %d states, and the table of sums holds %d", h.serial, len(sums))
	}

	content := `{"version":4,"terraform_version":"1.9.0","serial":` + strconv.Itoa(h.serial) +
		`,"lineage":"round-trips","outputs":{},"resources":[]}`

	answer := h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/state-versions",
		`{"data":{"attributes":{"serial":`+strconv.Itoa(h.serial)+`,"lineage":"round-trips","md5":"`+
			sums[h.serial-1]+`"}}}`, http.StatusCreated)

	match := uploadURLMember.FindStringSubmatch(answer)
	if match == nil {
		h.t.Fatalf("state version answer %s has no upload URL", answer)
	}

	// The URL names the public host of the server. The test sends the PUT to
	// the listener of the server.
	target, err := url.Parse(match[1])
	if err != nil {
		h.t.Fatalf("upload URL %q: %v", match[1], err)
	}

	status, put := h.send(http.MethodPut, h.cluster.URL(0)+target.RequestURI(), "", content)
	if status != http.StatusOK {
		h.t.Fatalf("PUT upload = %d %s, want %d", status, put, http.StatusOK)
	}
}

// deployment returns a Pulumi deployment of n resources.
func deployment(n int) string {
	var sb strings.Builder

	sb.WriteString(`{"manifest":{"version":3},"resources":[`)
	sb.WriteString(
		`{"urn":"urn:pulumi:dev::web::pulumi:pulumi:Stack::web-dev","type":"pulumi:pulumi:Stack","outputs":{}}`,
	)

	for i := range n {
		fmt.Fprintf(&sb, `,{"urn":"urn:pulumi:dev::web::aws:s3/bucket:Bucket::res-%[1]d",`+
			`"type":"aws:s3/bucket:Bucket","custom":true,"id":"res-%[1]d","inputs":{"name":"res-%[1]d"},"outputs":{}}`, i)
	}

	sb.WriteString(`]}`)

	return sb.String()
}

// updateRun is one started update.
type updateRun struct {
	path  string
	lease string
}

// startUpdate creates and starts an update of the stack of the harness: two
// requests.
func (h *rtHarness) startUpdate() updateRun {
	h.t.Helper()

	base := "/api/stacks/acme/web/" + h.stack + "/update"

	var created struct {
		UpdateID string `json:"updateID"`
	}

	h.decode(h.call(http.MethodPost, base, "{}", http.StatusOK), &created)

	var started struct {
		Token string `json:"token"`
	}

	h.decode(h.call(http.MethodPost, base+"/"+created.UpdateID, "{}", http.StatusOK), &started)

	if started.Token == "" {
		h.t.Fatal("the start of the update gave no lease token")
	}

	return updateRun{path: base + "/" + created.UpdateID, lease: started.Token}
}

// save sends a verbatim checkpoint with the sequence number seq.
func (h *rtHarness) save(run updateRun, seq int) {
	h.t.Helper()

	body := `{"version":3,"untypedDeployment":{"version":3,"deployment":` + deployment(3) +
		`},"sequenceNumber":` + strconv.Itoa(seq) + `}`

	status, answer := h.send(http.MethodPatch, h.cluster.URL(0)+run.path+"/checkpointverbatim",
		"update-token "+run.lease, body)
	if status != http.StatusOK {
		h.t.Fatalf("checkpoint save %d = %d %s, want %d", seq, status, answer, http.StatusOK)
	}
}

// events posts one batch of n engine events, with the sequences 0 to n-1.
func (h *rtHarness) events(run updateRun, n int) {
	h.t.Helper()

	var b strings.Builder

	b.WriteString(`{"events":[`)

	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}

		b.WriteString(`{"sequence":` + strconv.Itoa(i) + `,"timestamp":1,"diagnosticEvent":{"message":"line ` +
			strconv.Itoa(i) + `","severity":"info"}}`)
	}

	b.WriteString(`]}`)

	status, answer := h.send(http.MethodPost, h.cluster.URL(0)+run.path+"/events/batch",
		"update-token "+run.lease, b.String())
	if status != http.StatusOK {
		h.t.Fatalf("event batch of %d = %d %s, want %d", n, status, answer, http.StatusOK)
	}
}

// complete ends the update.
func (h *rtHarness) complete(run updateRun) {
	h.t.Helper()

	status, answer := h.send(http.MethodPost, h.cluster.URL(0)+run.path+"/complete",
		"update-token "+run.lease, `{"status":"succeeded"}`)
	if status != http.StatusOK {
		h.t.Fatalf("complete = %d %s, want %d", status, answer, http.StatusOK)
	}
}

// newStack gives the harness a fresh stack, so that each run of a flow starts
// from the same state.
func (h *rtHarness) newStack() {
	h.t.Helper()

	h.nextStack++
	h.stack = "rt" + strconv.Itoa(h.nextStack)
	h.createStack(h.stack)
}

// measureStackCall measures one call of the admin to the stack of the harness,
// at the path of the stack with suffix.
func (h *rtHarness) measureStackCall(method, suffix, body string, want int) {
	h.t.Helper()

	path := "/api/stacks/acme/web/" + h.stack + suffix
	h.measure(func() { h.call(method, path, body, want) })
}

// stageFile stages one file of a registry publish and returns its upload token.
func (h *rtHarness) stageFile(data []byte) string {
	h.t.Helper()

	req, err := http.NewRequestWithContext(h.t.Context(), http.MethodPost,
		h.cluster.URL(0)+"/api/dustpan/v1/namespaces/acme/registry/uploads", bytes.NewReader(data))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+servertest.Token)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("stage file: %v", err)
	}

	answer, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil || readErr != nil {
		h.t.Fatalf("read answer of the stage: %v %v", readErr, closeErr)
	}

	if resp.StatusCode != http.StatusCreated {
		h.t.Fatalf("stage file = %d %s, want %d", resp.StatusCode, answer, http.StatusCreated)
	}

	var doc struct {
		Upload string `json:"upload"`
	}

	h.decode(string(answer), &doc)

	if doc.Upload == "" {
		h.t.Fatalf("stage answer %s has no upload token", answer)
	}

	return doc.Upload
}

// publishRequest is the path and the body of a publish request.
type publishRequest struct {
	path, body string
}

// stageRelease registers a new signing key, stages the files of a new provider
// release with the number of archives, one for each platform, and returns the
// path and the body of its publish request.
// The key and the staging do not count: the flow measures the publish only.
func (h *rtHarness) stageRelease(archives int) publishRequest {
	h.t.Helper()

	h.releaseSeq++

	signer := pgpfixture.NewSigner(h.t)

	key, err := json.Marshal(map[string]string{"armoredPublicKey": string(signer.Key.Armored)})
	if err != nil {
		h.t.Fatalf("marshal key: %v", err)
	}

	h.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/registry/keys", string(key), http.StatusCreated)

	version := "1.0." + strconv.Itoa(h.releaseSeq)
	manifestName := "terraform-provider-payments_" + version + "_manifest.json"
	sumsName := "terraform-provider-payments_" + version + "_SHA256SUMS"

	manifest := []byte(`{"version":1,"metadata":{"protocol_versions":["5.0"]}}`)
	manifestSum := sha256.Sum256(manifest)
	sums := []byte(hex.EncodeToString(manifestSum[:]) + "  " + manifestName + "\n")

	// The manifest, the archives, the checksums and the signature.
	files := make([]map[string]string, 0, archives+releaseFilesBesideArchives)
	files = append(files, map[string]string{
		"role": "manifest", "name": manifestName, "upload": h.stageFile(manifest),
	})

	for i := range archives {
		name := "terraform-provider-payments_" + version + "_linux_arch" + strconv.Itoa(i) + ".zip"
		data := h.providerArchive(version, i)
		sum := sha256.Sum256(data)
		sums = append(sums, hex.EncodeToString(sum[:])+"  "+name+"\n"...)
		files = append(files, map[string]string{"role": "archive", "name": name, "upload": h.stageFile(data)})
	}

	files = append(files,
		map[string]string{"role": "sums", "name": sumsName, "upload": h.stageFile(sums)},
		map[string]string{
			"role": "signature", "name": sumsName + ".sig", "upload": h.stageFile(signer.Detach(h.t, sums)),
		},
	)

	request, err := json.Marshal(map[string]any{
		"protocols": []string{"5.0"},
		"files":     files,
	})
	if err != nil {
		h.t.Fatalf("marshal publish: %v", err)
	}

	return publishRequest{
		path: "/api/dustpan/v1/namespaces/acme/registry/providers/payments/versions/" + version,
		body: string(request),
	}
}

// providerArchive returns the archive of the provider binary of version. Each
// number gives other content.
func (h *rtHarness) providerArchive(version string, number int) []byte {
	h.t.Helper()

	var zipped bytes.Buffer

	zw := zip.NewWriter(&zipped)

	entry, err := zw.Create("terraform-provider-payments_v" + version)
	if err != nil {
		h.t.Fatalf("make the archive: %v", err)
	}

	if _, err = entry.Write([]byte("#!/bin/sh\nexit " + strconv.Itoa(number) + "\n")); err != nil {
		h.t.Fatalf("write the archive: %v", err)
	}

	if err = zw.Close(); err != nil {
		h.t.Fatalf("close the archive: %v", err)
	}

	return zipped.Bytes()
}

type rtTrigger struct {
	ID string `json:"id"`
}

// saveFollows gives each warm-up and measured request one trigger on web.
// The caller deletes it before the next cycle.
func (h *rtHarness) saveFollows() (string, rtTrigger) {
	h.t.Helper()

	h.ensureJobsPool()
	h.token = h.storedTokensWithRole("admin")[0]
	path := "/api/dustpan/v1/namespaces/acme/units/" + h.unitID("web") + "/triggers"
	body := `{"kind":"follows","source":{"id":"` + h.unitID("web/base") + `"}}`

	var saved rtTrigger
	h.decode(h.call(http.MethodPost, path, body, http.StatusCreated), &saved)
	if saved.ID == "" {
		h.t.Fatal("the saved follows trigger has no ID")
	}

	return path, saved
}

func (h *rtHarness) readTriggerList() {
	h.t.Helper()

	path, saved := h.saveFollows()
	var list struct {
		Triggers []rtTrigger `json:"triggers"`
	}
	h.measure(func() {
		h.decode(h.call(http.MethodGet, path, "", http.StatusOK), &list)
	})
	if len(list.Triggers) != 1 || list.Triggers[0].ID != saved.ID {
		h.t.Fatal("the list must contain just the saved trigger")
	}
	h.call(http.MethodDelete, path+"/"+saved.ID, "", http.StatusNoContent)
}

func (h *rtHarness) readTriggerDetail() {
	h.t.Helper()

	path, saved := h.saveFollows()
	var got rtTrigger
	h.measure(func() {
		h.decode(h.call(http.MethodGet, path+"/"+saved.ID, "", http.StatusOK), &got)
	})
	if got.ID != saved.ID {
		h.t.Fatal("the trigger ID differs from the saved ID")
	}
	h.call(http.MethodDelete, path+"/"+saved.ID, "", http.StatusNoContent)
}

func (h *rtHarness) fireTrigger(path, key string) string {
	h.t.Helper()

	const body = `{"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"round trips"}`
	status, answer := h.sendWithKey(http.MethodPost, h.cluster.URL(0)+path+"/fire", "Bearer "+h.token, body, key)
	if status != http.StatusCreated {
		h.t.Fatalf("fire trigger = %d %s, want 201", status, answer)
	}

	return answer
}

func (h *rtHarness) triggerJobs() []job.Job {
	h.t.Helper()

	page, err := h.cluster.Store(h.t, 0).Jobs().List(h.t.Context(), job.Filter{
		Namespace: "acme", UnitID: "", States: nil, Limit: warmCycles + 2, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	})
	if err != nil || len(page.Damaged) != 0 || page.After != "" {
		h.t.Fatalf("incomplete job list: %v, damaged rows: %d, more: %t", err, len(page.Damaged), page.After != "")
	}

	return page.Jobs
}

func (h *rtHarness) checkTriggerJob(answer, triggerID string, want int) job.ID {
	h.t.Helper()

	type firedJob struct {
		ID job.ID `json:"id"`
	}

	var got struct {
		Job firedJob `json:"job"`
	}
	h.decode(answer, &got)

	jobs := h.triggerJobs()
	if len(jobs) != want {
		h.t.Fatalf("got %d jobs, want %d", len(jobs), want)
	}

	// List returns the newest job first.
	j := &jobs[0]
	if got.Job.ID == "" || j.ID != got.Job.ID {
		h.t.Fatalf("fire returned job %q, want %q", got.Job.ID, j.ID)
	}

	if j.Spec.Unit.UnitID() != h.unitID("web") || j.Spec.Operation != job.OperationPlan || j.Source != job.SourceAPI {
		h.t.Fatal("want a manual plan for web")
	}

	h.checkTriggerCaller(j, triggerID)

	return got.Job.ID
}

func (h *rtHarness) checkTriggerCaller(j *job.Job, triggerID string) {
	h.t.Helper()

	if j.StartedBy != "round-trips-bot-"+strconv.Itoa(h.bots) || j.StartedByID != h.botID {
		h.t.Fatal("the current caller did not start the job")
	}

	if j.Trigger == nil || j.Trigger.ID != triggerID || j.Trigger.Saver != j.StartedBy {
		h.t.Fatal("the job does not refer to the saved trigger and its saver")
	}

	// Check the caller key so the one-minute fallback cannot hide a missing header.
	sum := sha256.Sum256([]byte(j.StartedBy + "\x00fire-" + triggerID))
	if j.IdempotencyKey != "k1:"+hex.EncodeToString(sum[:]) {
		h.t.Fatal("the job does not use the caller's idempotency key")
	}
}

func (h *rtHarness) measureTriggerFire() {
	h.t.Helper()

	path, saved := h.saveFollows()
	target := path + "/" + saved.ID
	want := len(h.triggerJobs()) + 1

	var answer string
	h.measure(func() { answer = h.fireTrigger(target, "fire-"+saved.ID) })
	h.checkTriggerJob(answer, saved.ID, want)
	h.call(http.MethodDelete, target, "", http.StatusNoContent)
}

func (h *rtHarness) measureTriggerReplay() {
	h.t.Helper()

	path, saved := h.saveFollows()
	target := path + "/" + saved.ID
	want := len(h.triggerJobs()) + 1
	first := h.checkTriggerJob(h.fireTrigger(target, "fire-"+saved.ID), saved.ID, want)

	var answer string
	h.measure(func() { answer = h.fireTrigger(target, "fire-"+saved.ID) })

	if h.checkTriggerJob(answer, saved.ID, want) != first {
		h.t.Fatal("the replay returned a different job")
	}

	h.call(http.MethodDelete, target, "", http.StatusNoContent)
}

// requestFlow is one request flow and its budget. The run measures its body
// only: the setup and the cleanup of a flow do not count.
type requestFlow struct {
	name   string
	budget int
	run    func(h *rtHarness)
}

// requestFlows returns the request flows and their budgets, in the order that
// they run.
//
// A lock reads the facts of its unit in one read transaction and the gate
// rows of its unit in a second one, one time for the access limits and the
// gates together. Both key on the stable ID of the unit and not on its name:
// the read of the facts first reads that ID from the inventory, and the read
// of the gate rows finds it in its transaction. So "lock" and "lock, upload
// and unlock" each hold 2 round trips for those reads.
//
// The warm-up leaves a current state version. Each upload spends 1 round
// trip on ValidPublication to check that the version belongs to the locked
// workspace and is final. At Read Committed, WorkspaceForPublication can
// wait for another writer and return its new pointer. A separate statement
// sees the version that writer committed while we waited. This takes
// "lock, upload and unlock" from 163 to 164 trips. "opentofu upload" takes
// 61 trips and still fits its budget of 63.
//
// Each save of a workspace lock also writes the last released lock of the
// workspace to its inventory row, with one update in the same transaction.
// So "lock" and "unlock" each hold 1 round trip for that write, and "lock,
// upload and unlock" holds 2.
//
// A lock and the declare of a state version refuse a workspace that no
// collection holds. Each check uses the membership that the read of the
// workspace returns, so it holds no round trip of its own.
//
// Each check of the state.write gates first reads the principal record of the
// caller with one query, for its groups and its break-glass mark. So "lock",
// "lock, upload and unlock" and each pulumi flow that meets the gates hold 1
// round trip for that read.
//
// Each Evaluate of the state.write gates also reads the installation kind
// once, to apply the approver rules of a dev or a production installation. So
// "lock", "lock, upload and unlock" and each pulumi flow that meets the gates
// hold 1 round trip for that read.
//
// Each write that moves the state of a unit writes its state version to
// unit_state with one statement in the transaction of the write. A final
// version also reads the jobs of the unit that wait for one. So "opentofu
// upload" and "pulumi checkpoint save" each hold 1 round trip for the write,
// "unlock" holds 2 for the final version of the release, and "pulumi cancel"
// and the other pulumi flows that end an update hold up to 4 for their writes
// and their final version.
//
// Each create and each start of an update asks which collection holds the
// stack, to refuse a stack in no collection before the update exists and
// before it takes its lease. The lookup is 1 round trip
// (GetUnitCollectionByName). The service pays it once in Updates.Create and
// once in Updates.Start. So "pulumi update cycle", "pulumi stack import" and
// "pulumi stack restore" each pay it twice. The writes of a running update (the
// checkpoints and the journal batches) pay nothing for this check: the store
// makes it in the transaction of the write, in the statement that already
// reads the stack.
//
// The end of an update reads the job that started it, in the transaction of the
// write, so that a job that ended cannot write. This is 1 round trip
// (GetUpdateJob) in "pulumi update cycle" and in "pulumi stack restore". An update
// that a job started pays 2 more, for its claim and for the clock.
//
// Each start of a mutating update also reads the manual locks that cover the
// stack in the transaction of the start, so that a lock that commits after the
// check of the service is still seen. So "pulumi update cycle", "pulumi stack
// import" and "pulumi stack restore" each hold 1 round trip for that read.
func requestFlows() []requestFlow {
	return []requestFlow{
		{
			"opentofu upload",
			51 + 2*reachSettingReadTrips + allowlistSwitchReadTrips + blobSweepAuthorizeTrips,
			func(h *rtHarness) {
				h.token = h.storedTokens()[0]
				h.lock()
				h.measure(h.upload)
				h.unlock()
			},
		},
		// The base is 86 plus two reads of the reach setting. A save of a
		// trigger checks the access of the caller on the unit through its
		// collection, and checks the trigger limits three times: in the
		// handler, in the manager and in the write transaction, which also
		// reads the follows edges for the loop check. Each check of the limits
		// reads the limit settings and the count of the triggers of the unit.
		// The write commits the trigger row and its audit entry, and the answer
		// reads the unit and the saver again.
		// The jobs pool check adds triggerPoolCheckTrips before the write. The
		// write transaction reads the pools one more time under the lock of the
		// namespace, so that the last pool cannot go away before the commit.
		// The answer to a push trigger shows its paths, so the save also reads
		// the settings record of the unit.
		{
			"trigger save",
			86 + 2*reachSettingReadTrips + triggerPoolCheckTrips + 1 + unitSettingsReadTrips,
			func(h *rtHarness) {
				h.ensureJobsPool()
				h.token = h.storedTokensWithRole("admin")[0]
				path := "/api/dustpan/v1/namespaces/acme/units/" + h.unitID("web") + "/triggers"
				var saved struct {
					ID string `json:"id"`
				}
				h.measure(func() {
					h.decode(
						h.call(http.MethodPost, path, `{"kind":"review-request-push"}`, http.StatusCreated),
						&saved,
					)
				})
				h.call(http.MethodDelete, path+"/"+saved.ID, "", http.StatusNoContent)
			},
		},
		// On warm PostgreSQL each GET read two settings (4 trips) and
		// spent its last 33 trips loading the saver, checking access and
		// resolving the follows source. The list took 30 more trips up to
		// and including ListTriggersOfUnit. It reads the unit once more
		// than the detail (4 trips).
		{"trigger list", 63 + settingReadTrips + reachSettingReadTrips, (*rtHarness).readTriggerList},
		// The detail took 27 other trips. It calls GetTrigger twice,
		// once to resolve the route and once in the manager.
		{"trigger detail", 60 + settingReadTrips + reachSettingReadTrips, (*rtHarness).readTriggerDetail},
		// On warm PostgreSQL both POSTs took 167 trips through GetJobByKey.
		// A new job took 4 more checks, 3 operation and job writes,
		// 3 audit trips and a commit. A replay only had to commit.
		// The job service checks the two actions of the fire again directly before
		// the write, because a grant can change while the Git host answers. The
		// check reads the subjects and the reach setting again, and then the
		// grants, the access limits and the gates for each action.
		// The last three reads of each are the groups of the saver and the setting
		// of installation grants, which the saver check reads again.
		{"trigger fire", 167 + 4 + 3 + 3 + 1 + lateStartCheckTrips + 3, (*rtHarness).measureTriggerFire},
		{"trigger fire replay", 167 + 1 + lateStartCheckTrips + 3, (*rtHarness).measureTriggerReplay},
		{"lock", 34 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			h.measure(h.lock)
			h.unlock()
		}},
		// The budget is 49 plus two reads of the reach setting. The cancel reads
		// the job and its pool, ends the durable operation of the job, writes the
		// job row and its audit entry in one transaction, and reads the pool
		// again for the answer. The write of a job row that moves the job to a
		// terminal state also reads the accepted claims of the job, 1 round
		// trip, to end them in the same transaction. The first reach-setting
		// read (ListSettings, GetSettingsState, 2 trips) is the authorization at
		// the start of the request. The second reach-setting read is the
		// post-commit answer path in internal/api/jobs/serve.go answerStartedJob
		// and poolName, which reads the runner pool after the cancel commit; that
		// step reads the reach setting again without the access request cache.
		// The end of the job also appends its notification in the same
		// transaction, noticeTrips round trips.
		{"job cancel", 49 + noticeTrips + 2*reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			jobID := h.startPlanJob()
			h.measure(func() {
				h.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs/"+jobID+"/cancel",
					`{"reason":"round trips"}`, http.StatusOK)
			})
		}},
		// The budget is 43. The path reads the session, the claim and its
		// operation, the job and its starter, checks the grant of the starter,
		// and then issues the token and its audit entry in one transaction
		// that rereads the job, the operation and the starter.
		{"job session credentials", 43 + reachSettingReadTrips + 2*allowlistSwitchReadTrips, func(h *rtHarness) {
			sess := h.jobSession()
			h.measure(func() { h.credentials(sess) })
		}},
		{"unlock", 13 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			h.lock()
			h.measure(h.unlock)
		}},
		{
			"lock, upload and unlock",
			146 + 4*reachSettingReadTrips + 3*allowlistSwitchReadTrips + blobSweepAuthorizeTrips,
			func(h *rtHarness) {
				h.token = h.storedTokens()[0]
				h.measure(func() {
					h.lock()
					h.upload()
					h.unlock()
				})
			},
		},
		{
			"pulumi checkpoint save",
			14 + reachSettingReadTrips + allowlistSwitchReadTrips,
			func(h *rtHarness) {
				h.newStack()
				run := h.startUpdate()
				h.measure(func() { h.save(run, 1) })
				h.complete(run)
			},
		},
		// The base of the budget is 90. The create meets the gates of
		// state.write, which holds 20 round trips: the principal record, the
		// unit facts, the gate configuration, the installation kind and the
		// decision record. The second save replaces the previous checkpoint
		// blob without a delete: the save holds no delete lease, which held 9
		// round trips, and the mark of the replaced blob holds 1.
		// The transaction of the create writes
		// the record of the item key of the update, which seals its event
		// payloads at rest: a read of the record, a read of the namespace, the
		// insert and a read back. The item key transaction also arms its
		// attempt deadline with one set_config: one more round trip. The start
		// reads the stack one time, so that the manual lock check matches the
		// lock by the stable ID of the stack, not by its name.
		{
			"pulumi update cycle",
			92 + 5*reachSettingReadTrips + 3*allowlistSwitchReadTrips,
			func(h *rtHarness) {
				h.newStack()
				h.measure(func() {
					run := h.startUpdate()
					h.save(run, 1)
					h.save(run, 2)
					h.complete(run)
				})
			},
		},
		// The budget is 11. The batch opens the item key of the update one
		// time for all its events: a read of the key record and a read of
		// the namespace, then one seal for each event in memory. The store
		// writes all rows of the batch with one insert, so the count does not
		// grow with the number of events.
		{
			"pulumi event batch of 1000 events",
			11 + reachSettingReadTrips + allowlistSwitchReadTrips,
			func(h *rtHarness) {
				h.newStack()
				run := h.startUpdate()
				h.measure(func() { h.events(run, eventBatchSize) })
				h.complete(run)
			},
		},
		// The stack rm, import, restore, rename and cancel each meet the gates
		// of state.write before the write: one read of the unit facts, one read
		// of the gate configuration for the access limits and the gates
		// together, and the write of the decision record with one statement in
		// its own fenced transaction are part of each budget. A stack is in a
		// collection, so each of these flows also reads or deletes the
		// membership of the unit: one more round trip in each budget. The
		// manual lock check of each flow reads the stack one time, so that it
		// matches the lock by the stable ID of the stack, not by its name: one
		// more round trip in each budget. The import and the restore write the
		// state of a unit, so the item key transaction of each arms its attempt
		// deadline with one set_config: one more round trip in each of their
		// budgets.
		// A stack delete counts declared followers inside the delete transaction.
		{"pulumi stack rm", 42 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			h.newStack()
			h.measureStackCall(http.MethodDelete, "", "", http.StatusNoContent)
		}},
		{"pulumi stack import", 75 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			h.newStack()
			body := `{"version":3,"deployment":` + deployment(3) + `}`
			h.measureStackCall(http.MethodPost, "/import", body, http.StatusOK)
		}},
		// The restore appends its audit entry in the transaction that ends the
		// restore update: one read of the namespace, one read of the last entry
		// of the chain and one insert.
		{"pulumi stack restore", 80 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			h.newStack()
			run := h.startUpdate()
			h.save(run, 1)
			h.complete(run)
			h.measureStackCall(http.MethodPost, "/restore/1", "", http.StatusOK)
		}},
		// The rename appends its audit entry in the transaction of the rename:
		// one read of the namespace, one read of the last entry of the chain and
		// one insert.
		{"pulumi stack rename", 42 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			h.newStack()
			body := `{"newName":"` + h.stack + `-renamed"}`
			h.measureStackCall(http.MethodPost, "/rename", body, http.StatusOK)
		}},
		// The list reads the break-glass accounts, their passkeys and grants,
		// and the working count. The budget of 5 is measured with PostgreSQL:
		// 5 round trips. The route also reads the reach setting twice, once
		// for the authorizer of the route and once for the principal service
		// that lists the persons, which adds 2 * reachSettingReadTrips. The
		// test state of the accounts adds 1 read of the last sign-ins and one
		// read of the setting of the test period (settingReadTrips).
		{
			"break-glass list", 5 + 1 + 2*reachSettingReadTrips + settingReadTrips + allowlistSwitchReadTrips,
			func(h *rtHarness) {
				h.measure(func() {
					h.call(http.MethodGet, "/api/dustpan/v1/break-glass/accounts", "", http.StatusOK)
				})
			},
		},
		{"pulumi cancel", 36 + reachSettingReadTrips + 1, func(h *rtHarness) {
			h.newStack()
			run := h.startUpdate()
			h.measure(func() { h.call(http.MethodPost, run.path+"/cancel", "", http.StatusOK) })
		}},
		// The budget is 33. The wrapper reads the profile in a fenced
		// transaction to authorize the object of the profile (4). The open
		// reads the root again in a fenced transaction (4), reads the
		// namespace (1), and resolves the root, its revision, its retraction,
		// the sources and the reads of the revision in another fenced transaction (8).
		// The seal reads the data key of the root and makes it on the first
		// open of the profile (7). The write stores the session and its audit
		// entry in the fenced transaction of the namespace (9), which rereads
		// the root.
		{"profile open", 33 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			name := h.nextProfile()
			h.createProfile(name)
			h.measure(func() { h.openProfile(name) })
		}},
		// The budget is 9. The wrapper reads the session in a fenced
		// transaction (4) to authorize the profile that the session opened:
		// a grant on one profile reaches its sessions. The read runs in a
		// fenced transaction (8) and reads the data key of the root to unseal
		// the session (9).
		{"profile session read", 9 + reachSettingReadTrips + allowlistSwitchReadTrips, func(h *rtHarness) {
			name := h.nextProfile()
			h.createProfile(name)
			id := h.openProfile(name)
			h.measure(func() { h.readSession(id) })
		}},
		// The sweep poll and report flow polls a sweep as a runner of a sweep
		// pool and uploads its report, which ends the sweep. The budget counts
		// the poll, the handoff, the session exchange and the report upload.
		// The session exchange reads the handoff token and its claim once before
		// it keeps the nonce (7 round trips), and again when it opens the session.
		// It was set from a run on PostgreSQL; lower it when the count drops.
		{"sweep poll and report", 150, func(h *rtHarness) {
			h.ensureSweepPool()
			sweepID := h.startSweepScan()
			h.measure(func() { h.pollAndReportSweep(sweepID) })
		}},
		// Warm PostgreSQL 18 counts exclude setup, readback and cleanup.
		{"schedule replace", 137, func(h *rtHarness) {
			path := h.saveSchedule()
			h.measure(func() {
				h.call(http.MethodPut, path, `{"kind":"schedule","frequency":{"preset":"weekly"}}`, http.StatusOK)
			})
			h.checkSchedule(path, "weekly")
			h.call(http.MethodDelete, path, "", http.StatusNoContent)
		}},
		{"schedule delete", 45, func(h *rtHarness) {
			path := h.saveSchedule()
			h.measure(func() {
				h.call(http.MethodDelete, path, "", http.StatusNoContent)
			})
			h.call(http.MethodGet, path, "", http.StatusNotFound)
		}},
	}
}

// registryPublishFlows are the request flows of the publish of a provider
// release.
func registryPublishFlows() []requestFlow {
	return []requestFlow{
		// The budget is registryPublishTrips. The publish reads the staged files from the blob
		// store, unpacks the archive and writes the release with its audit entry.
		// The check of the namespace object reads the reach setting twice, once
		// for the route and once for the check of the service, which adds
		// 2 * reachSettingReadTrips.
		//
		// The publish holds its content blobs before it copies them, which adds
		// publishHoldTrips. The count does not grow with the files of the
		// release.
		{"registry publish", registryPublishTrips, func(h *rtHarness) {
			req := h.stageRelease(1)
			h.measure(func() { h.call(http.MethodPut, req.path, req.body, http.StatusOK) })
		}},
		// The budget is the same as for one archive.
		{"registry publish of many archives", registryPublishTrips, func(h *rtHarness) {
			req := h.stageRelease(manyArchives)
			h.measure(func() { h.call(http.MethodPut, req.path, req.body, http.StatusOK) })
		}},
	}
}

// TestRoundTripsOfRequests counts the round trips of each request flow on a
// warm server. Each flow has its own server.
func TestRoundTripsOfRequests(t *testing.T) {
	t.Parallel()

	for _, flow := range append(requestFlows(), registryPublishFlows()...) {
		t.Run(flow.name, func(t *testing.T) {
			t.Parallel()

			h := newRoundTripHarness(t, traceRequest, dustpan.WithPublicURL("https://dustpan.example.com"))
			h.workspace = h.createWorkspace("web")
			h.createStack("base")

			h.warm = true
			for range warmCycles {
				flow.run(h)
			}

			h.warm = false
			h.trips = nil
			flow.run(h)

			if h.trips == nil {
				t.Fatalf("%s: the flow measured nothing", flow.name)
			}

			checkBudget(t, flow.name, withoutTimerReads(withoutPrepares(h.trips)), flow.budget)
		})
	}
}

// saveSchedule returns the path of a fresh daily schedule for one flow cycle.
func (h *rtHarness) saveSchedule() string {
	h.t.Helper()

	h.ensureJobsPool()
	h.token = h.storedTokensWithRole("admin")[0]
	path := "/api/dustpan/v1/namespaces/acme/units/" + h.unitID("web") + "/triggers"
	var saved struct {
		ID string `json:"id"`
	}
	const daily = `{"kind":"schedule","frequency":{"preset":"daily"}}`
	h.decode(h.call(http.MethodPost, path, daily, http.StatusCreated), &saved)
	if saved.ID == "" {
		h.t.Fatal("the saved schedule has no ID")
	}

	path += "/" + saved.ID
	h.checkSchedule(path, "daily")

	return path
}

func (h *rtHarness) checkSchedule(path, preset string) {
	h.t.Helper()

	type frequency struct {
		Preset string `json:"preset"`
	}
	var saved struct {
		Kind      string    `json:"kind"`
		Frequency frequency `json:"frequency"`
	}
	h.decode(h.call(http.MethodGet, path, "", http.StatusOK), &saved)
	if saved.Kind != "schedule" || saved.Frequency.Preset != preset {
		h.t.Fatalf("want a schedule with the %s preset", preset)
	}
}

// seedUnits creates stacks and workspaces until the namespace holds count of
// each. Each stack gets one finished update with one checkpoint, and each
// workspace gets one locked and unlocked state version, so that the tables of
// updates, checkpoints, events, history, state versions and audit entries hold
// rows that grow with the count, and not only the tables of the units.
func (h *rtHarness) seedUnits(count int) {
	h.t.Helper()

	for ; h.nextStack < count; h.nextStack++ {
		name := "s" + strconv.Itoa(h.nextStack)
		h.createStack(name)

		h.stack = name
		run := h.startUpdate()
		h.save(run, 1)
		h.complete(run)

		h.workspace = h.createWorkspace("w" + strconv.Itoa(h.nextStack))
		h.serial = 0

		h.lock()
		h.upload()
		h.unlock()
	}
}

// settle waits until the operation at path ends, and fails the test when it
// does not succeed. A state in running names an operation that still works.
func (h *rtHarness) settle(path string, running ...string) {
	h.t.Helper()

	deadline := time.Now().Add(settleLimit)

	for time.Now().Before(deadline) {
		var doc struct {
			State string `json:"state"`
			Error string `json:"error"`
		}

		h.decode(h.call(http.MethodGet, path, "", http.StatusOK), &doc)

		switch {
		case doc.State == "succeeded":
			return
		case slices.Contains(running, doc.State):
			select {
			case <-h.t.Context().Done():
				h.t.Fatalf("wait for %s: %v", path, h.t.Context().Err())
			case <-time.After(settleEvery):
			}
		default:
			h.t.Fatalf("%s ended in state %q: %s", path, doc.State, doc.Error)
		}
	}

	h.t.Fatalf("%s did not end in time", path)
}

// settleOperations waits until no backup or restore operation runs or waits.
// The state of a backup or a restore reads succeeded before the runner ends
// the claim of its operation, and the end of the claim makes 4 more round
// trips (lock, clock, end, commit). The end of the claim is the last write of
// the flow, so after this wait the trace holds all of the flow.
func (h *rtHarness) settleOperations() {
	h.t.Helper()

	deadline := time.Now().Add(settleLimit)

	for time.Now().Before(deadline) {
		ended := 0

		for _, kind := range []durable.Kind{backup.OperationKind, backup.RestoreOperationKind} {
			ops, err := h.cluster.Operations(h.t, 0).
				List(h.t.Context(), durable.Filter{Kind: kind, States: nil, Limit: 0})
			if err != nil {
				h.t.Fatalf("list %s operations: %v", kind, err)
			}

			if !slices.ContainsFunc(ops, func(op durable.Operation) bool { return !op.State.Terminal() }) {
				ended++
			}
		}

		if ended == 2 {
			return
		}

		select {
		case <-h.t.Context().Done():
			h.t.Fatalf("wait for the end of the operations: %v", h.t.Context().Err())
		case <-time.After(settleEvery):
		}
	}

	h.t.Fatal("the backup and restore operations did not end their claims in time")
}

// backupRun holds the round trips of a backup and of the restore of it.
type backupRun struct {
	backup  []roundTrip
	restore []roundTrip
}

// measuredRun holds the round trips of a backup and of a restore in two lists.
// The count check reads the first list. The growth rule reads the second, which
// keeps the cache reads, so that a read for each row shows.
type measuredRun struct {
	backup, restore             []roundTrip
	backupGrowth, restoreGrowth []roundTrip
}

// runBackupAndRestore runs a backup, then a restore of it.
func (h *rtHarness) runBackupAndRestore() backupRun {
	h.t.Helper()

	return h.runBackupAndRestoreWith(nil)
}

// runBackupAndRestoreWith runs a backup, then a restore of it. When
// beforeRestore is set, the restore starts after it, and the function that it
// returns runs after the restore ends, outside of the count.
func (h *rtHarness) runBackupAndRestoreWith(beforeRestore func() func()) backupRun {
	h.t.Helper()

	var out backupRun

	h.tracer.begin(traceBackup)

	var started struct {
		ID string `json:"id"`
	}

	h.decode(h.call(http.MethodPost, "/api/dustpan/v1/backups", "", http.StatusAccepted), &started)
	h.settle("/api/dustpan/v1/backups/"+started.ID, string(backup.StateRunning))
	h.settleOperations()

	out.backup = h.tracer.end()

	finish := func() {}
	if beforeRestore != nil {
		finish = beforeRestore()
	}

	h.tracer.begin(traceBackup)

	var restore struct {
		ID string `json:"id"`
	}

	h.decode(h.call(http.MethodPost, "/api/dustpan/v1/restores", `{"backupID":"`+started.ID+`"}`, http.StatusAccepted),
		&restore)
	h.settle("/api/dustpan/v1/restores/"+restore.ID, "running", "checking", "applying")
	h.settleOperations()

	out.restore = h.tracer.end()

	finish()
	checkSettingsStateBatch(h.t, out.restore)

	return out
}

// backupSizes are the data sets of the backup flow. The large set is ten
// times the small one, so a statement for each row shows in the growth check.
func backupSizes() []backupSize {
	return []backupSize{
		{name: "3 stacks and 3 workspaces", units: 3},
		{name: "30 stacks and 30 workspaces", units: 30},
	}
}

// backupSize is one data set of the backup flow: units stacks and units
// workspaces.
type backupSize struct {
	name  string
	units int
}

// TestRoundTripsOfBackup counts the round trips of a backup and of a restore
// of two data sets, and checks them against the count of the cost model and
// against the growth rule. Each size has its own server.
func TestRoundTripsOfBackup(t *testing.T) {
	t.Parallel()

	// This test measures the round trips of a backup and of a restore on
	// PostgreSQL. It skips before it registers the cleanup, because the cleanup
	// checks the runs of its subtests, and a skipped subtest writes no run.
	if os.Getenv(servertest.EnvURL) == "" {
		t.Skipf("set %s to run the multi-instance tests", servertest.EnvURL)
	}

	sizes := backupSizes()
	runs := make([]measuredRun, len(sizes))

	// The parallel subtests end before the cleanup functions of this test
	// run, so the checks read the runs after every write.
	t.Cleanup(func() {
		if t.Failed() {
			return
		}

		checkBackupRuns(t, sizes, runs)
	})

	for i, size := range sizes {
		t.Run(size.name, func(t *testing.T) {
			t.Parallel()

			target, err := fs.Open(t.TempDir())
			if err != nil {
				t.Fatalf("open backup target: %v", err)
			}

			h := newRoundTripHarness(t, traceBackup, dustpan.WithBackupTarget(target, "test"),
				dustpan.WithOperationLease(roundTripLease))
			h.seedUnits(size.units)

			run := h.runBackupAndRestore()
			runs[i] = measuredRun{
				backup:        counted(run.backup),
				restore:       counted(run.restore),
				backupGrowth:  withoutTimerLoops(withoutPrepares(run.backup)),
				restoreGrowth: withoutSwapRetries(withoutTimerLoops(withoutPrepares(run.restore))),
			}
		})
	}
}

// checkBackupRuns checks the counted runs of each size against the counts of
// the cost models and against the growth rule.
func checkBackupRuns(t *testing.T, sizes []backupSize, runs []measuredRun) {
	t.Helper()

	for i, size := range sizes {
		schema := currentSchemaCounts(t, size.units)

		checkCount(t, "backup of "+size.name, runs[i].backup, backupModel().count(schema))
		checkCount(t, "restore of "+size.name, runs[i].restore, restoreModel().count(schema))
	}

	small, large := runs[0], runs[len(runs)-1]
	reportGrowth(t, "backup", small.backupGrowth, large.backupGrowth, nil)
	reportGrowth(t, "restore", small.restoreGrowth, large.restoreGrowth, nil)

	// Mutation check on the measured runs: a statement for each stack and for
	// each workspace, added to the large run, must fail the growth rule. The
	// two cache reads are in the check, because the count leaves them out.
	for _, flow := range []struct {
		name         string
		small, large []roundTrip
		allowance    map[string]int
	}{
		{"backup", small.backupGrowth, large.backupGrowth, nil},
		{"restore", small.restoreGrowth, large.restoreGrowth, nil},
	} {
		for _, statement := range []string{"ReadOneUnit", "GetAuditChainState", "GetInstallationState"} {
			mutated := slices.Concat(flow.large, perRowTrips(statement, 2*sizes[len(sizes)-1].units))
			if len(growthProblems(flow.small, mutated, flow.allowance)) == 0 {
				t.Errorf("%s: the growth rule did not catch %s for each row", flow.name, statement)
			}
		}
	}
}

// counted returns the round trips of a backup or a restore that depend on its
// work and not on the clock.
func counted(trips []roundTrip) []roundTrip {
	return withoutSwapRetries(withoutTimerReads(withoutPrepares(trips)))
}

// swapStartSQL is the first statement of each attempt of the swap step of a
// restore: the read that checks that the staged schema exists.
const swapStartSQL = "SELECT count(*) FROM pg_namespace WHERE nspname = $1"

// swapAttemptStarts returns the index of the first statement of each attempt
// of the swap step of a restore.
func swapAttemptStarts(trips []roundTrip) []int {
	var starts []int

	for i, trip := range trips {
		if strings.HasPrefix(trip.sql, swapStartSQL) {
			starts = append(starts, i)
		}
	}

	return starts
}

// swapAttempts returns the number of attempts of the swap step of a restore.
func swapAttempts(trips []roundTrip) int {
	return len(swapAttemptStarts(trips))
}

// withoutSwapRetries returns the round trips of the last attempt of the swap
// step of a restore, and drops each earlier attempt. The swap transaction
// rolls back when PostgreSQL ends it to break a deadlock with another
// transaction on the durable tables, and the runner of durable operations
// then ends the claim of the step and runs the step again. Whether a
// transaction of the runner overlaps the swap depends on the timing of the
// machine, so a failed attempt is not work of the restore. An attempt runs
// from its first statement to the first statement of the next attempt, so
// the end of the claim after a failed attempt goes with it.
func withoutSwapRetries(trips []roundTrip) []roundTrip {
	starts := swapAttemptStarts(trips)

	if len(starts) < 2 {
		return trips
	}

	last := starts[len(starts)-1]

	return slices.Concat(trips[:starts[0]], trips[last:])
}

// schemaCounts holds the sizes that the cost of a backup and of a restore
// follow.
type schemaCounts struct {
	// tables is the number of tables that a backup exports.
	tables int
	// otherTables is the number of tables that a backup leaves out: the control
	// tables and the emptied tables.
	otherTables int
	// migrations is the number of migrations that the binary embeds.
	migrations int
	// units is the number of stacks, which is also the number of workspaces,
	// in the data set. Each workspace holds one state version.
	units int
}

// currentSchemaCounts reads the sizes from the lists that a new table must
// join: the table lists of pkg/backup and the embedded migrations.
func currentSchemaCounts(t *testing.T, units int) schemaCounts {
	t.Helper()

	names, _, err := postgres.EmbeddedMigrations()
	if err != nil {
		t.Fatalf("list embedded migrations: %v", err)
	}

	return schemaCounts{
		tables:      len(backup.Tables),
		otherTables: len(backup.ControlTables) + len(backup.EmptiedTables) + len(backup.DerivedTables()),
		migrations:  len(names),
		units:       units,
	}
}

// costModel is the cost of a flow in round trips, as a function of the schema.
// The coefficients are the measured cost of one more table, one more
// control table, one more migration and one more unit. The restore checks the columns of
// each table and counts its rows, and it applies each migration to a staging
// schema. The fixed part holds the rest of the flow.
//
// The count of a run is exact: every run counts the same round trips, also
// under load, so the test asks for the count of the model and allows no
// spread. A table with the usual cost needs no edit here. A table, a step or
// a statement that changes the count changes the model in the same change:
// change the coefficient or the fixed part, and say why.
type costModel struct {
	fixed        int
	perTable     int
	perOther     int
	perMigration int
	perUnit      int
}

// count returns the count of round trips of the flow on a schema.
func (m costModel) count(c schemaCounts) int {
	return m.fixed + m.perTable*c.tables + m.perOther*c.otherTables + m.perMigration*c.migrations +
		m.perUnit*c.units
}

// withStateVersionReads returns the model as it was before the backup read the
// state versions, the workspaces and the keys of a page with one statement
// each: the measured history predates the batch reads, and each state version
// then cost stateVersionReads statements.
func (m costModel) withStateVersionReads() costModel {
	m.perUnit = stateVersionReads

	return m
}

// withoutClaimReads returns the model as it was before the write step read
// the claim before each put: the measured history predates those reads.
func (m costModel) withoutClaimReads() costModel {
	m.fixed -= attemptClaimTrips
	m.perTable -= claimReadTrips

	return m
}

// backupModel is the cost model of a backup. Its coefficients were fitted to
// three commits that differ in tables, control tables and migrations, and a
// fourth commit checks them (see TestCostModelFitsMeasuredHistory).
//
// The write step reads the claim again right before each put under
// backups/<id>/<attempt>/ and before each delete. One read of the claim is a
// read-only transaction of 4 round trips: begin, the read of the operation,
// the read of its steps and the commit. A table file costs those 4 round
// trips more, so perTable counts 7. The fixed part holds attemptClaimTrips
// more: the write of the manifest and the other writes under the directory of
// the attempt, and the write of backups/<id>/live.json after the commit of
// the finish step. The copy of a blob
// under blobs/ reads no claim, so perUnit does not change. The first run
// deletes nothing, because the directory of the attempt is new and no old
// directory exists.
func backupModel() costModel {
	return costModel{
		fixed:        47 + attemptClaimTrips + stateBatchReadTrips,
		perTable:     3 + claimReadTrips,
		perOther:     1,
		perMigration: 0,
		perUnit:      0,
	}
}

// stateBatchReadTrips is the number of round trips of the check of the sealed
// state blobs of one page of a backup: the read of the state versions, of
// their workspaces and of their data keys, with one statement each. The count
// is the same for 3 and for 30 state versions, while a page holds at most
// stateBlobPageSize blobs.
const stateBatchReadTrips = 3

// claimReadTrips is the number of round trips of one read of the claim before
// a put under the directory of an attempt.
const claimReadTrips = 4

// blobSweepAuthorizeTrips is the number of round trips of the check of the
// grant of the blob sweep. A declare of an upload sweeps the unreferenced blobs
// of the workspace, and the sweep asks the authorizer for server:sweep-blobs
// on the installation before it lists a blob. The check reads the stored
// grants of the sweep principal. It runs once for each upload. The numbers of
// the request flows are measured with PostgreSQL.
const blobSweepAuthorizeTrips = 7

// manyArchives is the number of archives of the large provider release. With the
// checksums, the signature and the manifest it has 31 files.
const manyArchives = 28

// releaseFilesBesideArchives is the number of files of a provider release that
// are not archives: the manifest, the checksums and the signature.
const releaseFilesBesideArchives = 3

// publishHoldTrips is the number of round trips of the holds of a registry
// publish, measured with PostgreSQL. The transaction that takes the holds makes
// 6: the begin, the batch of the settings, the fence, the delete of the ended
// holds with the read of the clock, the insert with the check for a delete, and
// the commit. The transaction of the publish makes 2 more: the check of the
// holds and their delete. Each statement takes all files of the release, so the
// number is the same for each number of files.
const publishHoldTrips = 8

// registryPublishTrips is the measured budget of a registry publish: 24.
const registryPublishTrips = 11 + publishHoldTrips + 2*reachSettingReadTrips + allowlistSwitchReadTrips

// allowlistSwitchReadTrips is the number of round trips of the read of the
// switch of the IP allowlists (ipAllowlist.enabled) for one credentialed
// request. The step that admits the request reads the switch one time and
// puts the value in the context of the request. The gate of each object check
// of the request uses that value and does not read the switch again. The
// numbers of the request flows are measured with PostgreSQL.
const allowlistSwitchReadTrips = 1

// settingReadTrips is the number of round trips of one read of a setting
// through pkg/setting/service.go: ListSettings (Effective, :65) and then
// GetSettingsState (Get, :54), two statements.
const settingReadTrips = 2

// unitSettingsReadTrips is the number of round trips of one read of the
// settings record of a unit: the lookup of the unit ID and then
// GetUnitSettings.
const unitSettingsReadTrips = 2

// triggerPoolCheckTrips counts ListRunnerPools, the lookup of the saver
// and the four trips of the unit lookup. After the pool read, both the
// caller and the saver need two fresh action checks. Each reads the
// subjects, reach setting, unit membership, collection, grants and principal.
const triggerPoolCheckTrips = 1 + 1 + 4 + 4*(5+reachSettingReadTrips)

// reachSettingReadTrips is the number of round trips of the read of the reach
// setting for one authorized request in a request flow. The authorizer reads
// the setting once for each authorized request and the request cache keeps the
// value, so each request flow budget counts one such read. restoreModel also
// adds this constant once: the measured plain restore adds 2 round trips over
// main (1669/1804, main 1667/1802) and the operator trace names the source as
// the two setting reads in stepSwap through swapDecision,
// readAccessSetting (pkg/backup/restore_access_setting.go:139,
// pkg/dustpan/settings_resource.go:167) and the static reader
// (pkg/backup/restore_access_setting.go:158,
// pkg/dustpan/settings_resource.go:147). Each read goes to
// pkg/setting/service.go Effective (:65, ListSettings) and Get (:54,
// GetSettingsState), two statements. The backup path counts no settings
// statement, so backupModel does not hold it.
const reachSettingReadTrips = settingReadTrips

// noticeTrips is the cost of one notification of a job, in the transaction of
// the job write: the namespace ID, the counter row of the scope (insert and
// read), the check of the dedupe key, the check of the ID, the insert and the
// new counter.
const noticeTrips = 7

// attemptClaimTrips is the number of round trips that the reads of the claim
// before the writes that are not a table file add to the fixed part of a
// backup. The value is the measured one on PostgreSQL.
const attemptClaimTrips = 23

// restoreModel is the cost model of a restore, fitted the same way. The cost of
// a migration and of a unit (the maintenance scans and the state version
// reads) come from the statement counts of a run, and the commits fit the
// rest. A migration costs 2 round trips in the staging schema: the migration
// and its record in schema_migrations. The fixed part holds the 2 reads of
// the columns of schema_migrations, which the apply makes once.
//
// The fixed part holds the backup before the swap, with the work of its
// durable operation: the restore starts that backup with its own claim and
// runs it on its own goroutine, so the count holds the start, the steps, the
// end of the claim and the two reads of the wait for the row. It also holds 4
// round trips for the name locks: the restore keeps the name_locks and
// name_lock_key tables of the installation, so that a restore cannot clear a
// lockout, and each kept table costs one delete and one copy.
//
// The restore keeps the used_tickets table too, so that a restore cannot let
// a ticket that a server used work again. The measured cost of that table is
// 1 round trip more than perOther gives, so the fixed part holds 1 more.
//
// perOther counts 2 round trips for each table that a backup leaves out. An
// emptied table that the restore only reads for its column check costs 1. So
// the fixed part takes 1 off for passkey_challenges, the table of the open
// passkey ceremonies, and 1 more for job_tokens, the table of the job tokens,
// which a restore leaves empty.
// The job token column check uses one statement, with no change in cost
// when the token rows keep only IDs instead of names.
//
// The fixed part takes 2 off for each table of Tables that the dev strip never
// counts, group_mappings and member_removals. The run makes 5 round trips for
// one of those tables, 2 fewer than the cost of a table in the model: the dev
// strip counts no rows in it, and the other statements for it are the staging
// count and the read of the backup.
//
// The fixed part takes 8 off for the 4 tables of the quota counter
// (quota_keys, quota_reservations, quota_reservation_keys and quota_requests).
// The dev strip counts no rows in them either, so each costs 5 round trips, as
// group_mappings does.
// The fixed part takes 2 off for the 2 tables of the sweeps (unmanaged_targets
// and unmanaged_scans). The dev strip counts no rows in them either, so each
// costs 5 round trips, 4 fewer in all. The check of the staged rows reads each
// of the 2 tables once more, 2 more in all.
//
// The fixed part also holds forgeStripClassTrips: the dev strip counts the rows
// of the two Git host classes that a principal owns, one statement for each,
// as it counts the eleven classes that were there before them.
//
// The fixed part also holds blobDeleteLeaseTrips: the waits for the blob
// deleters.
//
// The fixed part takes breakGlassReviewTrips off for break_glass_reviews.
//
// The fixed part also holds stagedJobCheckTrips: the staged check of the job
// rows reads the job rows of the staging schema in one statement, once for
// each restore.
//
// The fixed part also holds removalAlertTrips for member_removal_alerts, a
// table of Tables that the dev strip never counts either.
//
// The fixed part also holds stagedPrincipalCheckTrips: the staged checks of
// the grants and the memberships of principals of a namespace.
//
// The fixed part also holds stagedStackTagCheckTrips: the staged check of the
// tag values of the stacks.
//
// The fixed part also holds stagedTriggerClockTrips: the staged check of the
// trigger rows reads the clock of the store in one statement, once for each
// restore.
//
// The fixed part also holds updateLeaseExpireTrips: the swap expires the
// update leases in one statement.
//
// The fixed part also holds unitStateTrips: the restore derives the state
// version of each unit from the restored rows.
//
// The fixed part also holds breakGlassFloorTrips: the swap counts the working
// break-glass accounts of the installation before and after it, and lists the
// namespaces that hold a break-glass account on the live and on the staged
// side.
// The fixed part also holds serverAuditLockTrips: the swap transaction takes
// the advisory lock of the server audit scope.
//
// The fixed part also holds checkpointSupersedesTrips: the table holds no
// marks in the run, so the restore makes 2 round trips fewer for it than the
// model gives a table.
//
// The fixed part also holds agentConnectionTablesTrips, the measured change
// for the seven tables of the agent connection together. The separate
// agentProbeTableTrips correction covers the probe table.
//
// The fixed part also holds redactionTablesTrips, the measured change for the
// tables redactions and redaction_targets together.
//
// The fixed part also holds stagedAgentRecordCheckTrips: the staged check of
// the agent records and their sponsors makes 4 count statements, once for each
// restore.
//
// The fixed part also holds totpStripClassTrips and mfaFactorStepTrips, and
// takes mfaEmptiedTableTrips off for the two emptied tables of the second
// factors.
//
// The fixed part takes sessionKeyTableTrips off for session_keys, the table
// of the session key ring, which a restore leaves empty.
//
// The fixed part takes jobSweepCursorTrips off for job_artifact_sweep_cursor,
// the place of the walk of the job artifact sweep, which a restore leaves
// empty. It takes blobHoldTableTrips off for registry_blob_holds.
//
// The fixed part takes agreementTableTrips off for the three tables of the
// record of the signing keys and the admin tokens.
//
// The fixed part also holds attemptClaimTrips, and perTable holds the
// claimReadTrips of the claim read for the table file of each table: the
// backup that the restore holds reads the claim before each put under
// backups/.
//
// The fixed part also holds stageClaimCheckTrips and cleanupClaimCheckTrips:
// the restore checks its claim before it copies the backup into the staging
// area, and before it deletes its temporary blob keys.
//
// The fixed part takes swapLockSavepointTrips off: an attempt of the swap for
// its lock is the whole transaction, with no savepoint around the lock.
func restoreModel() costModel {
	return costModel{
		fixed: 331 + 1 + stateBatchReadTrips - maintenanceScanSavedTrips + attemptClaimTrips + reachSettingReadTrips + forgeStripClassTrips + blobDeleteLeaseTrips - breakGlassReviewTrips + stagedJobCheckTrips +
			removalAlertTrips + stagedPrincipalCheckTrips + stagedHousekeepingMemberCheckTrips +
			stagedHousekeepingTrips + swapHousekeepingTrips - sourceSnapshotTableTrips +
			stagedGrantIDCheckTrips + stagedStackTagCheckTrips + stagedTriggerClockTrips +
			unitStateTrips + swapFirstPassTrips + swapTryCountTrips - swapLockSavepointTrips +
			stageClaimCheckTrips + cleanupClaimCheckTrips +
			breakGlassFloorTrips + breakGlassPasswordTrips + serverAuditLockTrips + checkpointSupersedesTrips +
			droppedRunnerCredentialTrips + proxyRuleSetTrips + poolProxySettingsTrips + sharingRuleTrips + trustBundleTrips +
			updateLeaseExpireTrips + swappedSettingTrips + settingChangeEntryTrips - eventReceiptTrips - profileOpenSessionTrips +
			firstAdministratorTrips + claimTableTrips - planUploadAttemptsTableTrips + claimTouchRestoreTrips + housekeepingSeedTrips +
			inheritedLockBatchTrips + agentConnectionTablesTrips - agentProbeTableTrips - probeUsageTrips + agentHMACKeyTrips +
			redactionTablesTrips + stagedAgentRecordCheckTrips + stagedProbeUsageCheckTrips + stagedAgentKeyCheckTrips + replaySearchPathTrips +
			stagedAuditChainTrips + changeOrderTablesTrips + selfServiceRequestTablesTrips +
			totpStripClassTrips + mfaFactorStepTrips - mfaEmptiedTableTrips - sessionKeyTableTrips -
			followsDeliveriesTableTrips +
			restoredSignInPathTrips - jobSweepCursorTrips - agreementTableTrips - blobHoldTableTrips -
			breakGlassPassTableTrips -
			profileReferenceTrips -
			profileUnitTrips -
			profileTagTrips - profileLabelTrips - profileRetractionTrips + keptFullSyncTrips +
			endedBackupMinimumTrips + endedSessionsTrips + keptRunnerTrips + leaveChainTrips,
		perTable:     7 + claimReadTrips,
		perOther:     2,
		perMigration: 2,
		perUnit:      0,
	}
}

// leaveChainTrips is the change in the fixed part for the record of the audit
// chain at the maintenance mode of a restore: the enter and the leave each clear
// its note, and the leave first locks the installation state and the record. The
// count does not grow with the units.
const leaveChainTrips = 4

// endedSessionsTrips is the change in the fixed part for the end of the
// sessions in the swap transaction: it reads the clock of the database, ends
// the console sessions and deletes the sign-in requests. The backup of this
// test holds no session, so the swap writes no audit entry. The count does not
// grow with the sessions or the units.
const endedSessionsTrips = 3

// keptRunnerTrips is the change in the fixed part for the comparison of the
// runners and the join tokens with the data before the swap: it locks the two
// tables, reads the clock of the database, reads the runners, reads the join
// tokens, and reads whether the installation was empty. The backup of this test
// holds no runner, so the swap writes nothing. The three reads do not grow with
// the runners.
const keptRunnerTrips = 5

// endedBackupMinimumTrips is the change in the fixed part for the write that
// marks ended backups failed. It was one statement, and is now a transaction
// that checks the minimum binary version first: begin, minimum version, write,
// commit. The count does not grow with the units.
const endedBackupMinimumTrips = 3

// restoredSignInPathTrips is the change in the fixed part for the rule of a
// sign-in path in the swap transaction: it reads the installation settings of
// the restored data with one statement. The backup of this test does not hold
// the password sign-in at "false", so the rule does not count the providers.
// The count does not grow with the units.
const restoredSignInPathTrips = 1

// keptFullSyncTrips is the change in the fixed part for the full sync setting:
// each swap attempt deletes the staged row and inserts the live row, 2
// statements. The count does not grow with the units.
const keptFullSyncTrips = 2

// maintenanceScanSavedTrips is the change in the fixed part for the scan of
// the active work: each of the 2 scans of a restore read the stacks of the
// installation with 3 statements before, and now reads the running updates
// of the namespace with one statement. The count does not grow with the units.
const maintenanceScanSavedTrips = 6

// replaySearchPathTrips is the change in the fixed part for the search path of
// the replay of the revocation journal: it reads the search path of the
// transaction, sets it to the control schema for the journal read, sets it to
// the live schema for the queries of the replay, and sets the first value back.
// That is 4 statements. The count does not grow with the journal or the units.
const replaySearchPathTrips = 4

// housekeepingSeedTrips is the change in the fixed part for the housekeeping
// principals and their grants. The baseline seeds them, so the staged schema
// holds them before the load: the stage clears the staged grants and the
// staged principals with one statement each. The admin of this test is a
// static token, so before the seed the backup held no row of either table and
// the load wrote no batch for them. The backup now holds the seeded rows (one
// principal for each purpose, one grant on the installation for each purpose
// that acts on it and one grant on acme for each purpose that acts inside a
// namespace), fewer rows than one batch, so the load writes one batch
// transaction for each of the 2 tables. The count does not grow with the
// units. TestHousekeepingSeedFitsOneBatch fails when the seeded rows need more
// than one batch.
const housekeepingSeedTrips = seedTables + seedTables*batchTransactionTrips

// seedTables is the number of tables that hold the housekeeping seed: the
// principals and the grants.
const seedTables = 2

// batchTransactionTrips is the number of statements of one batch transaction
// of the load: begin, the bounds, the search path, the insert and the commit.
const batchTransactionTrips = 5

// The first start records the inherited IP allowlist lock, even when the
// switch is unlocked. This gives settings_state its only row in this test.
// The restore loads that row in one batch before the swap. A swap retry
// repeats no part of the load.
const inheritedLockBatchTrips = batchTransactionTrips

func checkSettingsStateBatch(t *testing.T, trips []roundTrip) {
	t.Helper()

	batches := 0
	for _, trip := range trips {
		if trip.kind == "query" && strings.HasPrefix(trip.sql, `INSERT INTO "settings_state" `) {
			batches++
		}
	}
	if batches != 1 {
		t.Errorf("restore inserted settings_state in %d batches, want 1", batches)
	}
}

// loadBatchRows is the number of rows of one batch transaction of the load.
// It is the same value as portableBatchRows of the store packages.
const loadBatchRows = 200

// TestHousekeepingSeedFitsOneBatch checks that the housekeeping rows that the
// backup holds fit in one batch for each table, as housekeepingSeedTrips
// counts. A new purpose that makes a table need a second batch fails here.
func TestHousekeepingSeedFitsOneBatch(t *testing.T) {
	t.Parallel()
	purposes := principal.HousekeepingPurposes()
	grants := 0
	for i := range purposes {
		if purposes[i].ActsOnInstallation() {
			grants++
		}
		if purposes[i].ActsInsideNamespace() {
			grants++
		}
	}
	if len(purposes) > loadBatchRows {
		t.Errorf("housekeeping principals = %d, want at most %d (one batch)", len(purposes), loadBatchRows)
	}
	if grants > loadBatchRows {
		t.Errorf("housekeeping grants = %d, want at most %d (one batch)", grants, loadBatchRows)
	}
}

// stagedAgentRecordCheckTrips is the number of round trips of the staged check
// of the agent records (checkStagedAgentRecords): a record without its
// principal, a sponsor without its record, a record with a wrong number of
// sponsors, and a principal of the kind agent without a record. It does not
// grow with the units or the tables.
const stagedAgentRecordCheckTrips = 4

// stagedProbeUsageCheckTrips is the one query of the staged check of the probe
// ledger (checkStagedProbeUsage). It does not grow with the units.
const stagedProbeUsageCheckTrips = 1

// stagedAgentKeyCheckTrips is the one query of the staged check of the agent
// HMAC key (checkStagedAgentKey). It does not grow with the units.
const stagedAgentKeyCheckTrips = 1

// stagedAuditChainTrips is the number of round trips of the staged check of
// the audit chain (checkStagedAuditChain): one read of the newest change of
// the chain, one read of the scopes, and for each scope the lowest sequence,
// the last start entry and one page of the chain. The log of this test has
// the scopes @server and acme, and each scope holds fewer entries than one
// page (audit.CheckPageSize). The count does not grow with the units.
const stagedAuditChainTrips = 2 + stagedAuditScopes*stagedAuditScopeTrips

// stagedAuditScopes is the number of scopes of the audit log of this test.
const stagedAuditScopes = 2

// stagedAuditScopeTrips is the number of round trips of the staged check of
// the chain of one scope that holds fewer entries than one page.
const stagedAuditScopeTrips = 3

// swappedSettingTrips is the number of round trips of the read of the restore
// access setting row in the swap transaction: one SELECT after the swap and
// before the step record, so the record holds the value that the installation
// uses. A swap that keeps the live row skips it, but the restores of this test
// take the row from the backup. It does not grow with the units or the tables.
const swappedSettingTrips = 1

// settingChangeEntryTrips is the number of round trips of the audit entry that
// records the restore access setting after a swap that takes the row from the
// backup. The restores of this test have no reader of the live value, so the
// old value is unknown and the restore writes the entry, which it did not write
// before. It was measured at 3 and at 30 units: the count does not grow with the
// units or the tables.
const settingChangeEntryTrips = 2

// eventReceiptTrips is the number of round trips that the two tables of the Git
// host event receipts take off the fixed part: the receipts and their counter.
// A restore leaves each table empty and reads it only for its column check, 1
// round trip, so each costs 1 less than the 2 that perOther gives.
const eventReceiptTrips = 2

// claimTableTrips is the change in the fixed part for the two tables of the
// apply claims (workspace_claims and workspace_claim_touches). A backup
// leaves them out and a restore leaves them empty, and reads each only for its
// column check, 1 round trip, so each costs 1 less than the 2 that perOther
// gives.
const claimTableTrips = -2

// planUploadAttemptsTableTrips removes the extra round trip that perOther
// counts for plan_upload_attempts. Restore leaves the table empty and checks
// its columns once before the swap, even when the swap retries.
const planUploadAttemptsTableTrips = 1

// sourceSnapshotTableTrips is the change in the fixed part for
// source_snapshots and source_snapshot_jobs, the tables of the code of the jobs.
// A backup holds none of their rows, and the restore only reads each for its
// column check, 1 round trip, where perOther gives 2.
const sourceSnapshotTableTrips = 2

// claimTouchRestoreTrips is the number of round trips of the statement that
// records a touch of every address for the current state version of each
// workspace in the swap transaction. It is one statement for the restore, not
// one for each workspace, so the count does not grow with the units.
const claimTouchRestoreTrips = 1

// profileOpenSessionTrips is the number of round trips that the table of the
// open sessions of profiles takes off the fixed part. A restore leaves the
// table empty and reads it only for its column check, 1 round trip, so it
// costs 1 less than the 2 that perOther gives.
const profileOpenSessionTrips = 1

// firstAdministratorTrips is the change in the fixed part for the two tables of
// the first administrator. The measured restore makes 3 round trips fewer than
// the model gives for them, at 3 and at 30 units, so the count does not grow
// with the units:
//
//   - The marker table first_administrator is a table of Tables that the dev
//     strip never counts: its rows hold the ID of a person that was never a dev
//     person. It makes 5 round trips, 2 fewer than perTable gives, as for
//     proxy_rule_sets. It has the 3 column checks, the count of the staged rows
//     and the export read, and no count of the strip. The restore with
//     server:restore-access brings the marker back from the backup, and a
//     restore without it keeps the live marker: the kept rows are copied in the
//     statements of the other access tables, so the step counts are the same.
//   - The code table first_administrator_codes is emptied. It makes 1 round
//     trip, its column check, which is 1 fewer than perOther gives: the swap
//     deletes no row of it, and a backup holds none.
const firstAdministratorTrips = -2 - 1

// updateLeaseExpireTrips is the number of round trips of the statement that
// expires the lease of every running update in the swap transaction. It is one
// statement for the restore, not one for each stack or update, so the count
// does not grow with the units.
const updateLeaseExpireTrips = 1

// unitStateTrips is the number of round trips by which the state version of
// each unit changes the fixed part. The restore derives the versions with one
// statement for the workspaces and one for the stacks: 2 round trips. A
// restore closes no write-back job, so it reads no waiting jobs. The measured
// run also makes 3 round trips more than the model gives for the table lists,
// where unit_state is a table that the restore empties and the two earlier
// tables of state versions are gone. The measured runs at 3 and at 30 units
// both hold these 5 round trips, so the count does not grow with the units.
const unitStateTrips = 5

// serverAuditLockTrips is the number of round trips of the advisory lock of the
// server audit scope in the swap transaction: one statement, once for each
// attempt of the swap step. It does not grow with the units or the tables.
const serverAuditLockTrips = 1

// forgeStripClassTrips is the number of round trips of the two classes of the
// Git host links that the dev strip counts for each principal class: the links
// (forge_account_links) and the link requests (forge_link_requests). The strip
// runs one COUNT per class, once for each run and once for each attempt of the
// swap step, and not once for each row or unit. The restore counts at 3 and at
// 30 units both hold these 2 round trips, so the count does not grow with the
// units.
const forgeStripClassTrips = 2

// totpStripClassTrips is the number of round trips of the class of the TOTP
// factors that the dev strip counts: one COUNT, once for each run and once for
// each attempt of the swap step. The count does not grow with the units.
const totpStripClassTrips = 1

// mfaFactorStepTrips is the number of round trips of the step of the second
// factors in a swap that replaces the access tables: the lock of the factor
// and recovery code tables, the clock, the two reads of the disables, the
// counts of the ended locks and of the dropped attempts, the carry, the check
// that no TOTP factor belongs to a principal that is not a person, and the
// count and the delete of the recovery codes. The step runs once for each
// attempt of the swap step. The count does not grow with the units.
const mfaFactorStepTrips = 10

// mfaEmptiedTableTrips is the change in the fixed part for the two emptied
// tables of the second factors, mfa_pending_sign_ins and mfa_recovery_codes.
// The restore only reads each of them for its column check, 1 round trip,
// and perOther gives 2, so the fixed part takes 1 off for each.
const mfaEmptiedTableTrips = 2

// followsDeliveriesTableTrips accounts for the emptied follows_deliveries
// table. Restore only checks its columns before the swap, even if the swap
// retries. That costs 1 round trip, so take 1 off the 2 that perOther gives.
const followsDeliveriesTableTrips = 1

// profileReferenceTrips is the change in the fixed part for
// profile_references, the table of the reads of each profile revision. No
// profile of this test reads another, so the table holds no row. Measured
// against the restore before the table: it adds 9 round trips (2 column
// checks, 1 check of the NOT NULL columns, 1 row count, 1 export read and the
// 4 statements of one step check), 2 fewer than perTable gives. The count
// does not grow with the units.
const profileReferenceTrips = 2

// profileUnitTrips is the change in the fixed part for
// profile_revision_units, the table of the sources of each profile revision.
// No profile of this test has a source, so the table holds no row, and it
// costs the same 9 round trips as profile_references, 2 fewer than perTable
// gives.
const profileUnitTrips = 2

// profileTagTrips is the change in the fixed part for profile_tags, the table
// of the revision tags of each profile. No profile of this test has a tag, so
// the table holds no row. Measured against the restore before the table: it
// adds 9 round trips, 2 fewer than perTable gives, as for
// profile_references. The count does not grow with the units.
const profileTagTrips = 2

// profileLabelTrips is the change in the fixed part for profile_labels, the
// table of the labels of each profile. No profile of this test has a label,
// so the table holds no row. It adds 9 round trips, 2 fewer than perTable
// gives, as for profile_tags. The count does not grow with the units.
const profileLabelTrips = 2

// profileRetractionTrips is the change in the fixed part for
// profile_retractions, the table of the retracted revisions. No revision of
// this test is retracted, so the table holds no row. It adds 9 round trips, 2
// fewer than perTable gives, as for profile_tags. The count does not grow with
// the units.
const profileRetractionTrips = 2

// sessionKeyTableTrips is the change in the fixed part for session_keys, the
// table of the session key ring. A backup holds none of its rows, and the
// restore only reads it for its column check, 1 round trip, where perOther
// gives 2.
const sessionKeyTableTrips = 1

// jobSweepCursorTrips is the change in the fixed part for
// job_artifact_sweep_cursor, the place of the walk of the job artifact sweep.
// A backup holds none of its rows, and the restore only reads it for its
// column check, 1 round trip, where perOther gives 2.
const jobSweepCursorTrips = 1

// agreementTableTrips is the change in the fixed part for audit_signing_keys,
// bootstrap_tokens and bootstrap_token_hashing, the record that each start
// compares its signing key and its admin tokens with. They are control tables
// in the control schema, which a swap does not replace. So a restore copies no
// row of them and makes only the column check: 1 round trip for each table,
// where perOther gives 2.
const agreementTableTrips = 3

// blobHoldTableTrips is the change in the fixed part for registry_blob_holds,
// the table of the holds on the content blobs of the registry. A backup holds
// none of its rows, and the restore only reads it for its column check, 1 round
// trip, where perOther gives 2.
const blobHoldTableTrips = 1

// breakGlassPassTableTrips is the change in the fixed part for
// gate_break_glass_passes, the emptied table of the break-glass passes of
// gates in error. The restore only reads it for its column check, 1 round
// trip, and perOther gives 2, so the fixed part takes 1 off.
const breakGlassPassTableTrips = 1

// blobDeleteLeaseTrips is the number of round trips that the waits for the
// blob deleters add to a restore. The restore takes the exclusive lock of the
// blob delete leases two times and counts the live leases one time: 3
// statements. The table of the leases is now a control table that a restore
// keeps, so it costs 3 round trips: the column check, one delete and one copy.
// That is 1 more than the 2 of perOther, so the model adds 1.
const blobDeleteLeaseTrips = 3 + 1

// breakGlassReviewTrips is the number of round trips that the restore of the
// table break_glass_reviews makes fewer than perTable gives. The measured run
// makes 6 round trips for that table, not 7, at 3 and at 30 units, so the
// difference does not grow with the units.
const breakGlassReviewTrips = 1

// stagedJobCheckTrips is the number of round trips of the staged check of the
// job rows: the check reads the job rows of the staging schema in one
// statement, once for each restore. It does not grow with the units or the
// tables.
const stagedJobCheckTrips = 1

// stagedPrincipalCheckTrips is the number of round trips of the staged checks
// of the principals of a namespace: checkStagedNamespacePrincipalGrants and
// checkStagedNamespacePrincipalMemberships each read the staging schema in one
// query, once for each restore. The count is fixed: it does not grow with the
// units or the tables.
const stagedPrincipalCheckTrips = 2

// stagedHousekeepingMemberCheckTrips is the number of round trips of the
// staged check of the memberships of the housekeeping principals:
// checkStagedHousekeepingMemberships reads the staging schema in one query,
// once for each restore. The count is fixed: it does not grow with the units
// or the tables.
const stagedHousekeepingMemberCheckTrips = 1

// The stage reads all built-in and reserved principals in one query.
const stagedHousekeepingTrips = 1

// Each swap attempt locks the staged principals and reads them again.
// A retry can reuse a completed stage.
const swapHousekeepingTrips = 2

// stagedGrantIDCheckTrips is the number of round trips of the staged check of
// the grant IDs: checkStagedGrantIDs reads the IDs of the staging schema in
// one query, once for each restore. The count is fixed: it does not grow with
// the units or the tables.
const stagedGrantIDCheckTrips = 1

// stagedStackTagCheckTrips is the number of round trips of the staged check of
// the tag values of the stacks: checkStagedStackTags reads the stack_tags rows
// of the staging schema in one query, once for each restore, and not once for
// each row. The count is fixed: it does not grow with the units or the tables.
const stagedStackTagCheckTrips = 1

// stagedTriggerClockTrips is the number of round trips that the staged check of
// the trigger rows adds for the clock: it reads the clock of the store in one
// statement, once for each restore. It does not grow with the units or the
// tables.
const stagedTriggerClockTrips = 1

// breakGlassFloorTrips is the number of round trips of the check of the
// working break-glass accounts in the swap step: the read of the clock of the
// store, the count of the live data before the swap and the count after it,
// and the list of the namespaces that hold a break-glass account on the live
// and on the staged side, once for each restore. The runs of this test seed
// no break-glass account of a namespace, so the lists answer no namespace and
// no per-namespace count runs. Each namespace with a break-glass account
// would add 2 round trips, one count on each side. The count of this constant
// is fixed: it does not grow with the units or the tables.
const breakGlassFloorTrips = 5

// breakGlassPasswordTrips is the number of round trips of the check for
// break-glass accounts with a local password in the swap step: the query
// CountBreakGlassWithPassword runs once for each restore, after the swap. The
// count is fixed: it does not grow with the units or the tables.
const breakGlassPasswordTrips = 1

// swapFirstPassTrips is the number of round trips of the first pass of the
// copy of the durable operations and steps, before the lock of the control
// tables: one delete and one copy for each of the 2 tables. The second pass
// under the lock makes as many statements as the copy of those tables made
// before, so it adds none. The count does not grow with the units.
const swapFirstPassTrips = 4

// restoreClaimCheckTrips is the number of round trips of one check of the claim
// of a restore, in its own transaction: begin, the read of the
// operation with its lock, the clock, the read of the step, the read of the kind and the
// key of the operation, the read of the restore row, and commit.
const restoreClaimCheckTrips = 7

// stageClaimCheckTrips is the check before the stage step copies the backup.
// The copy runs in transactions of its own that hold no fence.
const stageClaimCheckTrips = restoreClaimCheckTrips

// cleanupClaimCheckTrips is the check before the cleanup step deletes the
// temporary blob keys. No database transaction covers the blob store.
const cleanupClaimCheckTrips = restoreClaimCheckTrips

// swapLockSavepointTrips is the number of round trips of a savepoint around the
// lock of the swap: its begin and its release. The first form of the model
// counts them, and the swap does not make them any more.
const swapLockSavepointTrips = 2

// swapTryCountTrips is the number of round trips of the count of one try of
// the swap step on the restore row, in its own transaction: begin, the
// advisory lock of the server audit scope, the clock, the read of the
// operation and of the step for the fence, the read of the count, the count,
// and commit. The count does not grow with the units.
const swapTryCountTrips = 9

// swapRollbackEntryTrips is the number of round trips of the audit entry that
// the count of a swap try appends at the first rollback.
const swapRollbackEntryTrips = 2

// droppedRunnerCredentialTrips is the number of round trips of the read of
// the runner credentials that the swap drops: one read of the handoff tokens
// and one of the job sessions whose runner the restored data does not hold,
// under the lock of the control tables. A restore that drops a credential
// also appends one audit entry; the restores of this test drop none.
const droppedRunnerCredentialTrips = 2

// proxyRuleSetTrips is the change in the fixed part for the table
// proxy_rule_sets, a table of Tables that the dev strip never counts. The run
// makes 5 round trips for it, 2 fewer than perTable gives, as for
// group_mappings.
const proxyRuleSetTrips = -2

// sharingRuleTrips is the change in the fixed part for the tables
// output_sharing_rules and output_sharing_rule_outputs, which are in Tables and
// which the dev strip never counts. The run makes 5 round trips for each, 2 fewer
// than perTable gives, as for proxy_rule_sets.
const sharingRuleTrips = -2 * 2

// poolProxySettingsTrips is the change in the fixed part for the table
// runner_pool_proxy_settings, a table of Tables that the dev strip never
// counts. The run makes 5 round trips for it, 2 fewer than perTable gives, as
// for group_mappings.
const poolProxySettingsTrips = -2

// agentConnectionTablesTrips is the change in the fixed part for the seven
// tables of the agent connection together: agent_secret_items,
// agent_connection_current, agent_secret_refs, agent_egress_allowlist,
// agent_egress_allowlist_hosts and agent_egress_allowlist_rules, which are in
// Tables, and the emptied agent_connection_pending.
//
// The measured runs of the restore with the seven tables hold 13 round trips
// fewer than the model gave, at both sizes, so the count does not grow with
// the units: the restore made 1722 round trips at 3 stacks and 3 workspaces,
// where the model gave 1735, and 1857 at 30 stacks and 30 workspaces, where
// the model gave 1870. A backup matched the model at 932 round trips. No run
// measured one table alone, so the constant holds only the sum.
const agentConnectionTablesTrips = -13

// agentProbeTableTrips removes the extra trip that perOther counts for
// agent_probes. The portable export reads its columns once. The restore
// leaves the table empty, so the swap neither deletes nor copies its rows.
// A failed swap does not repeat the column check.
const agentProbeTableTrips = 1

// The restore makes two fewer trips for the empty ledger than for a
// table that the dev strip counts. The difference is the same at both sizes.
const probeUsageTrips = 2

// The installation key adds eight fixed restore trips at both sizes.
const agentHMACKeyTrips = 8

// redactionTablesTrips is the change in the fixed part for the tables
// redactions and redaction_targets, which are in Tables. The model gave 1744
// round trips for the restore at 3 stacks and 3 workspaces and 1879 at 30
// stacks and 30 workspaces. The runs made 1740 and 1875, so the count is 4
// fewer at both sizes and does not grow with the units. The runs save no
// redaction, so the tables are empty. This is 2 fewer for each table, as for
// the tables that the dev strip does not count. No run measured one table
// alone, so the constant holds only the sum. A backup matched the model.
const redactionTablesTrips = -4

// changeOrderTablesTrips is the change in the fixed part for the tables
// change_orders and change_order_units, which are in Tables. The dev strip
// counts no rows in them, so each costs 2 round trips fewer than a table in
// the model, 4 fewer in all. The check of the staged change orders reads the
// staged units and the staged change orders, one query each, 2 more in all.
// The runs save no change order, so the tables are empty. The count does not
// grow with the units.
const changeOrderTablesTrips = -2*2 + 2

// selfServiceRequestTablesTrips is the change in the fixed part for the tables
// self_service_requests and self_service_revisions, which are in Tables. The
// dev strip counts no rows in them, so each costs 2 round trips fewer than a
// table in the model, 4 fewer in all. The check of the staged requests and the
// check of the staged revisions make one query each, 2 more in all. The runs
// save no request, so the tables are empty. The swap reads the revisions in
// flight, which it ends, with one query more. The count does not grow with the
// units.
const selfServiceRequestTablesTrips = -2*2 + 2 + 1

// removalAlertTrips is the change in the fixed part for the table
// member_removal_alerts. Like member_removals, it costs 2 round trips fewer
// than a table in the model, because the dev strip counts no rows in it. The
// restore reads the staged rows of the table once more, to refuse an alert
// marker after the time of the restore, which adds 1 round trip.
const removalAlertTrips = -2 + 1

// checkpointSupersedesTrips is the number of round trips that the
// checkpoint_supersedes table takes off the model. The restore makes 5 round
// trips for the table, 2 fewer than the cost of a table in the model: the dev
// strip does not count its rows, because it counts only the tables of the dev
// classes, so the counts of the strip and of the swap check are absent. The
// other statements are the two column checks and the export read of the
// backup, the column read before the staging load, and the row count of the
// staged table.
const checkpointSupersedesTrips = 5 - 7

// trustBundleTrips is the number of round trips that the tables trust_bundles
// and trust_bundle_versions take off the model. The measured restore makes 12
// round trips for the two tables, 2 fewer than the 14 that the model gives two
// tables. The run saves no bundle, so the tables are empty.
const trustBundleTrips = -2

// checkCount fails the test when the count is not the count of the model,
// and shows the statement list of the run.
func checkCount(t *testing.T, name string, trips []roundTrip, want int) {
	t.Helper()

	if got := len(trips); got != want {
		t.Errorf("%s: %d round trips, want %d\n%s", name, got, want, listTrips(trips))

		return
	}

	t.Logf("%s: %d round trips, as the model gives", name, want)
}

// growthSlack is the number of round trips by which one statement may differ
// between the small and the large run, above its allowance. The runs are
// exact, so no statement may differ: each one differs by its allowance.
const growthSlack = 0

// stateVersionReads is the number of statements that a backup, and the restore
// that holds one, made for each state version before the batch read: the read
// of the state version, of its workspace and of the secret key of its scope.
// Only the measured history uses it.
const stateVersionReads = 3

// quotedName finds a quoted identifier, which may be cut at the end of a
// shortened statement.
var quotedName = regexp.MustCompile(`"[^"]*("|$)`)

// growthLabel names a statement for the growth rule. The restore makes
// schemas with random names, so the label hides each quoted identifier.
func growthLabel(trip roundTrip) string {
	return trip.kind + " " + quotedName.ReplaceAllString(trip.sql, `"?"`)
}

// growthProblems compares the small run and the large run, statement by
// statement. It returns one line for each statement that grew by more than
// growthSlack plus its allowance.
func growthProblems(small, large []roundTrip, allowance map[string]int) []string {
	counts := map[string][2]int{}

	for _, trip := range small {
		c := counts[growthLabel(trip)]
		c[0]++
		counts[growthLabel(trip)] = c
	}

	for _, trip := range large {
		c := counts[growthLabel(trip)]
		c[1]++
		counts[growthLabel(trip)] = c
	}

	var out []string

	for label, c := range counts {
		if grown := c[1] - c[0]; grown > growthSlack+allowance[label] {
			out = append(out, fmt.Sprintf("%s: %d in the small run, %d in the large run, allowed growth %d",
				label, c[0], c[1], growthSlack+allowance[label]))
		}
	}

	slices.Sort(out)

	return out
}

// reportGrowth fails the test for each statement that grows with the rows.
func reportGrowth(t *testing.T, name string, small, large []roundTrip, allowance map[string]int) {
	t.Helper()

	for _, problem := range growthProblems(small, large, allowance) {
		t.Errorf("%s grows with the rows: %s", name, problem)
	}
}

// perRowTrips returns n round trips of one statement. A test uses it to model a
// loop that queries once for each row.
func perRowTrips(statement string, n int) []roundTrip {
	out := make([]roundTrip, n)
	for i := range out {
		out[i] = roundTrip{kind: "query", sql: statement, frame: "test"}
	}

	return out
}
