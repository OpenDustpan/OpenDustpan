package sourcesvc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

func TestFetch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if err := w.run(t, w.input(t), 0); err != nil {
		t.Fatalf("the fetch: %v", err)
	}

	s := w.now(t)
	if !s.Ready || s.Pack.Size != int64(len(pack)) {
		t.Fatalf("the snapshot = %+v, want it ready with %d bytes", s, len(pack))
	}

	r, err := w.blobs(t).Open(t.Context(), w.ref(s.Pack.Blob))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	got, err := io.ReadAll(r)
	if err = errors.Join(err, r.Close()); err != nil || string(got) != pack {
		t.Errorf("the pack = %q, %v, want %q", got, err, pack)
	}

	// The operation can run again after its end was not recorded.
	if err = w.run(t, w.input(t), 0); err != nil || w.calls != 1 {
		t.Errorf("the second run = %v with %d fetches, want nil with 1", err, w.calls)
	}

	if keys := w.keys(t); len(keys) != 1 || !strings.Contains(keys[0].String(), w.ns.ID.String()+"/source/"+s.ID+"/") {
		t.Errorf("the blobs = %v, want one in the directory of the snapshot", keys)
	}
}

// TestSealed proves that the blob store never has the code in plaintext.
func TestSealed(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if err := w.run(t, w.input(t), 0); err != nil {
		t.Fatalf("the fetch: %v", err)
	}

	keys := w.keys(t)
	if len(keys) != 1 {
		t.Fatalf("the blobs = %v, want one", keys)
	}

	if raw := w.raw(t, keys[0]); bytes.Contains(raw, []byte(pack)) {
		t.Error("the blob has the pack in plaintext")
	}
}

func (w *world) raw(t *testing.T, key blob.Key) []byte {
	t.Helper()

	r, err := w.files.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}

	raw, err := io.ReadAll(r)
	if err = errors.Join(err, r.Close()); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}

	return raw
}

var errBusy = errors.New("status 503 of 10.0.0.1")

func TestFetchFailure(t *testing.T) {
	t.Parallel()

	const attempts = 3

	hidden := "no \x1b[31mcommit\u202e" + strings.Repeat("é", source.MaxReason)

	for name, tc := range map[string]struct {
		err   error
		first string // the reason after the first attempt
		last  string // the reason after the last attempt
	}{
		"no commit":        {source.Failed("the commit is not there", errBusy), "the commit is not there", ""},
		"a large pack":     {source.ErrTooLarge, "the code of the commit is larger", ""},
		"a bad request":    {portsource.ErrInvalid, "the request for the code is not valid", ""},
		"a hostile text":   {source.Failed(hidden, errBusy), "no  [31mcommit ", ""},
		"no text":          {fmt.Errorf("%w: %w", source.ErrFetchFailed, errBusy), "the server cannot get the code", ""},
		"a busy Git host":  {errBusy, "", "could not get the code from the Git host"},
		"a slow Git host":  {context.DeadlineExceeded, "", "did not send the code in time"},
		"maintenance mode": {maintenance.ErrInMaintenance, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			w.limit = attempts
			w.get = func(_ context.Context, to io.Writer) error {
				if _, err := io.WriteString(to, "PA"); err != nil {
					return fmt.Errorf("write: %w", err)
				}

				return tc.err
			}

			for failures, want := range []string{tc.first, tc.first, tc.first + tc.last} {
				w.checkFailure(t, failures, want)
			}

			if keys := w.keys(t); len(keys) != 0 {
				t.Errorf("the blobs %v stay after a failed fetch", keys)
			}
		})
	}
}

// checkFailure runs the operation after the number of failures, and checks the
// reason of the snapshot.
func (w *world) checkFailure(t *testing.T, failures int, want string) {
	t.Helper()

	err := w.run(t, w.input(t), failures)
	// The class of an error of a time limit hides that it is final.
	if err == nil || final(err) != (want != "" && !errors.Is(err, context.DeadlineExceeded)) {
		t.Errorf("the operation after %d failures = %v, final %v; want final %v", failures, err, final(err), want != "")
	}

	got := w.now(t).Failed
	if (got == "") != (want == "") || !strings.Contains(got, want) || strings.Contains(got, "10.0.0.1") {
		t.Errorf("the reason after %d failures = %q, want %q", failures, got, want)
	}
}

// brokenFiles is a blob store that fails in the middle of a write.
type brokenFiles struct{ blob.Store }

var errDisk = errors.New("no space on 10.0.0.2")

func (brokenFiles) Put(_ context.Context, _ blob.Key, r io.Reader) error {
	if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
		return fmt.Errorf("read: %w", err)
	}

	return errDisk
}

func TestFetchStoreFails(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.files = brokenFiles{Store: w.files}
	// More than the buffer of the sealed stream, so the Git host sends while the
	// store has failed.
	w.get = send(strings.Repeat("x", 1<<20))

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errDisk) {
		t.Errorf("the fetch = %v, want the error of the store", err)
	}

	if got := w.now(t).Failed; !strings.HasPrefix(got, "the server could not store the code") {
		t.Errorf("the reason = %q", got)
	}
}

// TestFetchStops cancels the operation at its last attempt. The commit is not the
// cause, so the snapshot does not fail.
func TestFetchStops(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.store = noContext{Store: w.store}
	ctx, cancel := context.WithCancel(t.Context())

	w.get = func(ctx context.Context, _ io.Writer) error {
		cancel()

		return fmt.Errorf("%w: %w", source.ErrFetchFailed, ctx.Err())
	}

	if err := w.runWith(ctx, t, w.input(t), 0); !errors.Is(err, context.Canceled) {
		t.Errorf("the fetch = %v, want context.Canceled", err)
	}

	if s := w.now(t); s.Failed != "" || s.Ready {
		t.Errorf("the snapshot = %+v, want it to wait", s)
	}
}

// TestLateWorker ends the snapshot while the Git host sends. The late pack does
// not count, and its blob goes away.
func TestLateWorker(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := sourcetest.Pack()

	w.get = func(ctx context.Context, to io.Writer) error {
		if err := w.store.Complete(ctx, w.snapshot.ID, first, w.fence()); err != nil {
			t.Errorf("Complete: %v", err)
		}

		return send(pack)(ctx, to)
	}

	if err := w.run(t, w.input(t), 0); err == nil {
		t.Error("a late worker ended with no error")
	}

	if s := w.now(t); s.Pack != first {
		t.Errorf("the pack = %+v, want the first one %+v", s.Pack, first)
	}

	if keys := w.keys(t); len(keys) != 0 {
		t.Errorf("the blobs %v of the late worker stay", keys)
	}
}

// lostAnswer is a store whose Complete commits and then gives an error.
type lostAnswer struct{ source.Store }

var errAnswer = errors.New("the connection to the database ended")

func (s lostAnswer) Complete(ctx context.Context, id string, p source.Pack, fence namespace.Fence) error {
	return errors.Join(s.Store.Complete(ctx, id, p, fence), errAnswer)
}

func TestLostAnswerKeepsThePack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.limit = 2
	w.store = lostAnswer{Store: w.store}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errAnswer) || !w.now(t).Ready {
		t.Errorf("the fetch = %v, want the error of the answer and a ready snapshot", err)
	}

	if err := w.run(t, w.input(t), 1); err != nil || w.calls != 1 {
		t.Errorf("the next attempt = %v with %d fetches, want nil and no new fetch", err, w.calls)
	}

	if keys := w.keys(t); len(keys) != 1 {
		t.Errorf("the blobs = %v, want the pack of the ready snapshot", keys)
	}
}

// lateCommit is a store whose Complete gives an error before its commit. The
// commit comes after the attempt.
type lateCommit struct {
	source.Store

	commit *func() error
}

func (s lateCommit) Complete(ctx context.Context, id string, p source.Pack, fence namespace.Fence) error {
	*s.commit = func() error { return s.Store.Complete(context.WithoutCancel(ctx), id, p, fence) }

	return errAnswer
}

func TestLateCommitKeepsThePack(t *testing.T) {
	t.Parallel()

	var commit func() error

	w := newWorld(t)
	w.limit = 2
	w.store = lateCommit{Store: w.store, commit: &commit}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errAnswer) {
		t.Fatalf("the fetch = %v, want the error of the answer", err)
	}

	if err := commit(); err != nil {
		t.Fatalf("the late commit: %v", err)
	}

	if keys := w.keys(t); len(keys) != 1 || !strings.HasSuffix(keys[0].String(), w.now(t).Pack.Blob) {
		t.Errorf("the blobs = %v, want the pack of the ready snapshot", keys)
	}
}

func TestFilterNeedsContent(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(f *portsource.Filter){
		"submodules":   func(f *portsource.Filter) { f.Submodules = []portsource.URLPattern{"https://git.example.com/*"} },
		"large files":  func(f *portsource.Filter) { f.LargeFiles = []portsource.URLPattern{"https://git.example.com/*"} },
		"failOnDenied": func(f *portsource.Filter) { f.FailOnDenied = true },
	} {
		w := newWorld(t)
		r := sourcetest.Request(acme)
		change(&r.Filter)
		w.snapshot = w.begin(t, r)

		if err := w.run(t, w.input(t), 0); !errors.Is(err, source.ErrFetchFailed) || w.calls != 0 {
			t.Errorf("%s: the fetch = %v with %d calls, want ErrFetchFailed with none", name, err, w.calls)
		}

		if got := w.now(t).Failed; !strings.Contains(got, "cannot get submodules or Git LFS objects") {
			t.Errorf("%s: the reason = %q", name, got)
		}
	}
}

func TestHostileInput(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	id := w.ns.ID.String()

	for name, input := range map[string]string{
		"no JSON":           `x`,
		"empty":             `{}`,
		"another field":     `{"namespaceID":"` + id + `","snapshot":"` + w.snapshot.ID + `","job":"job-1","x":1}`,
		"more data":         string(w.input(t)) + `{}`,
		"no namespace":      `{"snapshot":"` + w.snapshot.ID + `","job":"job-1"}`,
		"a path":            `{"namespaceID":"` + id + `","snapshot":"src-1/../src-2","job":"job-1"}`,
		"no job":            `{"namespaceID":"` + id + `","snapshot":"` + w.snapshot.ID + `"}`,
		"another namespace": `{"namespaceID":"ns-other","snapshot":"` + w.snapshot.ID + `","job":"job-1"}`,
		"another snapshot":  `{"namespaceID":"` + id + `","snapshot":"src-00000000000000000000","job":"job-1"}`,
	} {
		if err := w.run(t, []byte(input), 0); !final(err) {
			t.Errorf("%s: the operation = %v, want a final error", name, err)
		}
	}

	if s := w.now(t); w.calls != 0 || s.Ready || s.Failed != "" {
		t.Errorf("%d fetches, and the snapshot = %+v, want no change", w.calls, s)
	}
}

// TestSourceBlobSwap gives each reader the blob of another snapshot, of another
// attempt, and a changed blob.
func TestSourceBlobSwap(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	b := w.blobs(t)
	name, other := source.NewPackBlob(), source.NewPackBlob()

	if err := b.Put(t.Context(), w.ref(name), strings.NewReader(pack)); err != nil {
		t.Fatalf("Put: %v", err)
	}

	keys := w.keys(t)
	if len(keys) != 1 {
		t.Fatalf("the blobs = %v, want one", keys)
	}

	key := keys[0]
	raw := w.raw(t, key)
	changed := bytes.Clone(raw)
	changed[len(changed)-1] ^= 1

	elsewhere := w.ref(name)
	elsewhere.Snapshot = "src-00000000000000000000"

	for what, tc := range map[string]struct {
		ref sourcesvc.Ref
		raw []byte
	}{
		"another attempt":  {w.ref(other), raw},
		"another snapshot": {elsewhere, raw},
		"a changed blob":   {w.ref(source.NewPackBlob()), changed},
	} {
		at := strings.Replace(key.String(), w.snapshot.ID+"/"+name, tc.ref.Snapshot+"/"+tc.ref.Blob, 1)
		if err := w.files.Put(t.Context(), blob.Key(at), bytes.NewReader(tc.raw)); err != nil {
			t.Fatalf("copy the blob: %v", err)
		}

		r, err := b.Open(t.Context(), tc.ref)
		if err != nil {
			t.Fatalf("%s: Open: %v", what, err)
		}

		if _, err = io.ReadAll(r); !errors.Is(err, secret.ErrDecrypt) {
			t.Errorf("%s: read = %v, want ErrDecrypt", what, err)
		}

		if err = r.Close(); err != nil {
			t.Errorf("%s: Close: %v", what, err)
		}
	}
}

func TestHostileRef(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	good := w.ref(source.NewPackBlob())

	for name, change := range map[string]func(r *sourcesvc.Ref){
		"a path in the snapshot":  func(r *sourcesvc.Ref) { r.Snapshot = "src-1/../../x" },
		"a path in the blob":      func(r *sourcesvc.Ref) { r.Blob = "pack-1/../x" },
		"a path in the namespace": func(r *sourcesvc.Ref) { r.NamespaceID = "ns-1/../ns-2" },
		"no namespace":            func(r *sourcesvc.Ref) { r.NamespaceID = "" },
		"no namespace name":       func(r *sourcesvc.Ref) { r.Namespace = "" },
	} {
		ref := good
		change(&ref)

		b := w.blobs(t)
		if err := b.Put(t.Context(), ref, strings.NewReader(pack)); err == nil {
			t.Errorf("%s: Put gave no error", name)
		}

		if err := b.Delete(t.Context(), ref); err == nil {
			t.Errorf("%s: Delete gave no error", name)
		}

		if r, err := b.Open(t.Context(), ref); err == nil || r != nil {
			t.Errorf("%s: Open gave no error", name)
		}
	}

	if keys := w.keys(t); len(keys) != 0 {
		t.Errorf("the blobs = %v, want none", keys)
	}
}

// noContext is a store that writes also after the end of the context.
type noContext struct{ source.Store }

func (s noContext) Fail(ctx context.Context, id, reason string, fence namespace.Fence) error {
	return s.Store.Fail(context.WithoutCancel(ctx), id, reason, fence)
}

func TestFailedIsFinal(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if err := w.store.Fail(t.Context(), w.snapshot.ID, "no access", w.fence()); err != nil {
		t.Fatalf("Fail: %v", err)
	}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, source.ErrFetchFailed) || w.calls != 0 {
		t.Errorf("the fetch = %v with %d calls, want ErrFetchFailed with none", err, w.calls)
	}
}

// watchedFiles gives the error of each write, after an error of its own when it
// has read everything.
type watchedFiles struct {
	blob.Store

	atEnd error
	got   chan error
}

func (f watchedFiles) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	err := errors.Join(f.Store.Put(ctx, key, r), f.atEnd)
	f.got <- err

	return err
}

// TestStoreFailsAtTheEnd has a Git host that sent everything with no error.
func TestStoreFailsAtTheEnd(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.files = watchedFiles{Store: w.files, atEnd: errDisk, got: make(chan error, 1)}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errDisk) || w.now(t).Ready {
		t.Errorf("the fetch = %v, ready %v, want the error of the store", err, w.now(t).Ready)
	}
}

// TestCutPack proves that the blob store never commits the part of a pack that a
// failed fetch sent.
func TestCutPack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	files := watchedFiles{Store: w.files, atEnd: nil, got: make(chan error, 1)}
	w.files = files
	w.get = func(ctx context.Context, to io.Writer) error {
		return errors.Join(send(pack)(ctx, to), errBusy)
	}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errBusy) {
		t.Errorf("the fetch = %v, want the error of the Git host", err)
	}

	if err := <-files.got; err == nil {
		t.Error("the blob store committed a pack that is cut")
	}
}

// refuseAndStop is a store that ends the context of the operation and refuses the
// pack.
type refuseAndStop struct {
	source.Store

	cancel context.CancelFunc
}

func (s refuseAndStop) Complete(context.Context, string, source.Pack, namespace.Fence) error {
	s.cancel()

	return source.ErrConflict
}

func TestStopDeletesThePack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	w.store = refuseAndStop{Store: w.store, cancel: cancel}

	if err := w.runWith(ctx, t, w.input(t), 0); !errors.Is(err, source.ErrConflict) {
		t.Errorf("the fetch = %v, want ErrConflict", err)
	}

	if keys := w.keys(t); len(keys) != 0 {
		t.Errorf("the blobs %v stay after a stop", keys)
	}
}

// TestLostWriteDeletesThePack has a blob store that writes the pack and then gives
// an error.
func TestLostWriteDeletesThePack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.files = watchedFiles{Store: w.files, atEnd: errDisk, got: make(chan error, 1)}

	if err := w.run(t, w.input(t), 0); !errors.Is(err, errDisk) {
		t.Errorf("the fetch = %v, want the error of the store", err)
	}

	if keys := w.keys(t); len(keys) != 0 {
		t.Errorf("the blobs %v stay after a failed write", keys)
	}
}
