package recheck_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errGone refuses the caller.
var errGone = fmt.Errorf("%w: the caller is gone", identity.ErrUnauthenticated)

// checkOf returns a check that runs repeat.
func checkOf(repeat func() error) recheck.Check {
	var check recheck.Check

	check.Repeat, check.Action = repeat, "test:check"

	return check
}

// refuses reports whether err is the refusal of a watch for cause.
func refuses(err, cause error) bool {
	refusal, ok := errors.AsType[*recheck.RefusedError](err)

	return ok && errors.Is(err, recheck.ErrRefused) && errors.Is(refusal.Cause(), cause)
}

// watched is one request with a watch, and what its hooks received.
type watched struct {
	r       *http.Request
	watch   *recheck.Watch
	refused []recheck.Refusal
}

func watch(t *testing.T, body io.Reader) *watched {
	t.Helper()

	w := &watched{r: nil, watch: nil, refused: nil}
	w.r, w.watch = recheck.Start(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", body), recheck.Hooks{
		Answer: func(_ context.Context, rw http.ResponseWriter, err error) {
			http.Error(rw, err.Error(), http.StatusUnauthorized)
		},
		Refused: func(_ context.Context, refusal recheck.Refusal) { w.refused = append(w.refused, refusal) },
	})

	return w
}

// TestRefusalNeverEndsTheBody proves that a handler never gets a complete body
// of a caller who is gone, also when the last bytes come with the end.
func TestRefusalNeverEndsTheBody(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]io.Reader{
		"end after the bytes":    strings.NewReader(`{"a":1}`),
		"end with the bytes":     iotest.DataErrReader(strings.NewReader(`{"a":1}`)),
		"one byte for each read": iotest.OneByteReader(strings.NewReader(`{"a":1}`)),
		"empty chunked body":     io.MultiReader(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := watch(t, body)
			recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))

			for range 2 {
				_, err := io.ReadAll(w.r.Body)
				if !refuses(err, errGone) {
					t.Fatalf("read = %v, want the refusal", err)
				}
			}

			if len(w.refused) != 1 {
				t.Errorf("the hook ran %d times, want 1", len(w.refused))
			}
		})
	}
}

// moreAfterEnd gives an end, and then bytes and an end again.
type moreAfterEnd struct{ reads int }

func (m *moreAfterEnd) Read(p []byte) (int, error) {
	m.reads++

	if m.reads%2 == 1 {
		return 0, io.EOF
	}

	return copy(p, "late"), nil
}

// TestCauseNeverEndsTheBody proves that no cause makes the refusal look like the end of
// the body, and that each later read gives the refusal again and no byte.
func TestCauseNeverEndsTheBody(t *testing.T) {
	t.Parallel()

	for name, cause := range map[string]error{
		"end":            io.EOF,
		"unexpected end": io.ErrUnexpectedEOF,
		"network call":   &url.Error{Op: http.MethodPost, URL: "https://id.example/check", Err: io.EOF},
		"denied":         recheck.Denied(io.EOF),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := watch(t, new(moreAfterEnd))
			recheck.Add(w.r.Context(), checkOf(func() error { return cause }))

			for range 3 {
				n, err := w.r.Body.Read(make([]byte, 8))
				if n != 0 || !refuses(err, cause) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("read = %d %v, want the refusal", n, err)
				}
			}
		})
	}
}

// entryCase is one cause of a refusal and the place of its entry.
type entryCase struct {
	cause         error
	own           bool
	hook, entries int
	failed        bool
}

func (tc entryCase) run(t *testing.T) {
	t.Helper()

	w, own := watch(t, strings.NewReader("a")), 0
	check := checkOf(func() error { return tc.cause })

	if tc.own {
		check.Denied = func(error) { own++ }
	}

	recheck.Add(w.r.Context(), check)
	recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))

	if recheck.Recorded(w.r.Context()) {
		t.Error("an entry before the end of the body")
	}

	if _, err := io.ReadAll(w.r.Body); !refuses(err, tc.cause) || !recheck.Recorded(w.r.Context()) {
		t.Errorf("read = %v, want the refusal", err)
	}

	if own != tc.entries || len(w.refused) != tc.hook {
		t.Fatalf("own entries %d, hook %d, want %d and %d", own, len(w.refused), tc.entries, tc.hook)
	}

	if tc.hook == 1 && w.refused[0].Failed != tc.failed {
		t.Errorf("failed = %t, want %t", w.refused[0].Failed, tc.failed)
	}
}

// TestEachRefusalHasOneEntry proves that the watch has one entry written for each
// cause, that only a refusal of the caller counts as denied, and that a check with an
// entry of its own writes it in place of the hook.
func TestEachRefusalHasOneEntry(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]entryCase{
		"no access":             {cause: identity.ErrDenied, own: false, hook: 1, entries: 0, failed: false},
		"no caller":             {cause: identity.ErrUnauthenticated, own: false, hook: 1, entries: 0, failed: false},
		"marked":                {cause: recheck.Denied(errBroken), own: false, hook: 1, entries: 0, failed: false},
		"store error":           {cause: errBroken, own: false, hook: 1, entries: 0, failed: true},
		"no access, own entry":  {cause: identity.ErrDenied, own: true, hook: 0, entries: 1, failed: false},
		"store error, own hook": {cause: errBroken, own: true, hook: 1, entries: 0, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// TestSecondReaderDuringTheChecks proves that a second reader gets a refusal while the
// checks run, and the end when they passed.
func TestSecondReaderDuringTheChecks(t *testing.T) {
	t.Parallel()

	w := watch(t, strings.NewReader("a"))
	running, release, first := make(chan struct{}), make(chan struct{}), make(chan error, 1)

	recheck.Add(w.r.Context(), checkOf(func() error { close(running); <-release; return nil }))

	go func() {
		_, err := io.ReadAll(w.r.Body)
		first <- err
	}()

	<-running

	if n, err := w.r.Body.Read(make([]byte, 1)); n != 0 || !errors.Is(err, recheck.ErrRefused) {
		t.Errorf("read during the checks = %d %v, want a refusal", n, err)
	}

	close(release)

	if err := <-first; err != nil {
		t.Errorf("first reader: %v", err)
	}

	if _, err := io.ReadAll(w.r.Body); err != nil {
		t.Errorf("read after the checks: %v", err)
	}
}

// TestRefusalReachesADecoder proves that a decoder that has a complete value in
// its last read gets the refusal.
func TestRefusalReachesADecoder(t *testing.T) {
	t.Parallel()

	w := watch(t, iotest.DataErrReader(strings.NewReader(`{"a":1}`)))
	recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))

	var v map[string]int
	if err := json.NewDecoder(w.r.Body).Decode(&v); !refuses(err, errGone) {
		t.Fatalf("decode = %v %v, want the refusal", v, err)
	}
}

// TestChecksRunOnceAfterTheLastByte proves the order: no check before the end,
// then the drops, then each check one time. A check that comes during or after
// the end does not run.
func TestChecksRunOnceAfterTheLastByte(t *testing.T) {
	t.Parallel()

	w := watch(t, iotest.OneByteReader(strings.NewReader("ab")))
	ctx := w.r.Context()

	var steps []string

	add := func(name string) { recheck.Add(ctx, checkOf(func() error { steps = append(steps, name); return nil })) }
	recheck.Add(ctx, checkOf(func() error {
		steps = append(steps, "first")
		add("during")

		return nil
	}))
	add("second")
	w.watch.Forget(func(context.Context) { steps = append(steps, "drop") })

	if _, err := w.r.Body.Read(make([]byte, 1)); err != nil || len(steps) != 0 {
		t.Fatalf("first read: %v, steps %v", err, steps)
	}

	for range 2 {
		if _, err := io.ReadAll(w.r.Body); err != nil {
			t.Fatalf("read: %v", err)
		}
	}

	add("after")

	if got := strings.Join(steps, " "); got != "drop first second" {
		t.Errorf("steps = %q", got)
	}
}

// TestPanicOfACheckFailsClosed proves that a check that panics leaves a refusal.
func TestPanicOfACheckFailsClosed(t *testing.T) {
	t.Parallel()

	w := watch(t, strings.NewReader("a"))
	recheck.Add(w.r.Context(), checkOf(func() error { panic("check") }))

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the check did not panic")
			}
		}()

		_, err := io.ReadAll(w.r.Body)
		t.Errorf("read = %v, want a panic", err)
	}()

	if _, err := io.ReadAll(w.r.Body); !errors.Is(err, recheck.ErrRefused) {
		t.Errorf("read after the panic = %v, want the refusal", err)
	}

	if len(w.refused) != 1 || !w.refused[0].Failed || !errors.Is(w.refused[0].Cause, recheck.ErrPanicked) ||
		w.refused[0].Check.Action != "test:check" {
		t.Errorf("refusals = %+v, want one failure of the check that panicked", w.refused)
	}
}

// TestNoBodyHasNoWatch proves that a request with no body changes nothing.
func TestNoBodyHasNoWatch(t *testing.T) {
	t.Parallel()

	for _, body := range []io.Reader{nil, http.NoBody} {
		w := watch(t, body)
		if w.watch != nil {
			t.Fatal("a request with no body has a watch")
		}

		w.watch.Forget(func(context.Context) {})
		recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))
		recheck.AnswerWith(w.r.Context(), nil)

		rec := httptest.NewRecorder()
		w.watch.Serve(rec, w.r, http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			rw.WriteHeader(http.StatusNoContent)
		}))

		if rec.Code != http.StatusNoContent {
			t.Errorf("status = %d", rec.Code)
		}
	}
}

// TestRefusalReplacesTheAnswer proves that no answer of the handler reaches a
// refused caller, whatever the handler does with the failed read.
func TestRefusalReplacesTheAnswer(t *testing.T) {
	t.Parallel()

	for name, answer := range map[string]func(*testing.T, http.ResponseWriter){
		"success": func(t *testing.T, rw http.ResponseWriter) {
			t.Helper()
			rw.Header().Set("Set-Cookie", "a=b")
			rw.Header().Set("Content-Length", "2")
			rw.Header().Set("Content-Encoding", "gzip")
			rw.Header().Set("Location", "/new")
			rw.WriteHeader(http.StatusCreated)
			write(t, rw, "ok")
		},
		"body only": func(t *testing.T, rw http.ResponseWriter) {
			t.Helper()
			write(t, rw, "ok")
		},
		"nothing": func(*testing.T, http.ResponseWriter) {},
		"flush": func(t *testing.T, rw http.ResponseWriter) {
			t.Helper()

			if err := http.NewResponseController(rw).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkReplaced(t, answer)
		})
	}
}

// checkReplaced checks that the refusal takes the place of answer, with no header of
// it.
func checkReplaced(t *testing.T, answer func(*testing.T, http.ResponseWriter)) {
	t.Helper()

	w := watch(t, strings.NewReader("a"))
	recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))

	rec := httptest.NewRecorder()
	rec.Header().Set("X-Request-ID", "r1")
	w.watch.Serve(rec, w.r, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		drainRefused(t, r.Body)
		answer(t, rw)
	}))

	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), errGone.Error()) ||
		strings.Contains(rec.Body.String(), "ok") {
		t.Errorf("answer = %d %q", rec.Code, rec.Body)
	}

	for _, header := range []string{"Set-Cookie", "Content-Length", "Content-Encoding", "Location"} {
		if got := rec.Header().Get(header); got != "" {
			t.Errorf("%s = %q, want none", header, got)
		}
	}

	if rec.Header().Get("X-Request-ID") != "r1" {
		t.Error("the request ID is gone")
	}
}

// TestAnswerWith proves that an API can write the refusal in its own form.
func TestAnswerWith(t *testing.T) {
	t.Parallel()

	w := watch(t, strings.NewReader("a"))
	recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))
	recheck.AnswerWith(w.r.Context(), func(_ context.Context, rw http.ResponseWriter, _ error) {
		rw.WriteHeader(http.StatusTeapot)
	})

	rec := httptest.NewRecorder()
	w.watch.Serve(rec, w.r, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		drainRefused(t, r.Body)
	}))

	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, want the answer of the API", rec.Code)
	}
}

// deadlines records the deadlines that reach the connection.
type deadlines struct {
	*httptest.ResponseRecorder

	// err is the answer of the connection.
	err error
	set int
}

func (d *deadlines) SetReadDeadline(time.Time) error {
	d.set++

	return d.err
}

func (d *deadlines) SetWriteDeadline(time.Time) error {
	d.set++

	return d.err
}

// TestDeadlinesAndStreamsPass proves that the answer of a caller who stays is
// not changed, and that the deadlines reach the connection.
func TestDeadlinesAndStreamsPass(t *testing.T) {
	t.Parallel()

	w := watch(t, strings.NewReader("abc"))
	recheck.Add(w.r.Context(), checkOf(func() error { return nil }))

	at := time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)
	rec := &deadlines{ResponseRecorder: httptest.NewRecorder(), err: nil, set: 0}
	w.watch.Serve(rec, w.r, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ctl := http.NewResponseController(rw)
		if err := errors.Join(ctl.SetReadDeadline(at), ctl.SetWriteDeadline(at)); err != nil {
			t.Errorf("deadline: %v", err)
		}

		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read: %v", err)
		}

		rw.WriteHeader(http.StatusCreated)
		write(t, rw, string(b))

		if err := ctl.Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
	}))

	if rec.Code != http.StatusCreated || rec.Body.String() != "abc" || rec.set != 2 || !rec.Flushed {
		t.Errorf("answer = %d %q, %d deadlines, flushed %t", rec.Code, rec.Body, rec.set, rec.Flushed)
	}
}

// errBroken is a failure of the connection below the watch.
var errBroken = errors.New("the connection broke")

// brokenWriter fails each write.
type brokenWriter struct{ *httptest.ResponseRecorder }

func (brokenWriter) Write([]byte) (int, error) { return 0, errBroken }

// brokenBody fails its close.
type brokenBody struct{ io.Reader }

func (brokenBody) Close() error { return errBroken }

// TestErrorsBelowPass proves that the end of the body is exactly io.EOF, that a
// failure of the connection still reaches the handler, and that a body that broke
// runs no check: the handler has no complete body.
func TestErrorsBelowPass(t *testing.T) {
	t.Parallel()

	w := watch(t, strings.NewReader(""))
	if _, err := io.ReadAll(w.r.Body); err != nil {
		t.Errorf("read all = %v; io.ReadAll knows only the exact io.EOF as the end", err)
	}

	wrapped := fmt.Errorf("incomplete body: %w", io.EOF)
	w = watch(t, io.MultiReader(strings.NewReader("{}"), iotest.ErrReader(wrapped)))
	recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))
	if _, err := io.ReadAll(w.r.Body); !errors.Is(err, wrapped) || len(w.refused) != 0 {
		t.Errorf("wrapped end = %v with %d refusals, want the read error alone", err, len(w.refused))
	}

	w = watch(t, iotest.ErrReader(errBroken))
	recheck.Add(w.r.Context(), checkOf(func() error { return errGone }))

	_, err := io.ReadAll(w.r.Body)
	if !errors.Is(err, errBroken) || errors.Is(err, recheck.ErrRefused) || len(w.refused) != 0 {
		t.Errorf("read = %v with %d refusals, want the failure of the connection", err, len(w.refused))
	}

	w = watch(t, brokenBody{Reader: strings.NewReader("a")})
	if err := w.r.Body.Close(); !errors.Is(err, errBroken) {
		t.Errorf("close = %v, want the failure of the connection", err)
	}

	w.watch.Serve(brokenWriter{httptest.NewRecorder()}, w.r, http.HandlerFunc(
		func(rw http.ResponseWriter, _ *http.Request) {
			if _, err := io.WriteString(rw, "ok"); !errors.Is(err, errBroken) {
				t.Errorf("write = %v, want the failure of the connection", err)
			}
		},
	))
}

// write writes text as the answer of a handler.
func write(t *testing.T, rw http.ResponseWriter, text string) {
	t.Helper()

	if _, err := io.WriteString(rw, text); err != nil {
		t.Errorf("write: %v", err)
	}
}

// drainRefused reads body as a handler that ignores the failure of the read, which
// must be the refusal.
func drainRefused(t *testing.T, body io.Reader) {
	t.Helper()

	if _, err := io.Copy(io.Discard, body); !refuses(err, errGone) {
		t.Errorf("read = %v, want the refusal", err)
	}
}
