package runnerapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	sourceCommit = "1111111111111111111111111111111111111111"
	sourcePack   = "a pack with\x00raw bytes"
	sourceGone   = "the source of this job is not on the server; start the job again"
)

// errDial is a fault whose text must not reach a launcher.
var errDial = errors.New("dial 10.0.0.1")

// codeJobs is a job reader whose jobs name the commit revision.
type codeJobs struct {
	runnerapi.JobReader

	revision string
}

func (c codeJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := c.JobReader.Get(ctx, id)
	if err != nil {
		return job.Job{}, fmt.Errorf("get: %w", err)
	}

	j.Spec.Location.Revision, j.Spec.Location.Directory = c.revision, "infra/prod"

	return j, nil
}

// fakeSources is a runnerapi.SourceReader in memory. It keeps what the handler asked.
type fakeSources struct {
	snapshot source.Snapshot
	findErr  error
	openErr  error
	content  string

	mu    sync.Mutex
	asked []string
	// pack replaces the content when it is not nil.
	pack io.ReadCloser
}

func (f *fakeSources) OfJob(_ context.Context, ns namespace.Name, id string) (source.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked = append(f.asked, string(ns)+"/"+id)

	return f.snapshot, f.findErr
}

func (f *fakeSources) Open(_ context.Context, s *source.Snapshot) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked = append(f.asked, "open "+s.ID)

	if f.openErr != nil {
		return nil, f.openErr
	}

	if f.pack != nil {
		return f.pack, nil
	}

	return io.NopCloser(strings.NewReader(f.content)), nil
}

func (f *fakeSources) setPack(pack io.ReadCloser) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.pack = pack
}

func (f *fakeSources) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.asked)
}

// readySource returns the snapshot of the job of the cases, with its pack.
func readySource() *fakeSources {
	var f fakeSources

	f.snapshot.ID, f.snapshot.Ready, f.content = "src-one", true, sourcePack
	f.snapshot.Request.Namespace, f.snapshot.Request.Commit = "acme", sourceCommit
	f.snapshot.Request.Format = source.FormatSHA1
	f.snapshot.Pack = source.Pack{Blob: "pack-one", SHA256: textHash(sourcePack), Size: int64(len(sourcePack))}

	return &f
}

// sourceServer returns the URL of a server whose jobs name the commit revision.
func (s *planEnv) sourceServer(revision string, sources runnerapi.SourceReader) string {
	return s.replica(func(cfg *runnerapi.Config) {
		cfg.Jobs, cfg.Sources = codeJobs{JobReader: s.planJobs, revision: revision}, sources
	})
}

// sourceCase is one state of the code of a job, with the answer of the source path and
// the pack that the assignment names.
type sourceCase struct {
	name    string
	change  func(f *fakeSources)
	status  int
	code    string
	message string
	// assigned is true when the assignment has the hash of the pack.
	assigned bool
}

func sourceCases() []sourceCase {
	gone := func(name string, change func(f *fakeSources), assigned bool) sourceCase {
		return sourceCase{name, change, http.StatusConflict, protocol.ErrorSourceFailed, sourceGone, assigned}
	}

	return []sourceCase{
		{"ready", func(*fakeSources) {}, http.StatusOK, "", "", true},
		{
			"the fetch runs", func(f *fakeSources) { f.snapshot.Ready = false }, http.StatusConflict,
			protocol.ErrorSourceNotReady, "the server still gets the code of this job", false,
		},
		{
			"the fetch failed", func(f *fakeSources) { f.snapshot.Ready, f.snapshot.Failed = false, "no such commit" },
			http.StatusConflict, protocol.ErrorSourceFailed, "no such commit", false,
		},
		gone("no snapshot, as after a restore", func(f *fakeSources) { f.findErr = source.ErrNotFound }, false),
		gone("a snapshot of another commit", func(f *fakeSources) {
			f.snapshot.Request.Commit = strings.Repeat("2", 40)
		}, false),
		gone("a snapshot of another namespace", func(f *fakeSources) { f.snapshot.Request.Namespace = "other" }, false),
		gone("the pack is gone", func(f *fakeSources) { f.openErr = blob.ErrNotFound }, true),
		gone("the key of the pack is gone", func(f *fakeSources) { f.openErr = secret.ErrShredded }, true),
		{
			"the store fails", func(f *fakeSources) { f.findErr = errDial },
			http.StatusInternalServerError, "", "internal error", false,
		},
		{
			"the blob store fails", func(f *fakeSources) { f.openErr = errDial },
			http.StatusInternalServerError, "", "internal error", true,
		},
	}
}

// TestSourceStates proves each answer of the source path, and that the assignment names
// the commit in each state, so that no launcher reads the job as one without code.
func TestSourceStates(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range sourceCases() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				checkSourceState(t, b, &tc)
			})
		}
	}
}

// checkSourceState opens a session whose job has the state tc and asks for the source.
func checkSourceState(t *testing.T, b backend, tc *sourceCase) {
	t.Helper()

	f := readySource()
	tc.change(f)

	s := newPlanEnv(t, b, 0, nil)
	x := s.newExchange(s.runner.handoff(s.work.Operation))
	status, body := s.exchangeAt(s.sourceServer(sourceCommit, f), x)

	if status != http.StatusOK {
		t.Fatalf("exchange = %d %s, want 200: a second exchange with the token is refused", status, body)
	}

	var resp protocol.SessionResponse

	decode(t, body, &resp)

	want := protocol.Source{
		Commit: sourceCommit, ObjectFormat: "sha1", PackSHA256: "", PackSize: 0, Directory: "infra/prod",
		Submodules: nil, LargeFiles: nil,
	}
	if tc.assigned {
		want.PackSHA256, want.PackSize = textHash(sourcePack), int64(len(sourcePack))
	}

	if got := resp.Assignment.Source; got == nil || !reflect.DeepEqual(*got, want) {
		t.Errorf("the source of the assignment = %+v, want %+v", got, want)
	}

	l := &launcher{e: s.sessionEnv, id: resp.Session, pub: x.pub, priv: x.priv}
	checkSource(t, s, l, tc, f)
}

// checkSource gets the source as the launcher l and compares the answer with tc.
func checkSource(t *testing.T, s *planEnv, l *launcher, tc *sourceCase, f *fakeSources) {
	t.Helper()

	resp, body := l.fetch(t, l.get(protocol.PathSessionSource), s.sourceServer(sourceCommit, f))
	if resp.status != tc.status {
		t.Fatalf("source = %d %s, want %d", resp.status, body, tc.status)
	}

	if tc.status == http.StatusOK {
		h := resp.header
		if body != sourcePack || resp.length != int64(len(sourcePack)) ||
			h.Get("Content-Type") != "application/octet-stream" || h.Get(protocol.HeaderCommit) != sourceCommit ||
			h.Get(protocol.HeaderPackSHA256) != textHash(sourcePack) {
			t.Errorf("source = %q %v, want the pack with its commit, hash and size", body, h)
		}

		return
	}

	var got protocol.Error

	decode(t, []byte(body), &got)

	if got.Message != tc.message || (tc.code != "" && got.Code != tc.code) {
		t.Errorf("source = %+v, want %s %q", got, tc.code, tc.message)
	}

	if retry := resp.header.Get("Retry-After"); (retry == "5") != (tc.code == protocol.ErrorSourceNotReady) {
		t.Errorf("Retry-After = %q for the code %s", retry, got.Code)
	}
}

// sourceAnswer is an answer of the source path.
type sourceAnswer struct {
	status int
	header http.Header
	length int64
}

// fetch sends the call c to the server at url and returns the answer and its body.
func (*launcher) fetch(t *testing.T, c lcall, url string) (sourceAnswer, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), c.method, url+c.path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set(protocol.HeaderRelease, c.release)
	req.Header.Set(protocol.HeaderProof, signedProof(t, &c))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	body, err := io.ReadAll(resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatal(err)
	}

	return sourceAnswer{status: resp.StatusCode, header: resp.Header, length: resp.ContentLength}, string(body)
}

// TestSourceOfAnotherJob proves that the snapshot comes from the claim of the session: a
// request that names another job, snapshot or namespace changes nothing.
func TestSourceOfAnotherJob(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newPlanEnv(t, b, 0, nil)
			l := s.launch()
			f := readySource()
			hostile := protocol.PathSessionSource + "?job=job-2&snapshot=src-two&namespace=other"

			resp, body := l.fetch(t, l.get(hostile), s.sourceServer(sourceCommit, f))
			if resp.status != http.StatusOK {
				t.Fatalf("source = %d %s", resp.status, body)
			}

			if got := f.calls(); !slices.Equal(got, []string{"acme/job-1", "open src-one"}) {
				t.Errorf("the handler asked for %q, want the job of the claim", got)
			}
		})
	}
}

// TestSourceRefusals proves the refusals before the read of a snapshot.
func TestSourceRefusals(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newPlanEnv(t, b, 0, nil)
			l := s.launch()
			f := readySource()
			c := l.get(protocol.PathSessionSource)

			l.expect(t, "a job with no commit", via(c, s.sourceServer("", f)), http.StatusNotFound,
				protocol.ErrorNotFound)
			l.expect(t, "a server with no snapshots", via(c, s.sourceServer(sourceCommit, nil)), http.StatusConflict,
				protocol.ErrorSourceFailed)

			noJobs := s.replica(func(cfg *runnerapi.Config) {
				cfg.Jobs, cfg.Recorder, cfg.Plans, cfg.Artifacts, cfg.Sources = nil, nil, nil, nil, f
			})
			l.expect(t, "a server with no jobs", via(c, noJobs), http.StatusNotFound, protocol.ErrorNotFound)

			url := s.sourceServer(sourceCommit, f)
			other := c
			_, other.key = newKeyPair(t)
			l.expect(t, "another key", via(other, url), http.StatusUnauthorized, protocol.ErrorBadProof)

			url, log := s.auditedReplica(func(cfg *runnerapi.Config) {
				cfg.Jobs, cfg.Sources = codeJobs{JobReader: s.planJobs, revision: sourceCommit}, f
			})

			s.takeOver()
			l.expect(t, "a lost claim", via(l.get(protocol.PathSessionSource), url), http.StatusConflict,
				protocol.ErrorClaimLost)

			if got := log.withReason("runner.session.refused", "session-expired"); len(got) != 1 {
				t.Errorf("the lost claim wrote %d entries, want 1", len(got))
			}

			if got := f.calls(); len(got) != 0 {
				t.Errorf("a refused call asked for %q", got)
			}
		})
	}
}

// anyJob is a job reader that answers a job with a commit for each ID.
type anyJob struct {
	runnerapi.JobReader
}

func (anyJob) Get(context.Context, job.ID) (job.Job, error) {
	var j job.Job

	j.Spec.Location.Revision = sourceCommit

	return j, nil
}

// TestSourceOfASweep proves that a sweep, which has no job, gets no source.
func TestSourceOfASweep(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSweepEnv(t, b)
			l, f := s.launchSweep(), readySource()

			l.expect(t, "a sweep", l.get(protocol.PathSessionSource), http.StatusNotFound, protocol.ErrorNotFound)

			// This server finds a job with a commit for each ID, also for the empty one.
			url := s.replica(func(cfg *runnerapi.Config) { cfg.Jobs, cfg.Sources = anyJob{JobReader: nil}, f })
			l.expect(t, "a sweep with a job", via(l.get(protocol.PathSessionSource), url), http.StatusNotFound,
				protocol.ErrorNotFound)

			if got := f.calls(); len(got) != 0 {
				t.Errorf("a sweep asked for %q", got)
			}
		})
	}
}

// TestAssignmentWithoutCode proves that a job that names no commit has no source.
func TestAssignmentWithoutCode(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newPlanEnv(t, b, 0, nil)
			f := readySource()
			status, body := s.exchangeAt(s.sourceServer("", f), s.newExchange(s.runner.handoff(s.work.Operation)))

			if status != http.StatusOK || strings.Contains(string(body), `"source"`) || len(f.calls()) != 0 {
				t.Errorf("exchange = %d %s after %q, want no source", status, body, f.calls())
			}
		})
	}
}

// deadlineWriter records the time limits and the flush of an answer.
type deadlineWriter struct {
	*httptest.ResponseRecorder

	limits []time.Time
	// flushed is the number of time limits before the flush.
	flushed int
	err     error
}

func (w *deadlineWriter) SetWriteDeadline(at time.Time) error {
	w.limits = append(w.limits, at)

	return w.err
}

func (w *deadlineWriter) FlushError() error {
	w.flushed = len(w.limits)

	return w.err
}

// sourceHandler is a handler with the code f of the job of a session, its log, and a
// function that makes a request for the source.
type sourceHandler struct {
	http.Handler

	log *bytes.Buffer
	ask func() *http.Request
}

func newSourceHandler(t *testing.T, f *fakeSources) sourceHandler {
	t.Helper()

	var log bytes.Buffer

	s := newPlanEnv(t, wiringBackends()[0], 0, nil)
	l := s.launch()

	h, _, _ := serve(t, s.store, serveOptions{
		now: s.clock.now, authz: identity.AdminOnly{}, claimer: s.claimer, recorder: s.jobs, jobs: s.jobs,
		logger: slog.New(slog.NewTextHandler(&log, nil)),
		mutate: func(cfg *runnerapi.Config) {
			cfg.Jobs, cfg.Sources = codeJobs{JobReader: s.planJobs, revision: sourceCommit}, f
		},
	})

	return sourceHandler{Handler: h, log: &log, ask: func() *http.Request {
		c := l.get(protocol.PathSessionSource)
		req := httptest.NewRequestWithContext(t.Context(), c.method, c.path, http.NoBody)
		req.Header.Set(protocol.HeaderRelease, c.release)
		req.Header.Set(protocol.HeaderProof, signedProof(t, &c))

		return req
	}}
}

// TestSourceTimeLimit proves that the stream has a time limit up to its last byte, that
// the next request of the connection does not keep it, and that no byte goes out when the
// server cannot set it.
func TestSourceTimeLimit(t *testing.T) {
	t.Parallel()

	h := newSourceHandler(t, readySource())

	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), limits: nil, flushed: 0, err: nil}
	h.ServeHTTP(w, h.ask())

	if w.Code != http.StatusOK || len(w.limits) != 2 || w.limits[0].IsZero() || !w.limits[1].IsZero() ||
		w.flushed != 1 {
		t.Errorf("source = %d with the time limits %v and the flush after %d, want one limit, the flush and its end",
			w.Code, w.limits, w.flushed)
	}

	w = &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), limits: nil, flushed: 0, err: errDial}
	h.ServeHTTP(w, h.ask())

	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), sourcePack) {
		t.Errorf("source with no time limit = %d %q, want 500 and no pack", w.Code, w.Body)
	}
}

// TestSourceRefusalLog proves that the log names the cause of a job without code, which
// the launcher does not get.
func TestSourceRefusalLog(t *testing.T) {
	t.Parallel()

	f := readySource()
	f.snapshot.Request.Commit = strings.Repeat("2", 40)
	h := newSourceHandler(t, f)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, h.ask())

	const cause = "the snapshot of the job has another commit or namespace"

	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), cause) {
		t.Errorf("source = %d %s, want 409 with no cause", w.Code, w.Body)
	}

	if !strings.Contains(h.log.String(), cause) {
		t.Errorf("the log has no cause: %s", h.log)
	}
}

// waitingPack is a pack that ends when the test closes free.
type waitingPack struct {
	opened chan struct{}
	free   chan struct{}
}

func (p waitingPack) Read([]byte) (int, error) {
	p.opened <- struct{}{}

	<-p.free

	return 0, io.EOF
}

func (waitingPack) Close() error { return nil }

// TestSourceStreams proves that a session has at most two streams at the same time, and
// that the end of a stream gives its place back.
func TestSourceStreams(t *testing.T) {
	t.Parallel()

	f := readySource()
	slow := waitingPack{opened: make(chan struct{}), free: make(chan struct{})}
	f.pack = slow
	h := newSourceHandler(t, f)

	var streams sync.WaitGroup

	for range 2 {
		w, req := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), limits: nil, flushed: 0, err: nil}, h.ask()

		streams.Go(func() { h.ServeHTTP(w, req) })
		<-slow.opened
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, h.ask())

	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("a third stream = %d %s, want 429 with Retry-After", w.Code, w.Body)
	}

	close(slow.free)
	streams.Wait()

	f.setPack(nil)

	next := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), limits: nil, flushed: 0, err: nil}
	h.ServeHTTP(next, h.ask())

	if next.Code != http.StatusOK || next.Body.String() != sourcePack {
		t.Errorf("a stream after the others = %d %q, want the pack", next.Code, next.Body)
	}
}
