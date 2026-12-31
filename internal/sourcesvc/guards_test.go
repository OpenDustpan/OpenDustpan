package sourcesvc_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// final reports whether the runner never runs an operation again that ended with
// err. ErrorClass is the only part of the package durable that tells it.
func final(err error) bool { return durable.ErrorClass(err) == "permanent" }

// filesFunc is a blob store with another Put.
type filesFunc struct {
	blob.Store

	put func(ctx context.Context, key blob.Key, r io.Reader) error
}

func (f filesFunc) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	return f.put(ctx, key, r)
}

// TestStoreReadsAPart has a blob store that takes a part of the pack and gives no
// error. The Git host sent everything before.
func TestStoreReadsAPart(t *testing.T) {
	t.Parallel()

	for _, part := range []int64{0, 1, 40} {
		w := newWorld(t)
		files := w.files
		w.files = filesFunc{Store: files, put: func(ctx context.Context, key blob.Key, r io.Reader) error {
			return files.Put(ctx, key, io.LimitReader(r, part))
		}}

		if err := w.run(t, w.input(t), 0); err == nil || w.now(t).Ready {
			t.Errorf("%d bytes: the fetch = %v, ready %v, want an error", part, err, w.now(t).Ready)
		}

		if keys := w.keys(t); len(keys) != 0 {
			t.Errorf("%d bytes: the blobs %v stay", part, keys)
		}
	}
}

// TestStalledStore has a blob store that takes no data and does not end.
func TestStalledStore(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.limit, w.timeout = 2, 50*time.Millisecond
	w.files = filesFunc{Store: w.files, put: func(ctx context.Context, _ blob.Key, _ io.Reader) error {
		<-ctx.Done()

		return fmt.Errorf("a stalled store: %w", ctx.Err())
	}}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	err := w.runWith(ctx, t, w.input(t), 0)
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || final(err) {
		t.Errorf("the fetch = %v, want an end at its own limit that can pass", err)
	}
}

// TestStoppedStore has a Git host that fails at once, and a blob store that waits for the
// end of its context. The fetch ends with no wait for its limit.
func TestStoppedStore(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.limit, w.timeout = 2, time.Hour
	w.get = func(context.Context, io.Writer) error { return errBusy }
	w.files = filesFunc{Store: w.files, put: func(ctx context.Context, _ blob.Key, _ io.Reader) error {
		<-ctx.Done()

		return fmt.Errorf("a stalled store: %w", ctx.Err())
	}}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	if err := w.runWith(ctx, t, w.input(t), 0); !errors.Is(err, errBusy) || ctx.Err() != nil {
		t.Errorf("the fetch = %v, want the error of the Git host at once", err)
	}
}

// TestCutSource has a source that fails with an error that wraps io.EOF.
func TestCutSource(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	cut := io.MultiReader(strings.NewReader(strings.Repeat("x", 100_000)), iotest.ErrReader(
		fmt.Errorf("connection lost: %w", io.EOF),
	))

	if err := w.blobs(t).Put(t.Context(), w.ref(source.NewPackBlob()), cut); err == nil {
		t.Error("Put of a source that failed gave no error")
	}

	if keys := w.keys(t); len(keys) != 0 {
		t.Errorf("the blobs %v stay", keys)
	}
}

// TestEmptyPack has a Git host that sends no byte and no error.
func TestEmptyPack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.get = send("")
	w.checkFailure(t, 0, "too many attempts")

	if keys := w.keys(t); len(keys) != 0 {
		t.Errorf("the blobs %v stay", keys)
	}
}

// TestFailedBefore proves that an operation of a snapshot that failed ends for good.
func TestFailedBefore(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.get = func(context.Context, io.Writer) error { return source.ErrFetchFailed }

	for range 2 {
		if err := w.run(t, w.input(t), 0); !final(err) || w.calls != 1 {
			t.Errorf("the fetch = %v with %d calls, want a final error with one", err, w.calls)
		}
	}
}

// TestPanic proves that a panic of a dependency does not stop the server and leaves
// no goroutine. TestMain checks the goroutines.
func TestPanic(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	files := w.files
	w.files = filesFunc{Store: files, put: func(context.Context, blob.Key, io.Reader) error { panic("a store") }}

	if err := w.run(t, w.input(t), 0); err == nil || w.now(t).Ready {
		t.Errorf("a panic of the store: %v, want an error", err)
	}

	if got := w.now(t).Failed; !strings.HasPrefix(got, "the server could not store the code") {
		t.Errorf("the reason after a panic of the store = %q", got)
	}

	w = newWorld(t)
	w.get = func(context.Context, io.Writer) error { panic("a Git host") }

	defer func() {
		if recover() == nil {
			t.Error("the panic of the Git host did not reach the runner")
		}

		if keys := w.keys(t); len(keys) != 0 {
			t.Errorf("the blobs %v stay after a panic", keys)
		}
	}()

	if err := w.run(t, w.input(t), 0); err != nil {
		t.Errorf("run = %v", err)
	}
}

// TestGetterAnswer has a Git host whose answer is not about the bytes that it sent.
func TestGetterAnswer(t *testing.T) {
	t.Parallel()

	for name, answer := range map[string]func(int64, string) (int64, string){
		"size": func(size int64, sum string) (int64, string) { return size + 1, sum },
		"hash": func(size int64, _ string) (int64, string) { return size, strings.Repeat("0", 64) },
	} {
		w := newWorld(t)
		w.answer = answer

		if err := w.run(t, w.input(t), 0); err == nil || w.now(t).Ready || len(w.keys(t)) != 0 {
			t.Errorf("another %s: the fetch = %v, ready %v, want an error and no blob", name, err, w.now(t).Ready)
		}
	}
}

// changedRecord is a store that gives another snapshot than the caller asked for.
type changedRecord struct {
	source.Store

	change func(s *source.Snapshot)
}

func (s changedRecord) Get(ctx context.Context, ns namespace.Name, id string) (source.Snapshot, error) {
	got, err := s.Store.Get(ctx, ns, id)
	s.change(&got)

	return got, err
}

func TestAnotherRecord(t *testing.T) {
	t.Parallel()

	check := func(name string, w *world) {
		if err := w.run(t, w.input(t), 0); !final(err) || w.calls != 0 {
			t.Errorf("%s: the fetch = %v with %d calls, want a final error with none", name, err, w.calls)
		}
	}

	for name, change := range map[string]func(s *source.Snapshot){
		"another snapshot":       func(s *source.Snapshot) { s.ID = "src-00000000000000000000" },
		"another namespace ID":   func(s *source.Snapshot) { s.NamespaceID = "ns-other" },
		"another namespace name": func(s *source.Snapshot) { s.Request.Namespace = "other" },
	} {
		w := newWorld(t)
		w.store = changedRecord{Store: w.store, change: change}
		check(name, w)
	}

	w := newWorld(t)
	w.key = source.FetchKey("src-00000000000000000000")
	check("another start key", w)
}

// failingEnd is a store that refuses the end of a snapshot.
type failingEnd struct{ source.Store }

func (failingEnd) Complete(context.Context, string, source.Pack, namespace.Fence) error {
	return errAnswer
}

func TestRecordFails(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.store = failingEnd{Store: w.store}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errAnswer) {
		t.Errorf("the fetch = %v, want the error of the store", err)
	}

	if got := w.now(t).Failed; !strings.HasPrefix(got, "the server could not record the code") {
		t.Errorf("the reason = %q", got)
	}
}

// gapAtEnd is a store that the server cannot reach at the end of a snapshot.
type gapAtEnd struct{ source.Store }

func (gapAtEnd) Complete(context.Context, string, source.Pack, namespace.Fence) error {
	return fmt.Errorf("complete: %w", namespace.ErrUnreachable)
}

// TestGapAtTheLastAttempt proves that a database that cannot be reached does not
// end a fetch, also at its last attempt: the snapshot stores no reason, and the
// next run gets the code.
func TestGapAtTheLastAttempt(t *testing.T) {
	t.Parallel()

	last := durable.DefaultMaxAttempts - 1

	for name, set := range map[string]func(w *world){
		"the end of the snapshot": func(w *world) { w.store = gapAtEnd{Store: w.store} },
		"the Git host": func(w *world) {
			w.get = func(context.Context, io.Writer) error {
				return fmt.Errorf("read the credential: %w", namespace.ErrUnreachable)
			}
		},
	} {
		w := newWorld(t)
		store, get := w.store, w.get
		set(w)

		if err := w.run(t, w.input(t), last); !errors.Is(err, namespace.ErrUnreachable) || final(err) {
			t.Errorf("%s: the fetch in a gap = %v, want ErrUnreachable and another run", name, err)
		}

		if got := w.now(t).Failed; got != "" {
			t.Errorf("%s: the reason after a gap = %q, want none", name, got)
		}

		w.store, w.get = store, get

		if err := w.run(t, w.input(t), last); err != nil || !w.now(t).Ready {
			t.Errorf("%s: the fetch after the gap = %v, ready %v; want the code", name, err, w.now(t).Ready)
		}
	}
}

// failingFail is a store that cannot record a failure.
type failingFail struct{ source.Store }

func (failingFail) Fail(context.Context, string, string, namespace.Fence) error { return errAnswer }

func TestFailFails(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.store = failingFail{Store: w.store}
	w.get = func(context.Context, io.Writer) error { return source.ErrFetchFailed }

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errAnswer) || final(err) {
		t.Errorf("the fetch = %v, want the error of the store, and another attempt", err)
	}
}

// gone is a store whose snapshot goes away during the fetch.
type gone struct{ source.Store }

func (gone) Complete(context.Context, string, source.Pack, namespace.Fence) error {
	return source.ErrNotFound
}

func TestSnapshotGoesAway(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.store = gone{Store: w.store}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, source.ErrNotFound) {
		t.Errorf("the fetch = %v, want ErrNotFound", err)
	}

	if keys := w.keys(t); len(keys) != 0 {
		t.Errorf("the blobs %v stay after their snapshot went away", keys)
	}
}

// TestDefaultAttempts proves that 0 attempts means the default of the runner.
func TestDefaultAttempts(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.limit = 0
	w.get = func(context.Context, io.Writer) error { return errBusy }

	w.checkFailure(t, durable.DefaultMaxAttempts-2, "")
	w.checkFailure(t, durable.DefaultMaxAttempts-1, "too many attempts")
}

func TestNoGetter(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.limit, w.getterErr = 2, errBusy

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errBusy) || final(err) || w.calls != 0 {
		t.Errorf("the fetch = %v with %d calls, want an error that can pass and no call", err, w.calls)
	}
}

// TestOutOfScope proves that a refused key has an audit entry.
func TestOutOfScope(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.expectRefusal = true
	w.files = filesFunc{Store: w.files, put: func(context.Context, blob.Key, io.Reader) error {
		return blob.ErrOutOfScope
	}}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, blob.ErrOutOfScope) {
		t.Errorf("the fetch = %v, want ErrOutOfScope", err)
	}

	if len(w.refused) != 1 || w.refused[0] != "put" {
		t.Errorf("the audit entries = %v, want one for put", w.refused)
	}
}

// openFiles counts the blobs that are open.
type openFiles struct {
	blob.Store

	open *int
}

type countedBlob struct {
	io.ReadCloser

	open *int
}

func (b countedBlob) Close() error {
	*b.open--

	if err := b.ReadCloser.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}

	return nil
}

func (f openFiles) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	r, err := f.Store.Get(ctx, key)
	if err != nil {
		return nil, err
	}

	*f.open++

	return countedBlob{ReadCloser: r, open: f.open}, nil
}

func TestCloseClosesTheBlob(t *testing.T) {
	t.Parallel()

	open := 0
	w := newWorld(t)
	w.files = openFiles{Store: w.files, open: &open}
	b, ref := w.blobs(t), w.ref(source.NewPackBlob())

	if err := b.Put(t.Context(), ref, strings.NewReader(pack)); err != nil {
		t.Fatalf("Put: %v", err)
	}

	r, err := b.Open(t.Context(), ref)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if err = r.Close(); err != nil || open != 0 {
		t.Errorf("Close = %v, and %d blobs are open", err, open)
	}
}

func TestMissingDependency(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	b := w.blobs(t)

	good := sourcesvc.Config{
		Store:      w.store,
		Namespaces: w,
		Blobs:      b,
		Getter:     func(context.Context, source.FetchInput) (sourcesvc.Getter, error) { return w, nil },
		Logger:     slog.New(slog.DiscardHandler),
		Timeout:    0,
	}
	if _, err := sourcesvc.NewFetch(good); err != nil {
		t.Fatalf("NewFetch: %v", err)
	}

	for name, change := range map[string]func(c *sourcesvc.Config){
		"store":      func(c *sourcesvc.Config) { c.Store = nil },
		"namespaces": func(c *sourcesvc.Config) { c.Namespaces = nil },
		"blobs":      func(c *sourcesvc.Config) { c.Blobs = nil },
		"getter":     func(c *sourcesvc.Config) { c.Getter = nil },
		"logger":     func(c *sourcesvc.Config) { c.Logger = nil },
	} {
		cfg := good
		change(&cfg)

		if _, err := sourcesvc.NewFetch(cfg); !errors.Is(err, sourcesvc.ErrMissingDependency) {
			t.Errorf("no %s: NewFetch = %v, want ErrMissingDependency", name, err)
		}
	}

	_, noStore := sourcesvc.NewBlobs(nil, w.secrets, w.refusals(t))
	_, noSecrets := sourcesvc.NewBlobs(w.files, nil, w.refusals(t))
	_, noRecorder := sourcesvc.NewBlobs(w.files, w.secrets, nil)

	for _, err := range []error{noStore, noSecrets, noRecorder} {
		if !errors.Is(err, sourcesvc.ErrMissingDependency) {
			t.Errorf("NewBlobs = %v, want ErrMissingDependency", err)
		}
	}
}
