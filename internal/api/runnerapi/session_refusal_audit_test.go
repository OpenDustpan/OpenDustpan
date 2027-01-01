package runnerapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sessionRefusedAction is the action of the denial entry of a refusal of the
// shared session check of an upload.
const sessionRefusedAction = "runner.session.refused"

// sessionIDBound is the longest subject of the proof of a job session that the
// server looks up.
const sessionIDBound = 128

// uploadRoute is an upload route that the shared session check guards. A
// sweep route runs under the claim of a sweep, the others under a job session.
type uploadRoute struct {
	name  string
	sweep bool
	path  string
}

func uploadRoutes() []uploadRoute {
	return []uploadRoute{
		{name: "log", sweep: false, path: logPath(0)},
		{name: "plan upload", sweep: false, path: planUploadPath(string(job.OutputPlanDisplay))},
		{name: "sweep report", sweep: true, path: protocol.PathSessionSweepReport},
	}
}

// sessionCheckCase is one refusal of the shared session check. The change turns
// a valid upload into the refused one.
type sessionCheckCase struct {
	name   string
	reason string
	status int
	code   string
	// lost is true when another runner takes the claim before the upload.
	lost   bool
	change func(l *launcher, c lcall) lcall
}

func sessionCheckCases() []sessionCheckCase {
	return []sessionCheckCase{
		{
			name: "proof of another key", reason: "proof-key",
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, lost: false,
			change: func(l *launcher, c lcall) lcall {
				_, other := newKeyPair(l.e.t)
				c.key = other

				return c
			},
		},
		{
			name: "missing hash header", reason: "hash-header",
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, lost: false,
			change: func(_ *launcher, c lcall) lcall {
				c.content = nil

				return c
			},
		},
		{
			name: "unknown session", reason: "session-unknown",
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, lost: false,
			change: func(_ *launcher, c lcall) lcall {
				c.subject = "session-that-was-never-opened"

				return c
			},
		},
		{
			// One byte above the bound of a session ID. Without the bound, the
			// store looks the subject up and the reason is session-unknown.
			name: "proof subject too long", reason: "proof-header",
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, lost: false,
			change: func(_ *launcher, c lcall) lcall {
				c.subject = strings.Repeat("s", sessionIDBound+1)

				return c
			},
		},
		{
			name: "expired session", reason: "session-expired",
			status: http.StatusConflict, code: protocol.ErrorClaimLost, lost: true,
			change: func(_ *launcher, c lcall) lcall { return c },
		},
	}
}

// openRoute returns a session of the route with its launcher and the audit log
// of its handler. A sweep route gets the claim of a sweep, a job route gets a
// job session.
func openRoute(t *testing.T, b backend, route uploadRoute) (*sessionEnv, *launcher, *testAudit) {
	t.Helper()

	if route.sweep {
		s, log := newSweepEnvWith(t, b, nil)
		l := s.launchSweep()

		return s, l, log
	}

	var log *testAudit

	s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})

	if log == nil {
		t.Fatal("the handler has no test audit log")
	}

	l := s.launch()

	return s, l, log
}

// requireSessionRefusal checks that log holds one denial of the shared session
// check, with the reason. A proof of another key does not verify the subject,
// so that refusal names no runner and lands in the installation scope, under the
// unverified subject, as every other refusal before a verified proof.
func requireSessionRefusal(t *testing.T, log *testAudit, reason string) {
	t.Helper()

	entries := log.entriesOf(sessionRefusedAction)
	if len(entries) != 1 {
		t.Fatalf("session refusal entries = %+v, want 1", entries)
	}

	e := &entries[0]
	if e.Outcome != audit.OutcomeDenied || !strings.Contains(e.Reason, "reason "+reason) {
		t.Fatalf("entry = %+v, want a denial with the reason %s", *e, reason)
	}

	if e.Subject != "unverified-launcher" || e.Namespace != audit.ServerScope || strings.Contains(e.Reason, "claim ") {
		t.Fatalf("entry = %+v, want the unverified subject in the installation scope", *e)
	}
}

// TestSessionRefusalIsRecorded proves that each refusal of the shared session
// check of an upload writes one denial entry, on each upload route. The entry
// names the reason, and no sweep or log entry is written for the same refusal.
func TestSessionRefusalIsRecorded(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, route := range uploadRoutes() {
			for _, tc := range sessionCheckCases() {
				t.Run(b.name+"/"+route.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()

					runSessionCheckCase(t, b, route, tc)
				})
			}
		}
	}
}

// runSessionCheckCase sends the refused upload of tc to route and checks the
// answer and the one denial entry of the shared session check.
func runSessionCheckCase(t *testing.T, b backend, route uploadRoute, tc sessionCheckCase) {
	t.Helper()

	s, l, log := openRoute(t, b, route)
	if tc.lost {
		s.takeOver()
	}

	c := tc.change(l, l.upload(route.path, []byte(reportLine)))
	l.expect(t, route.name+" "+tc.name, c, tc.status, tc.code)

	requireSessionRefusal(t, log, tc.reason)

	if n := len(log.entriesOf(sweepReportAction)) + len(log.entriesOf(logRefusedAction)); n != 0 {
		t.Fatalf("sweep and log refusal entries = %d, want none for the session check", n)
	}
}

// logRefusedAction is the action of the denial entry of a refused log chunk.
const logRefusedAction = "runner.log.refused"

// unreadBody fails the test when a server reads it.
type unreadBody struct {
	t *testing.T
}

// Read fails the test. A refused upload must not reach its body.
func (b unreadBody) Read([]byte) (int, error) {
	b.t.Errorf("the server read the body of an upload that it refused")

	return 0, io.EOF
}

// sendNoProof sends the call c with its release and its hash header, and no
// proof header.
func (l *launcher) sendNoProof(c lcall, release string) (int, []byte) {
	l.e.t.Helper()

	req, err := http.NewRequestWithContext(l.e.t.Context(), c.method, l.e.server.URL+c.path, bytes.NewReader(c.body))
	if err != nil {
		l.e.t.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, release)

	if c.content != nil {
		req.Header.Set(protocol.HeaderContentSHA256, hex.EncodeToString(sum(c.content)))
	}

	return l.e.send(req)
}

// TestUploadNoProofReadsNoBody proves that an upload with no proof header gets
// 401 bad-proof, that the server reads no byte of its body, and that the refusal
// writes its denial entry. The handler is called directly, so a read of the body
// by the server reaches the test.
func TestUploadNoProofReadsNoBody(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, route := range uploadRoutes() {
			t.Run(b.name+"/"+route.name, func(t *testing.T) {
				t.Parallel()

				s, _, log := openRoute(t, b, route)

				req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, route.path, unreadBody{t: t})
				req.Header.Set(protocol.HeaderRelease, "0.4.0")

				digest := sha256.Sum256([]byte(reportLine))
				req.Header.Set(protocol.HeaderContentSHA256, hex.EncodeToString(digest[:]))

				rec := httptest.NewRecorder()
				s.handler.ServeHTTP(rec, req)

				if rec.Code != http.StatusUnauthorized || errorCode(t, rec.Body.Bytes()) != protocol.ErrorBadProof {
					t.Fatalf("upload with no proof header = %d %s, want 401 bad-proof", rec.Code, rec.Body.Bytes())
				}

				requireSessionRefusal(t, log, "proof-header")
			})
		}
	}
}

// sendNoSubject sends the upload c with a proof header that is in the form of
// a proof but has no sub field, so that the subject of the parsed proof is
// empty.
func (l *launcher) sendNoSubject(c lcall) (int, []byte) {
	l.e.t.Helper()

	req, err := http.NewRequestWithContext(l.e.t.Context(), c.method, l.e.server.URL+c.path, bytes.NewReader(c.body))
	if err != nil {
		l.e.t.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, c.release)
	req.Header.Set(protocol.HeaderContentSHA256, hex.EncodeToString(sum(c.content)))
	req.Header.Set(protocol.HeaderProof, fmt.Sprintf("v1 key=%s t=%d n=%s sig=%s", l.id, c.at.UnixMilli(),
		newNonce(l.e.t), base64.RawURLEncoding.EncodeToString(make([]byte, 64))))

	return l.e.send(req)
}

// TestSessionEmptyProofSubjectIsRecorded proves that an upload whose proof has
// an empty subject gets 401 bad-proof and one denial entry with the reason
// proof-header. Without the check of the subject, the store looks up the empty
// subject and the reason is session-unknown.
func TestSessionEmptyProofSubjectIsRecorded(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, route := range uploadRoutes() {
			t.Run(b.name+"/"+route.name, func(t *testing.T) {
				t.Parallel()

				_, l, log := openRoute(t, b, route)

				status, body := l.sendNoSubject(l.upload(route.path, []byte(reportLine)))
				if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorBadProof {
					t.Fatalf("upload with an empty proof subject = %d %s, want 401 bad-proof", status, body)
				}

				requireSessionRefusal(t, log, "proof-header")
			})
		}
	}
}

// TestSessionReleaseRefusalIsRecorded proves that an upload with a release
// that the server refuses gets the answer of the release check and one denial
// entry with the reason release, on each upload route.
func TestSessionReleaseRefusalIsRecorded(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		release string
		status  int
		code    string
	}{
		{"no release", "-", http.StatusBadRequest, protocol.ErrorInvalid},
		{"not a release", "four", http.StatusBadRequest, protocol.ErrorInvalid},
		{"release ahead", "9.0.0", http.StatusUpgradeRequired, protocol.ErrorVersionAhead},
	}

	for _, b := range wiringBackends() {
		for _, route := range uploadRoutes() {
			for _, tc := range tests {
				t.Run(b.name+"/"+route.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()

					_, l, log := openRoute(t, b, route)

					c := l.upload(route.path, []byte(reportLine))
					c.release = tc.release
					l.expect(t, route.name+" "+tc.name, c, tc.status, tc.code)

					requireSessionRefusal(t, log, "release")
				})
			}
		}
	}
}

// failingSessions is the session store with a lookup of a session that
// returns err.
type failingSessions struct {
	runner.SessionStore

	err error
}

func (f failingSessions) Session(context.Context, string) (runner.Session, error) {
	var none runner.Session

	return none, f.err
}

// failingReplica serves a replica of the server of s whose lookup of a session
// returns fail. It returns the URL of the replica and its audit log.
func failingReplica(t *testing.T, s *sessionEnv, fail error) (string, *testAudit) {
	t.Helper()

	var log *testAudit

	url := s.replica(func(cfg *runnerapi.Config) {
		cfg.Handoffs = failingSessions{SessionStore: cfg.Handoffs, err: fail}

		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})

	if log == nil {
		t.Fatal("the replica has no test audit log")
	}

	return url, log
}

// TestSessionStoreRefusalIsRecorded proves the reason of a refusal that the
// session store gives: a retired runner is session-retired, and another error
// of the store is session-store, also when it answers 500 or more.
func TestSessionStoreRefusalIsRecorded(t *testing.T) {
	t.Parallel()

	tests := []storeRefusalCase{
		{
			name: "retired runner", err: fmt.Errorf("select session: %w", runner.ErrRetired),
			status: http.StatusForbidden, code: protocol.ErrorRetired, reason: "session-retired",
		},
		{
			name: "invalid session", err: fmt.Errorf("%w: the session is not valid", runner.ErrInvalid),
			status: http.StatusBadRequest, code: protocol.ErrorInvalid, reason: "session-store",
		},
		{
			name: "server error", err: errDiskFailed,
			status: http.StatusInternalServerError, code: "", reason: "session-store",
		},
		{
			name: "database unavailable", err: fmt.Errorf("select session: %w", namespace.ErrUnavailable),
			status: http.StatusServiceUnavailable, code: protocol.ErrorUnavailable, reason: "session-store",
		},
	}

	for _, b := range wiringBackends() {
		for _, route := range uploadRoutes() {
			for _, tc := range tests {
				t.Run(b.name+"/"+route.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()

					runStoreRefusalCase(t, b, route, tc)
				})
			}
		}
	}
}

// errDiskFailed is a store error that no sentinel of the protocol matches, so
// that the answer is 500.
var errDiskFailed = errors.New("disk failed")

// storeRefusalCase is one error of the lookup of a session and its answer.
type storeRefusalCase struct {
	name   string
	err    error
	status int
	code   string
	// reason is the reason of the one denial entry, or empty for none.
	reason string
}

// runStoreRefusalCase sends an upload of route to a replica whose lookup of a
// session returns the error of tc, and checks the answer and the denial entry.
func runStoreRefusalCase(t *testing.T, b backend, route uploadRoute, tc storeRefusalCase) {
	t.Helper()

	s, l, _ := openRoute(t, b, route)
	url, log := failingReplica(t, s, tc.err)

	l.expect(t, route.name+" "+tc.name, via(l.upload(route.path, []byte(reportLine)), url), tc.status, tc.code)

	if tc.reason == "" {
		if entries := log.entriesOf(sessionRefusedAction); len(entries) != 0 {
			t.Fatalf("session refusal entries = %+v, want none for a server error", entries)
		}

		return
	}

	requireSessionRefusal(t, log, tc.reason)
}

// TestSessionRefusalOnAJobRouteWritesEntry proves that the shared session
// check writes one denial entry for each refusal on every job route:
// step begin, step end, finish, and plan commit.
func TestSessionRefusalOnAJobRouteWritesEntry(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, rt := range jobSessionRoutes() {
			t.Run(b.name+"/"+rt.name, func(t *testing.T) {
				t.Parallel()

				runJobRouteRefusal(t, b, rt)
			})
		}

		// Plan commit is a separate route that also uses the session check.
		t.Run(b.name+"/plan commit", func(t *testing.T) {
			t.Parallel()

			runPlanCommitRefusal(t, b)
		})
	}
}

// jobSessionRoutes returns the job session routes that use the shared session
// check (excluding upload routes like log).
func jobSessionRoutes() []sessionRoute {
	return []sessionRoute{
		{
			name: "renew", status: http.StatusOK, call: "",
			build: func(l *launcher) lcall { return l.post(protocol.PathSessionRenew, nil) },
		},
		{
			name: "step begin", status: http.StatusNoContent, call: "begin:init",
			build: func(l *launcher) lcall {
				return l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil)
			},
		},
		{
			name: "step end", status: http.StatusNoContent, call: "end:init",
			build: func(l *launcher) lcall {
				now := time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)

				return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
					ExitCode: 0, StartedAt: now, FinishedAt: now, LogChunks: 0, LogSHA256: "",
					CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
					HelperDenials: nil, GitRefusals: nil,
				})
			},
		},
		{
			name: "finish", status: http.StatusNoContent, call: "",
			build: func(l *launcher) lcall {
				return l.post(
					protocol.PathSessionFinish,
					protocol.Finish{
						Succeeded:     true,
						Message:       "",
						ResourcesLeft: nil,
						LeaseLost:     false,
						UnstoredState: nil,
					},
				)
			},
		},
	}
}

// runJobRouteRefusal sends rt with a proof of another key, and to a replica
// whose store says that the runner is retired. It checks that each refusal
// writes one entry of the session check.
func runJobRouteRefusal(t *testing.T, b backend, rt sessionRoute) {
	t.Helper()

	var log *testAudit

	s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})
	if log == nil {
		t.Fatal("the handler has no test audit log")
	}

	l := s.launch()

	c := rt.build(l)

	_, other := newKeyPair(t)
	c.key = other
	l.expect(t, rt.name+" proof of another key", c, http.StatusUnauthorized, protocol.ErrorBadProof)

	url, replicaLog := failingReplica(t, s, runner.ErrRetired)
	l.expect(t, rt.name+" retired runner", via(rt.build(l), url), http.StatusForbidden, protocol.ErrorRetired)

	// A release that the server refuses is refused before the body is read.
	rel := rt.build(l)
	rel.release = "-"
	l.expect(t, rt.name+" no release", rel, http.StatusBadRequest, protocol.ErrorInvalid)

	sEntries := log.entriesOf(sessionRefusedAction)
	rEntries := replicaLog.entriesOf(sessionRefusedAction)
	// The proof-key and the release refusals are pre-verified refusals of the
	// same unverified subject on the same server. The limit is per reason code
	// and client, so each of them has its entry in the window, and the first one
	// does not hide the second. The retired refusal goes to the replica, which has
	// its own limiter.
	if len(sEntries) != 2 || len(rEntries) != 1 {
		t.Fatalf("session refusal entries on %s: server=%+v replica=%+v, want 2 and 1", rt.name, sEntries, rEntries)
	}

	for i, reason := range []string{"reason proof-key", "reason release"} {
		if !strings.Contains(sEntries[i].Reason, reason) {
			t.Fatalf("entry %d on %s = %q, want the %s", i, rt.name, sEntries[i].Reason, reason)
		}
	}
}

// TestSessionBodyRefusalOnAJobRouteWritesEntry proves that a job route whose
// JSON body is above the bound gets 400 invalid and one denial entry of the
// shared session check with the reason body. Each case uses its own server, so
// that the limit of repeated denials does not join this entry with the entry
// of another refusal of the unverified subject.
func TestSessionBodyRefusalOnAJobRouteWritesEntry(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, rt := range jobSessionRoutes() {
			t.Run(b.name+"/"+rt.name, func(t *testing.T) {
				t.Parallel()

				var log *testAudit

				s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
					if a, ok := cfg.Audit.(*testAudit); ok {
						log = a
					}
				})
				if log == nil {
					t.Fatal("the handler has no test audit log")
				}

				l := s.launch()

				c := rt.build(l)
				c.body = bytes.Repeat([]byte("a"), protocol.MaxBody+1)
				l.expect(t, rt.name+" body above the bound", c, http.StatusBadRequest, protocol.ErrorInvalid)

				requireSessionRefusal(t, log, "body")
			})
		}
	}
}

// TestSessionReleaseRefusalOnAJobRouteWritesEntry proves that a job route whose
// request has no release header, or a release outside the skew, gets the
// refusal of the release check and one denial entry of the shared session check
// with the reason release. The step-end route writes its own entry too. Each
// case uses its own server, so that the limit of repeated denials does not join
// this entry with the entry of another refusal of the unverified subject. With
// the entry removed from the release refusal of the session check, each case
// fails.
func TestSessionReleaseRefusalOnAJobRouteWritesEntry(t *testing.T) {
	t.Parallel()

	releases := []releaseCase{
		{"no release header", "-", http.StatusBadRequest, protocol.ErrorInvalid},
		{"release outside the skew", "9.9.9", http.StatusUpgradeRequired, ""},
	}

	for _, b := range wiringBackends() {
		for _, rt := range jobSessionRoutes() {
			for _, rel := range releases {
				t.Run(b.name+"/"+rt.name+"/"+rel.name, func(t *testing.T) {
					t.Parallel()

					runReleaseRefusal(t, b, rt, rel)
				})
			}
		}
	}
}

// releaseCase is a release header that the release check refuses, and the
// answer to it.
type releaseCase struct {
	name    string
	release string
	status  int
	code    string
}

// runReleaseRefusal sends rt with the release header release on its own
// server. It checks the answer, the one entry of the session check with the
// reason release, and the entry of the step-end route, which only the step-end
// route writes.
func runReleaseRefusal(t *testing.T, b backend, rt sessionRoute, rel releaseCase) {
	t.Helper()

	var log *testAudit

	s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})
	if log == nil {
		t.Fatal("the handler has no test audit log")
	}

	l := s.launch()

	c := rt.build(l)
	c.release = rel.release
	l.expect(t, rt.name+" with release "+rel.release, c, rel.status, rel.code)

	requireSessionRefusal(t, log, "release")

	wantEnd := 0
	if rt.name == "step end" {
		wantEnd = 1
	}

	if n := len(log.endRefusals()); n != wantEnd {
		t.Fatalf("step-end entries = %d, want %d", n, wantEnd)
	}
}

// runPlanCommitRefusal tests the session check on the plan commit route.
func runPlanCommitRefusal(t *testing.T, b backend) {
	t.Helper()

	var log *testAudit

	s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})
	if log == nil {
		t.Fatal("the handler has no test audit log")
	}

	l := s.launch()

	// Build a plan commit request using the launcher's post method which sets
	// the correct subject (session ID) and key.
	c := l.post(protocol.PathSessionPlanCommit, commitOf())

	_, other := newKeyPair(t)
	c.key = other
	l.expect(t, "plan commit proof of another key", c, http.StatusUnauthorized, protocol.ErrorBadProof)

	url, replicaLog := failingReplica(t, s, runner.ErrRetired)
	l.expect(t, "plan commit retired runner", via(c, url), http.StatusForbidden, protocol.ErrorRetired)

	n := len(log.entriesOf(sessionRefusedAction)) + len(replicaLog.entriesOf(sessionRefusedAction))
	// Two refusals (proof of another key + retired runner) each write one entry.
	if n != 2 {
		t.Fatalf("session refusal entries = %d, want 2 on plan commit", n)
	}
}

// CheckHandoffToken passes the check to the wrapped store.
func (f failingSessions) CheckHandoffToken(
	ctx context.Context,
	sum string,
	kind runner.SessionKind,
	now time.Time,
) error {
	return forwardHandoffCheck(ctx, f.SessionStore, sum, kind, now)
}
