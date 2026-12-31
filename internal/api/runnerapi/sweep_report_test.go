package runnerapi_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	sweepReportAction = "runner.sweep.report.refused"
	sweepFinishAction = "runner.sweep.finish.refused"
)

// reportProbe is the report store of a test: it counts its calls and keeps the
// body that it read.
type reportProbe struct {
	mu    sync.Mutex
	calls int
	body  []byte
}

func (p *reportProbe) seen() (int, []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.calls, slices.Clone(p.body)
}

// drain reads the body to its end, as a report store does, and returns the
// error of the reader.
func (p *reportProbe) drain(r io.Reader) error {
	b, err := io.ReadAll(r)

	p.mu.Lock()
	p.calls++
	p.body = b
	p.mu.Unlock()

	if err != nil {
		return fmt.Errorf("read the report: %w", err)
	}

	return nil
}

// ignore reads the body to its end and drops the error of the read, as a store
// that hides the mismatch of the hash.
func (p *reportProbe) ignore(r io.Reader) error {
	b, err := io.ReadAll(r)

	p.mu.Lock()
	p.calls++
	p.body = b
	p.mu.Unlock()

	return dropped(err)
}

// dropped returns no error, whatever err holds.
func dropped(error) error { return nil }

// early reads one byte and returns with no error, as a store that stops before
// the end of the body.
func (p *reportProbe) early(r io.Reader) error {
	one := make([]byte, 1)
	_, err := r.Read(one)

	p.mu.Lock()
	p.calls++
	p.mu.Unlock()

	if err != nil {
		return fmt.Errorf("read the report: %w", err)
	}

	return nil
}

// fail returns err without a read, as a store that refuses the report.
func (p *reportProbe) fail(err error) func(io.Reader) error {
	return func(io.Reader) error {
		p.mu.Lock()
		p.calls++
		p.mu.Unlock()

		return err
	}
}

// sweepRefusals returns the audit entries of the refused sweep reports.
func (a *testAudit) sweepRefusals() []audit.Entry { return a.entriesOf(sweepReportAction) }

// entriesOf returns the audit entries with the action.
func (a *testAudit) entriesOf(action string) []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		if a.entries[i].Action == action {
			out = append(out, a.entries[i])
		}
	}

	return out
}

const reportLine = "{\"version\":1}\n"

// TestSweepReportRoute proves that the server serves the report route of a
// sweep session, with the action of the session key.
func TestSweepReportRoute(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	var found *runnerapi.Route

	routes := e.handler.Routes()
	for i := range routes {
		r := &routes[i]
		if r.Method == http.MethodPut && r.Path == protocol.PathSessionSweepReport {
			found = r

			break
		}
	}

	if found == nil {
		t.Fatalf("the protocol serves no %s route", protocol.PathSessionSweepReport)
	}

	if found.Scope != runnerapi.ScopeSessionKey {
		t.Fatalf("the %s route has scope %v, want %v", protocol.PathSessionSweepReport, found.Scope,
			runnerapi.ScopeSessionKey)
	}

	want := identity.ActionRunnerClaim
	if len(found.Actions) != 1 || found.Actions[0] != want {
		t.Fatalf("the %s route has actions %v, want %v", protocol.PathSessionSweepReport, found.Actions, want)
	}
}

// TestSweepReport proves the guards of the report route with hostile input: a
// body that differs from the signed hash, a store that stops early, a proof of
// another key, a missing hash header and each refusal of the report store. Each
// refusal gets its answer and, for a client status, an audit entry. A refused
// report never gives a second answer of success.
func TestSweepReport(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range reportCases() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				tc.run(t, b)
			})
		}
	}
}

// reportCase is one request of TestSweepReport.
type reportCase struct {
	name  string
	store func(p *reportProbe) func(io.Reader) error
	call  func(l *launcher) lcall
	// status and code are the answer.
	status int
	code   string
	// calls is the number of calls that reached the report store.
	calls int
	// audited is true when the refusal writes an audit entry.
	audited bool
}

// run sends the request of tc to a sweep session and checks the answer, the
// calls of the report store and the audit entries.
func (tc *reportCase) run(t *testing.T, b backend) {
	t.Helper()

	probe := &reportProbe{mu: sync.Mutex{}, calls: 0, body: nil}
	s, log := newSweepEnvWith(t, b, tc.store(probe))
	l := s.launchSweep()

	l.expect(t, tc.name, tc.call(l), tc.status, tc.code)

	calls, body := probe.seen()
	if calls != tc.calls {
		t.Fatalf("report store calls = %d, want %d", calls, tc.calls)
	}

	if tc.status == http.StatusNoContent && string(body) != reportLine {
		t.Fatalf("the store read %q, want %q", body, reportLine)
	}

	entries := log.sweepRefusals()

	if reason, checked := checkRefusalReasons()[tc.name]; checked {
		requireSessionRefusal(t, log, reason)

		if len(entries) != 0 {
			t.Fatalf("sweep refusal entries = %+v, want none: the session check refused the report", entries)
		}
	} else if tc.audited {
		requireSweepRefusal(t, s, entries)
	} else if len(entries) != 0 {
		t.Fatalf("audit entries = %+v, want none", entries)
	}
}

// checkRefusalReasons maps the rows of TestSweepReport that the shared session
// check refuses to the reason of their denial entry. Such a row never reaches the
// report store, so it writes no sweep entry.
func checkRefusalReasons() map[string]string {
	return map[string]string{
		"proof of another key": "proof-key",
		"no hash header":       "hash-header",
		"no proof header":      "proof-header",
	}
}

// extraScopeError returns the refusal of a report whose header names a scope
// that its target does not hold, as the report store gives it: the check of the
// header, with the sentence of the bad request.
func extraScopeError() error {
	target := []unmanaged.TargetScope{{Provider: "aws", Scope: "111111111111", Regions: nil}}
	header := []unmanaged.ReportScope{{Provider: "aws", Scope: "222222222222", Error: "", Regions: nil, Complete: true}}

	return fmt.Errorf("%w: %w", runner.ErrInvalid, unmanaged.CheckHeaderScopes(target, header))
}

func reportCases() []reportCase {
	return []reportCase{
		{
			name:   "valid report",
			store:  func(p *reportProbe) func(io.Reader) error { return p.drain },
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusNoContent, code: "", calls: 1, audited: false,
		},
		{
			name:  "body that differs from the signed hash",
			store: func(p *reportProbe) func(io.Reader) error { return p.drain },
			call: func(l *launcher) lcall {
				c := l.upload(protocol.PathSessionSweepReport, []byte(reportLine))
				c.body = []byte("{\"version\":2}\n")

				return c
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, calls: 1, audited: true,
		},
		{
			// Without the matched check, the store that drops the read error
			// gets 204 for a body that differs from the signed hash.
			name:  "store that ignores the read error of a changed body",
			store: func(p *reportProbe) func(io.Reader) error { return p.ignore },
			call: func(l *launcher) lcall {
				c := l.upload(protocol.PathSessionSweepReport, []byte(reportLine))
				c.body = []byte("{\"version\":2}\n")

				return c
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, calls: 1, audited: true,
		},
		{
			name:   "store that stops before the end of the body",
			store:  func(p *reportProbe) func(io.Reader) error { return p.early },
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, calls: 1, audited: true,
		},
		{
			name:  "proof of another key",
			store: func(p *reportProbe) func(io.Reader) error { return p.drain },
			call: func(l *launcher) lcall {
				_, other := newKeyPair(l.e.t)
				c := l.upload(protocol.PathSessionSweepReport, []byte(reportLine))
				c.key = other

				return c
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, calls: 0, audited: false,
		},
		{
			name:  "no hash header",
			store: func(p *reportProbe) func(io.Reader) error { return p.drain },
			call: func(l *launcher) lcall {
				c := l.upload(protocol.PathSessionSweepReport, []byte(reportLine))
				c.content = nil

				return c
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, calls: 0, audited: false,
		},
		{
			name:  "no proof header",
			store: func(p *reportProbe) func(io.Reader) error { return p.drain },
			call: func(l *launcher) lcall {
				c := l.upload(protocol.PathSessionSweepReport, []byte(reportLine))
				c.noProof = true

				return c
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, calls: 0, audited: false,
		},
		{
			// The report store checks the scopes of the header, not the
			// handler: this row proves only the answer and the audit entry of
			// that refusal. TestSweepReport "a scope outside the target is
			// refused" in pkg/dustpan proves the check itself.
			name: "store refuses an extra scope",
			store: func(p *reportProbe) func(io.Reader) error {
				return p.fail(extraScopeError())
			},
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusBadRequest, code: protocol.ErrorInvalid, calls: 1, audited: true,
		},
		{
			name: "report with a line that the store refuses",
			store: func(p *reportProbe) func(io.Reader) error {
				return p.fail(fmt.Errorf("%w: line 2 is not a record", runner.ErrInvalid))
			},
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusBadRequest, code: protocol.ErrorInvalid, calls: 1, audited: true,
		},
		{
			name: "second report",
			store: func(p *reportProbe) func(io.Reader) error {
				return p.fail(fmt.Errorf("%w: the sweep has a report", runner.ErrConflict))
			},
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusConflict, code: protocol.ErrorConflict, calls: 1, audited: true,
		},
		{
			// Without the 413 mapping, an over-bound report answers 400.
			name: "report above the bound",
			store: func(p *reportProbe) func(io.Reader) error {
				return p.fail(fmt.Errorf("%w: a line above 64 KiB", runner.ErrReportTooLarge))
			},
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusRequestEntityTooLarge, code: protocol.ErrorInvalid, calls: 1, audited: true,
		},
		{
			name:   "lost claim in the store",
			store:  func(p *reportProbe) func(io.Reader) error { return p.fail(runner.ErrClaimLost) },
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusConflict, code: protocol.ErrorClaimLost, calls: 1, audited: true,
		},
		{
			name:   "store failure of the server",
			store:  func(p *reportProbe) func(io.Reader) error { return p.fail(errUnused) },
			call:   func(l *launcher) lcall { return l.upload(protocol.PathSessionSweepReport, []byte(reportLine)) },
			status: http.StatusInternalServerError, code: "", calls: 1, audited: true,
		},
	}
}

// requireSweepRefusal checks that entries hold one denial of the runner of s
// that names the claim, and no byte of the body.
func requireSweepRefusal(t *testing.T, s *sessionEnv, entries []audit.Entry) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("audit entries = %+v, want 1", entries)
	}

	e := &entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != s.runner.id ||
		!strings.Contains(e.Reason, "claim "+s.work.Operation+" ") {
		t.Fatalf("entry = %+v, want a denial of the runner that names the claim", *e)
	}

	if strings.Contains(fmt.Sprintf("%+v", *e), "version") {
		t.Fatalf("entry holds the bytes of the body: %+v", *e)
	}
}

// TestSweepReportNeedsASweepSession proves that a job session, a server with
// no sweep claimer and a session that lost its claim each get a refusal and no
// call of the report store.
func TestSweepReportNeedsASweepSession(t *testing.T) {
	t.Parallel()

	cases := map[string]func(t *testing.T, b backend){
		"job session":               refuseJobSessionReport,
		"server with no sweeps":     refuseReportWithNoSweeps,
		"lost claim at the handler": refuseReportOfLostClaimAtHandler,
		"lost claim":                refuseReportOfLostClaim,
		"runner that is gone":       refuseReportOfGoneRunner,
	}

	for _, b := range wiringBackends() {
		for name, run := range cases {
			t.Run(b.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				run(t, b)
			})
		}
	}
}

// refuseJobSessionReport sends a report to a job session.
func refuseJobSessionReport(t *testing.T, b backend) {
	t.Helper()

	var log *testAudit

	s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})
	l := s.launch()

	l.expect(t, "report of a job session", l.upload(protocol.PathSessionSweepReport, []byte(reportLine)),
		http.StatusBadRequest, protocol.ErrorInvalid)

	if log == nil {
		t.Fatal("the handler has no test audit log")
	}

	requireSweepRefusal(t, s, log.sweepRefusals())
}

// refuseReportWithNoSweeps sends a report to a server with no sweep claimer.
func refuseReportWithNoSweeps(t *testing.T, b backend) {
	t.Helper()

	s := newSweepEnv(t, b)
	l := s.launchSweep()

	var log *testAudit

	url := s.replica(func(cfg *runnerapi.Config) {
		cfg.Sweeps = nil

		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})

	l.expect(t, "report with no sweep claimer",
		via(l.upload(protocol.PathSessionSweepReport, []byte(reportLine)), url),
		http.StatusNotFound, protocol.ErrorNotFound)

	if log == nil {
		t.Fatal("the replica has no test audit log")
	}

	requireSweepRefusal(t, s, log.sweepRefusals())
}

// TestSweepReportNoScanStore proves that a handler with no sweep claimer
// answers 404 with the code not-found and the text that names the flag, and
// that it does not read the body.
func TestSweepReportNoScanStore(t *testing.T) {
	t.Parallel()

	const want = "the server has no scan store; start it with --database set to a SQLite or PostgreSQL database"

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSweepEnv(t, b)
			l := s.launchSweep()
			url := s.replica(func(cfg *runnerapi.Config) { cfg.Sweeps = nil })

			status, body := l.do(via(l.upload(protocol.PathSessionSweepReport, []byte(reportLine)), url))
			if status != http.StatusNotFound || errorCode(t, body) != protocol.ErrorNotFound {
				t.Fatalf("report with no scan store = %d %s, want 404 %s", status, body, protocol.ErrorNotFound)
			}

			if got := errorMessage(t, body); got != want {
				t.Fatalf("message = %q, want %q", got, want)
			}
		})
	}
}

// refuseReportOfLostClaimAtHandler calls the handler alone after a takeover, as
// a race between checkSession and the read of the claim: the refusal reaches the
// server, so it writes an audit entry.
func refuseReportOfLostClaimAtHandler(t *testing.T, b backend) {
	t.Helper()

	probe := &reportProbe{mu: sync.Mutex{}, calls: 0, body: nil}
	s, log := newSweepEnvWith(t, b, probe.drain)
	_ = s.launchSweep()

	s.takeOver()

	signed := sha256.Sum256([]byte(reportLine))

	status, body := runnerapi.SweepReportPut(t.Context(), s.handler, sweepSessionOf(s),
		runnerapi.SweepReportCall{
			Signed: signed[:], Body: strings.NewReader(reportLine), Length: int64(len(reportLine)),
		})

	if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorClaimLost {
		t.Fatalf("report after the takeover = %d %s, want 409 claim-lost", status, body)
	}

	if calls, _ := probe.seen(); calls != 0 {
		t.Fatalf("report store calls after a lost claim = %d, want 0", calls)
	}

	requireSweepRefusal(t, s, log.sweepRefusals())
}

// refuseReportOfGoneRunner calls the handler alone with a session of a runner
// that the store does not know, as a race in which the runner is removed
// between checkSession and the handler. The phase check refuses the claim, and
// the lookup of the runner fails, so the refusal has no namespace. It must
// write one entry in the installation scope.
func refuseReportOfGoneRunner(t *testing.T, b backend) {
	t.Helper()

	probe := &reportProbe{mu: sync.Mutex{}, calls: 0, body: nil}
	s, log := newSweepEnvWith(t, b, probe.drain)

	sess := sweepSessionOf(s)
	sess.Runner = "runner-that-is-gone"

	signed := sha256.Sum256([]byte(reportLine))

	status, body := runnerapi.SweepReportPut(t.Context(), s.handler, sess,
		runnerapi.SweepReportCall{
			Signed: signed[:], Body: strings.NewReader(reportLine), Length: int64(len(reportLine)),
		})

	if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorClaimLost {
		t.Fatalf("report of a runner that is gone = %d %s, want 409 claim-lost", status, body)
	}

	if calls, _ := probe.seen(); calls != 0 {
		t.Fatalf("report store calls for a runner that is gone = %d, want 0", calls)
	}

	entries := log.sweepRefusals()
	if len(entries) != 1 {
		t.Fatalf("sweep report refusal entries = %+v, want 1", entries)
	}

	e := &entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != sess.Runner || e.Namespace != audit.ServerScope ||
		!strings.Contains(e.Reason, "claim "+s.work.Operation+" ") {
		t.Fatalf("entry = %+v, want a denial of the runner in the installation scope that names the claim", *e)
	}
}

// refuseReportOfLostClaim sends a report after a takeover. The session store
// refuses the upload in checkSession with claim-lost, before the handler runs,
// as for a step or a log chunk of a job session. The shared session check writes
// the denial entry of that refusal: the session is expired, so no runner is
// named.
func refuseReportOfLostClaim(t *testing.T, b backend) {
	t.Helper()

	probe := &reportProbe{mu: sync.Mutex{}, calls: 0, body: nil}
	s, log := newSweepEnvWith(t, b, probe.drain)
	l := s.launchSweep()

	s.takeOver()

	l.expect(t, "report after the takeover", l.upload(protocol.PathSessionSweepReport, []byte(reportLine)),
		http.StatusConflict, protocol.ErrorClaimLost)

	if calls, _ := probe.seen(); calls != 0 {
		t.Fatalf("report store calls after a lost claim = %d, want 0", calls)
	}

	requireSessionRefusal(t, log, "session-expired")
}

// sweepSessionOf returns the session of the sweep claim of s for a direct
// call of the handler, as putLogBody does for a job session. The proof check
// is skipped, so the key stays empty.
func sweepSessionOf(s *sessionEnv) runner.Session {
	return runner.Session{
		ID: "", Kind: runner.SessionKindLauncher, Operation: s.work.Operation, Token: s.work.Token,
		Runner: s.runner.id, Key: runner.Key{Public: nil, CreatedAt: time.Time{}}, CreatedAt: time.Time{},
		StepUser: nil,
	}
}

// TestSweepReportHandlerChecks proves the checks of the handler that the
// proof wrapper refuses first: the length of the signed hash and the declared
// size of the body. Each case calls the handler alone, so only these checks
// stop the request and the report store sees no call.
func TestSweepReportHandlerChecks(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name+"/signed hash that is not a SHA-256", func(t *testing.T) {
			t.Parallel()

			probe := &reportProbe{mu: sync.Mutex{}, calls: 0, body: nil}
			s, log := newSweepEnvWith(t, b, probe.drain)

			// Without the length check, the store would drain the body and
			// the answer would be 401 bad-proof, not 400 invalid. The
			// answer holds the sentence of the sentinel only, never the
			// name of the header.
			status, body := runnerapi.SweepReportPut(t.Context(), s.handler, sweepSessionOf(s),
				runnerapi.SweepReportCall{
					Signed: []byte("short"), Body: strings.NewReader(reportLine),
					Length: int64(len(reportLine)),
				})

			if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
				t.Fatalf("report with a short signed hash = %d %s, want 400 invalid", status, body)
			}

			if calls, _ := probe.seen(); calls != 0 {
				t.Fatalf("report store calls = %d, want 0", calls)
			}

			requireSweepRefusal(t, s, log.sweepRefusals())
		})

		t.Run(b.name+"/declared size above the bound", func(t *testing.T) {
			t.Parallel()

			probe := &reportProbe{mu: sync.Mutex{}, calls: 0, body: nil}
			s, log := newSweepEnvWith(t, b, probe.drain)
			signed := sha256.Sum256([]byte(reportLine))

			// Without the declared-size check, the store would drain the
			// small body and the answer would be 204, not 413.
			status, body := runnerapi.SweepReportPut(t.Context(), s.handler, sweepSessionOf(s),
				runnerapi.SweepReportCall{
					Signed: signed[:], Body: strings.NewReader(reportLine), Length: 2 << 30,
				})

			if status != http.StatusRequestEntityTooLarge || errorCode(t, body) != protocol.ErrorInvalid {
				t.Fatalf("report that declares 2 GiB = %d %s, want 413 invalid", status, body)
			}

			if calls, _ := probe.seen(); calls != 0 {
				t.Fatalf("report store calls = %d, want 0", calls)
			}

			requireSweepRefusal(t, s, log.sweepRefusals())
		})
	}
}

// TestSweepReportFinishRefused proves that a finish of a sweep session is
// refused with the message that a sweep has no finish, and changes nothing.
func TestSweepReportFinishRefused(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newSweepEnvWith(t, b, nil)
			l := s.launchSweep()

			// A finish of a sweep session is refused with 400 and the catalog
			// code runner.sweep-no-finish, and writes one audit entry.
			status, body := l.do(
				l.post(
					protocol.PathSessionFinish,
					protocol.Finish{
						Succeeded:     true,
						Message:       "",
						ResourcesLeft: nil,
						LeaseLost:     false,
						UnstoredState: nil,
					},
				),
			)
			if status != http.StatusBadRequest || errorCode(t, body) != "runner.sweep-no-finish" ||
				errorMessage(t, body) != "a sweep has no finish" {
				t.Fatalf(
					"finish of a sweep = %d %s, want 400 runner.sweep-no-finish with a sweep has no finish",
					status, body,
				)
			}

			entries := log.entriesOf(sweepFinishAction)
			if len(entries) != 1 {
				t.Fatalf("sweep finish refusal entries = %+v, want 1", entries)
			}

			// The wire code stays invalid; the entry names the code of the
			// catalog.
			if !strings.HasPrefix(entries[0].Reason, "sweep finish refused: code runner.sweep-no-finish; ") {
				t.Fatalf("sweep finish refusal reason = %q, want the finish and its catalog code named",
					entries[0].Reason)
			}

			if reports := log.entriesOf(sweepReportAction); len(reports) != 0 {
				t.Fatalf("sweep report refusal entries = %+v, want none for a finish", reports)
			}
		})
	}
}

// refusingSweeps is a sweep claimer whose claim returns err.
type refusingSweeps struct {
	fakeSweeps

	err error
}

// newRefusingSweeps returns a sweep claimer whose claim returns err.
func newRefusingSweeps(err error) refusingSweeps {
	var base fakeSweeps

	return refusingSweeps{fakeSweeps: base, err: err}
}

func (r refusingSweeps) Claim(context.Context, durable.ClaimRequest) (runner.SweepClaim, error) {
	return runner.SweepClaim{}, r.err
}

// TestSweepClaimReleaseIsRecorded proves that a sweep claim that the claimer
// took, refused and released writes an audit entry and answers no work, and
// that another claim error writes none and returns the error.
func TestSweepClaimReleaseIsRecorded(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		err     error
		wantErr error
		want    int
	}{
		{
			name: "claim released after a change of the pool",
			err: fmt.Errorf(
				"%w: %w: %w", runner.ErrSweepClaimRefused, durable.ErrNoWork, runner.ErrInvalid,
			),
			wantErr: nil, want: 1,
		},
		{name: "claim that fails with another error", err: errUnused, wantErr: errUnused, want: 0},
	}

	for _, b := range wiringBackends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				requireReleaseRecords(t, b, tc.err, tc.wantErr, tc.want)
			})
		}
	}
}

// requireReleaseRecords polls with a sweep claimer whose claim returns claimErr,
// checks that the poll returns wantErr (nil for no work) and checks the number
// of audit entries of a released claim.
func requireReleaseRecords(t *testing.T, b backend, claimErr, wantErr error, want int) {
	t.Helper()

	s, log := newSweepEnvWith(t, b, nil)

	sweeps := newRefusingSweeps(claimErr)

	err := runnerapi.ClaimSweepWith(t.Context(), s.handler, sweeps,
		runnerapi.SweepPoll{Runner: s.runner.id, Pool: s.pool, Namespace: "acme"})
	if wantErr == nil && err != nil {
		t.Fatalf("claim error = %v, want nil for no work", err)
	}

	if wantErr != nil && !errors.Is(err, wantErr) {
		t.Fatalf("claim error = %v, want %v", err, wantErr)
	}

	entries := log.entriesOf("runner.sweep.claim.released")
	if len(entries) != want {
		t.Fatalf("release entries = %+v, want %d", entries, want)
	}

	if want == 1 && (entries[0].Outcome != audit.OutcomeDenied || entries[0].Subject != s.runner.id) {
		t.Fatalf("entry = %+v, want a record for the runner", entries[0])
	}
}

// TestSweepStateFailureReleaseIsRecorded proves that a sweep claim that the
// claimer took, failed to move and released writes the record of the release
// and answers no work. Without the ErrSweepClaimRefused wrap, the handler
// writes no entry.
func TestSweepStateFailureReleaseIsRecorded(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name+"/state failure after the claim", func(t *testing.T) {
			t.Parallel()

			s, log := newSweepEnvWith(t, b, nil)

			claimErr := fmt.Errorf(
				"%w: %w: %w", runner.ErrSweepClaimRefused, durable.ErrNoWork, runner.ErrSweepState,
			)
			sweeps := newRefusingSweeps(claimErr)

			err := runnerapi.ClaimSweepWith(t.Context(), s.handler, sweeps,
				runnerapi.SweepPoll{Runner: s.runner.id, Pool: s.pool, Namespace: "acme"})
			if err != nil {
				t.Fatalf("claim error = %v, want nil for no work", err)
			}

			entries := log.entriesOf("runner.sweep.claim.released")
			if len(entries) != 1 {
				t.Fatalf("release entries = %+v, want 1", entries)
			}

			if entries[0].Outcome != audit.OutcomeDenied || entries[0].Subject != s.runner.id {
				t.Fatalf("entry = %+v, want a record for the runner", entries[0])
			}
		})
	}
}

// TestSweepClaimRefusalIsRecorded proves that each refusal of a sweep claim
// before a claim exists writes one refusal entry and no release entry: a pool
// or a kind that the claimer refuses, a fence of another namespace, a refusal of
// the claim transaction, and a missing pool. The poll answers no work when the
// error wraps durable.ErrNoWork.
func TestSweepClaimRefusalIsRecorded(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
	}{
		{"pool that does not run sweeps", fmt.Errorf("scope of the sweep pool: %w", runner.ErrInvalid)},
		{"kind of another pool", fmt.Errorf("%w: kind names pool", runner.ErrInvalid)},
		{"fence of another namespace", fmt.Errorf("claim: %w", namespace.ErrFenced)},
		{"pool that is gone", fmt.Errorf("scope: %w", runner.ErrNotFound)},
		{
			"claim transaction that refuses",
			fmt.Errorf("%w: the claim transaction refused the sweep: %w", durable.ErrNoWork, runner.ErrInvalid),
		},
	}

	for _, b := range wiringBackends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				requireRefusalRecord(t, b, tc.err)
			})
		}
	}
}

// requireRefusalRecord polls with a sweep claimer whose claim returns claimErr
// and checks that the poll wrote one refusal entry and no release entry.
func requireRefusalRecord(t *testing.T, b backend, claimErr error) {
	t.Helper()

	s, log := newSweepEnvWith(t, b, nil)

	sweeps := newRefusingSweeps(claimErr)

	// The poll answers no work or the error, by the wrap of ErrNoWork.
	err := runnerapi.ClaimSweepWith(t.Context(), s.handler, sweeps,
		runnerapi.SweepPoll{Runner: s.runner.id, Pool: s.pool, Namespace: "acme"})
	if err != nil && !errors.Is(err, claimErr) {
		t.Fatalf("claim error = %v, want nil or %v", err, claimErr)
	}

	entries := log.entriesOf("runner.sweep.claim.refused")
	if len(entries) != 1 {
		t.Fatalf("refusal entries = %+v, want 1", entries)
	}

	if entries[0].Outcome != audit.OutcomeDenied || entries[0].Subject != s.runner.id {
		t.Fatalf("entry = %+v, want a record for the runner", entries[0])
	}

	if released := log.entriesOf("runner.sweep.claim.released"); len(released) != 0 {
		t.Fatalf("release entries = %+v, want none", released)
	}
}

// TestSweepClaimServerFailureWritesEntry proves that a poll whose sweep
// claimer fails with an error that no sentinel matches answers 500 and writes
// one denial entry with the reason server-failure and no release entry.
func TestSweepClaimServerFailureWritesEntry(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			r, log := failingSweepRunner(t, b)

			status, body := r.call(protocol.PathPoll, protocol.PollRequest{
				Wait: protocol.FromStd(time.Second), AssignmentVersion: runner.AssignmentVersion,
			})
			if status != http.StatusInternalServerError {
				t.Fatalf("poll with a failing sweep claimer = %d %s, want 500", status, body)
			}

			entries := log.entriesOf("runner.sweep.claim.refused")
			if len(entries) != 1 {
				t.Fatalf("claim refusal entries = %+v, want 1 for a server failure", entries)
			}

			if entries[0].Outcome != audit.OutcomeDenied || !strings.Contains(entries[0].Reason, "server-failure") {
				t.Fatalf("entry = %+v, want a denial with the reason server-failure", entries[0])
			}

			if entries := log.entriesOf("runner.sweep.claim.released"); len(entries) != 0 {
				t.Fatalf("release entries = %+v, want none for a server failure", entries)
			}
		})
	}
}

// failingSweepRunner serves a handler whose sweep claimer fails with
// errDiskFailed, and joins a runner to a pool for sweeps. It returns the
// runner and the audit log of the handler.
func failingSweepRunner(t *testing.T, b backend) (*fakeRunner, *testAudit) {
	t.Helper()

	var log *testAudit

	e := newEnvServing(t, b.open, func(_ stores, o *serveOptions) {
		o.mutate = func(cfg *runnerapi.Config) {
			cfg.Sweeps = newRefusingSweeps(errDiskFailed)

			if a, ok := cfg.Audit.(*testAudit); ok {
				log = a
			}
		}
	})
	if log == nil {
		t.Fatal("the handler has no test audit log")
	}

	status, body := e.admin("/api/dustpan/v1/namespaces/acme/runner-pools",
		map[string]any{"name": "scan", "purpose": "sweeps"})
	if status != http.StatusCreated {
		t.Fatalf("create pool = %d %s, want 201", status, body)
	}

	var pool struct {
		ID string `json:"id"`
	}

	decode(t, body, &pool)

	r := e.newRunner("scanner-1")
	if status, body = r.join(pool.ID, e.joinToken(pool.ID)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	return r, log
}

// TestSweepNoWorkWritesNoRelease proves that a claim that finds no work and
// took no claim writes no release record and no refusal record.
func TestSweepNoWorkWritesNoRelease(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name+"/no work with no release writes none", func(t *testing.T) {
			t.Parallel()

			s, log := newSweepEnvWith(t, b, nil)

			sweeps := newRefusingSweeps(durable.ErrNoWork)

			err := runnerapi.ClaimSweepWith(t.Context(), s.handler, sweeps,
				runnerapi.SweepPoll{Runner: s.runner.id, Pool: s.pool, Namespace: "acme"})
			if err != nil {
				t.Fatalf("claim error = %v, want nil for no work", err)
			}

			if entries := log.entriesOf("runner.sweep.claim.released"); len(entries) != 0 {
				t.Fatalf("release entries = %+v, want none", entries)
			}

			if entries := log.entriesOf("runner.sweep.claim.refused"); len(entries) != 0 {
				t.Fatalf("claim refusal entries = %+v, want none for an idle poll", entries)
			}
		})
	}
}
