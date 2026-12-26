package sourcesvc_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	acme  = namespace.Name("acme")
	jobID = "job-1"
	pack  = "PACK of the commit"
)

// world is a server with one namespace and one snapshot that waits for its fetch.
type world struct {
	ns       namespace.Namespace
	store    source.Store
	files    blob.Store
	secrets  *secret.Service
	snapshot source.Snapshot
	// calls counts the fetches.
	calls int
	// get is the Git host.
	get func(ctx context.Context, w io.Writer) error
	// limit is the number of attempts of the runner.
	limit int
	// timeout is the limit of a transfer, and key is the start key of the operation.
	timeout time.Duration
	key     string
	// answer changes the answer of the Git host.
	answer func(size int64, sum string) (int64, string)
	// refused has the operations whose key was outside the scope.
	refused       []string
	getterErr     error
	expectRefusal bool
}

func newWorld(t *testing.T) *world {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})

	var none source.Snapshot

	w := &world{
		ns: namespace.Namespace{
			ID:                  namespace.NewID(),
			CreatedAt:           time.Unix(1, 0),
			Name:                acme,
			PrimaryInstallation: "one",
			FailoverVersion:     3,
			Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		},
		store: st.SourceSnapshots(), files: nil, secrets: nil,
		snapshot: none, calls: 0, get: send(pack), limit: 1,
		timeout: 0, key: "", answer: nil, refused: nil, getterErr: nil, expectRefusal: false,
	}

	if err = st.CreateNamespace(t.Context(), w.ns); err != nil {
		t.Fatalf("create the namespace: %v", err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Installation: "one", Now: nil})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	w.secrets, err = secret.NewService(secret.Config{
		Keys: st, Wrapper: wrapper, Namespaces: namespaces, Now: nil, MaxBatchBytes: 0,
	})
	if err != nil {
		t.Fatalf("secret service: %v", err)
	}

	w.files, err = fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the blob store: %v", err)
	}

	w.snapshot = w.begin(t, sourcetest.Request(acme))

	return w
}

// NamespaceByID implements sourcesvc.Namespaces.
func (w *world) NamespaceByID(_ context.Context, id namespace.ID) (namespace.Namespace, error) {
	if id != w.ns.ID {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return w.ns, nil
}

// Fetch implements sourcesvc.Getter.
func (w *world) Fetch(ctx context.Context, _ source.Request, to io.Writer) (int64, string, error) {
	w.calls++

	h := sha256.New()
	c := &counter{n: 0}

	if err := w.get(ctx, io.MultiWriter(to, h, c)); err != nil {
		return 0, "", err
	}

	size, sum := c.n, hex.EncodeToString(h.Sum(nil))
	if w.answer != nil {
		size, sum = w.answer(size, sum)
	}

	return size, sum, nil
}

func (w *world) begin(t *testing.T, r source.Request) source.Snapshot {
	t.Helper()

	s, _, err := w.store.Begin(t.Context(), r, jobID, w.fence())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	return s
}

func (w *world) fence() namespace.Fence {
	return namespace.Fence{Namespace: acme, FailoverVersion: w.ns.FailoverVersion}
}

type counter struct{ n int64 }

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))

	return len(p), nil
}

// send is a Git host that sends text.
func send(text string) func(context.Context, io.Writer) error {
	return func(_ context.Context, w io.Writer) error {
		if _, err := io.WriteString(w, text); err != nil {
			return fmt.Errorf("fetch the source: %w", err)
		}

		return nil
	}
}

// refusals is a recorder of refused keys.
type refusals struct {
	t *testing.T
	w *world
}

func (w *world) refusals(t *testing.T) refusals {
	t.Helper()

	return refusals{t: t, w: w}
}

func (r refusals) RecordOutOfScope(_ context.Context, _ namespace.ID, op string, where scopeaudit.Where) error {
	r.w.refused = append(r.w.refused, op)
	if !r.w.expectRefusal {
		r.t.Errorf("%s of a key outside the scope: %s", op, where)
	}

	return nil
}

func (w *world) blobs(t *testing.T) *sourcesvc.Blobs {
	t.Helper()

	b, err := sourcesvc.NewBlobs(w.files, w.secrets, w.refusals(t))
	if err != nil {
		t.Fatalf("NewBlobs: %v", err)
	}

	return b
}

// run runs the operation one time, after the given number of failures.
func (w *world) run(t *testing.T, input []byte, failures int) error {
	t.Helper()

	return w.runWith(t.Context(), t, input, failures)
}

func (w *world) runWith(ctx context.Context, t *testing.T, input []byte, failures int) error {
	t.Helper()

	f, err := sourcesvc.NewFetch(sourcesvc.Config{
		Store: w.store, Namespaces: w, Blobs: w.blobs(t),
		Getter: func(_ context.Context, in source.FetchInput) (sourcesvc.Getter, error) {
			if in.Job != jobID {
				t.Errorf("the fetch is for the job %q, want %q", in.Job, jobID)
			}

			return w, w.getterErr
		},
		Logger: slog.New(slog.DiscardHandler), Timeout: w.timeout,
	})
	if err != nil {
		t.Fatalf("NewFetch: %v", err)
	}

	var sc durable.StepContext

	sc.Operation.Input, sc.Operation.Failures = input, failures
	sc.Operation.Key = cmp.Or(w.key, source.FetchKey(w.snapshot.ID))

	_, err = f.Kind(w.limit).Steps[0].Run(ctx, sc)

	return err
}

func (w *world) input(t *testing.T) []byte {
	t.Helper()

	b, err := source.FetchInput{NamespaceID: w.ns.ID, Snapshot: w.snapshot.ID, Job: jobID}.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	return b
}

func (w *world) now(t *testing.T) source.Snapshot {
	t.Helper()

	s, err := w.store.Get(t.Context(), acme, w.snapshot.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	return s
}

func (w *world) ref(name string) sourcesvc.Ref {
	return sourcesvc.Ref{NamespaceID: w.ns.ID, Namespace: acme, Snapshot: w.snapshot.ID, Blob: name}
}

// keys returns the keys of the blob store.
func (w *world) keys(t *testing.T) []blob.Key {
	t.Helper()

	var keys []blob.Key

	err := blob.Walk(t.Context(), w.files, "", func(o blob.Object) error {
		keys = append(keys, o.Key)

		return nil
	})
	if err != nil {
		t.Fatalf("list the blobs: %v", err)
	}

	return keys
}
