package sourcesvc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// stepFetch is the name of the only step of the operation. The store keeps it.
const stepFetch = "fetch"

// DefaultTimeout is longer than the limit of the Getter, so a slow Git host ends with
// the error of the Getter.
const DefaultTimeout = 45 * time.Minute

// cleanupTimeout bounds the delete of a pack that no snapshot names. It is short, so
// that a worker that stops gives back its claim before the claim expires.
const cleanupTimeout = 5 * time.Second

// Namespaces reads a namespace by its stable ID.
type Namespaces interface {
	// NamespaceByID returns namespace.ErrNotFound for an unknown ID.
	NamespaceByID(ctx context.Context, id namespace.ID) (namespace.Namespace, error)
}

// Getter gets the pack of a commit. It is the part of source.Fetcher that this
// server uses: it has no reader of submodules and Git LFS pointers.
type Getter interface {
	// Fetch has the contract of source.Fetcher.Fetch.
	Fetch(ctx context.Context, r source.Request, w io.Writer) (size int64, sum string, err error)
}

// Config holds the dependencies of the operation. Each one is required.
type Config struct {
	Store      source.Store
	Namespaces Namespaces
	Blobs      *Blobs
	// Getter returns the Getter for the fetch that the job of in started. The
	// audit entry of a refused address names the job.
	Getter func(ctx context.Context, in source.FetchInput) (Getter, error)
	// Timeout bounds the transfer of one pack from the Git host into the blob
	// store. The zero value means DefaultTimeout.
	Timeout time.Duration
	Logger  *slog.Logger
}

// Fetch runs the operation source.fetch.
type Fetch struct {
	cfg Config
}

// NewFetch returns the operation of cfg, or ErrMissingDependency.
func NewFetch(cfg Config) (*Fetch, error) {
	if cfg.Store == nil || cfg.Namespaces == nil || cfg.Blobs == nil || cfg.Getter == nil || cfg.Logger == nil {
		return nil, fmt.Errorf("%w: the fetch of the source", ErrMissingDependency)
	}

	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}

	return &Fetch{cfg: cfg}, nil
}

// Kind returns the durable kind of the operation. maxAttempts is
// durable.RunnerConfig.MaxAttempts of the runner that runs it, and 0 means
// durable.DefaultMaxAttempts: at the last attempt, the operation writes the reason
// to the snapshot, so that the job can show it.
func (f *Fetch) Kind(maxAttempts int) durable.KindSpec {
	if maxAttempts <= 0 {
		maxAttempts = durable.DefaultMaxAttempts
	}

	return durable.KindSpec{
		Kind: source.KindFetch, Version: source.FetchVersion, MinVersion: source.FetchVersion,
		Steps: []durable.Step{{Name: stepFetch, Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
			return nil, f.run(ctx, sc.Operation, sc.Operation.Failures+1 >= maxAttempts)
		}}},
		EndStuck: nil,
	}
}

// errMismatch reports a record that is not the record of the operation.
var errMismatch = errors.New("the source snapshot is not the snapshot of the operation")

// work is what one operation fetches.
type work struct {
	in       source.FetchInput
	fence    namespace.Fence
	snapshot source.Snapshot
}

// read returns the work of the operation, from the records of the stores.
func (f *Fetch) read(ctx context.Context, op durable.Operation) (work, error) {
	var none work

	in, err := source.DecodeFetchInput(op.Input)
	if err != nil {
		return none, durable.Permanent(err)
	}

	if op.Key != source.FetchKey(in.Snapshot) {
		return none, durable.Permanent(errMismatch)
	}

	ns, err := f.cfg.Namespaces.NamespaceByID(ctx, in.NamespaceID)
	if err != nil {
		return none, permanentWhen(namespace.ErrNotFound, fmt.Errorf("read the namespace of a fetch: %w", err))
	}

	s, err := f.cfg.Store.Get(ctx, ns.Name, in.Snapshot)
	if err != nil {
		return none, permanentWhen(source.ErrNotFound, fmt.Errorf("read the snapshot of a fetch: %w", err))
	}

	// Defense in depth: the store reads the snapshot by its ID and its namespace.
	// This check stays so that a store with a wrong query cannot write the code of
	// one namespace into another.
	if s.ID != in.Snapshot || s.NamespaceID != in.NamespaceID || s.Request.Namespace != ns.Name {
		return none, durable.Permanent(errMismatch)
	}

	return work{
		in: in, fence: namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}, snapshot: s,
	}, nil
}

// run gets the pack of the snapshot that the operation names. The step can run again
// after each stop: a snapshot at its end is not fetched again.
func (f *Fetch) run(ctx context.Context, op durable.Operation, last bool) error {
	w, err := f.read(ctx, op)
	if err != nil {
		return err
	}

	if w.snapshot.Ready {
		return nil
	}

	if w.snapshot.Failed != "" {
		return durable.Permanent(fmt.Errorf("%w: %s", source.ErrFetchFailed, w.snapshot.Failed))
	}

	err = f.store(ctx, w.in, &w.snapshot, w.fence)
	if err == nil {
		return nil
	}

	reason := reasonOf(err, last)
	// A step that must stop, a server in maintenance mode and a database that
	// cannot be reached say nothing about the commit. The operation runs again,
	// also after the last attempt: the runner counts no failure for a gap.
	if reason == "" || ctx.Err() != nil || errors.Is(err, maintenance.ErrInMaintenance) ||
		errors.Is(err, namespace.ErrUnreachable) {
		return err
	}

	if failErr := f.cfg.Store.Fail(ctx, w.in.Snapshot, reason, w.fence); failErr != nil {
		return fmt.Errorf("record the failure of a fetch: %w", errors.Join(failErr, err))
	}

	return durable.Permanent(err)
}

// permanentWhen marks err as final when it wraps final.
func permanentWhen(final, err error) error {
	if errors.Is(err, final) {
		return durable.Permanent(err)
	}

	return err
}

// errContentNeeded reports a source filter that wants content that this server
// cannot get.
var errContentNeeded = errors.New("this server release cannot get submodules or Git LFS objects. Remove submodules, " +
	"largeFiles and failOnDenied from the source filter of the namespace, and start the job again")

// store gets the pack, stores it and makes the snapshot ready.
func (f *Fetch) store(ctx context.Context, in source.FetchInput, s *source.Snapshot, fence namespace.Fence) error {
	if len(s.Request.Filter.Submodules) != 0 || len(s.Request.Filter.LargeFiles) != 0 || s.Request.Filter.FailOnDenied {
		return source.Failed(errContentNeeded.Error(), errContentNeeded)
	}

	getter, err := f.cfg.Getter(ctx, in)
	if err != nil {
		return fmt.Errorf("prepare a fetch: %w", err)
	}

	// Each attempt has a blob of its own, so a late worker never changes a pack
	// that a launcher reads.
	ref := Ref{
		NamespaceID: in.NamespaceID, Namespace: fence.Namespace, Snapshot: in.Snapshot, Blob: source.NewPackBlob(),
	}

	size, sum, err := f.transfer(ctx, getter, s.Request, ref)
	if err != nil {
		f.discard(ctx, ref)

		return err
	}

	pack := source.Pack{Blob: ref.Blob, SHA256: sum, Size: size}
	if pack.Validate() != nil {
		// The Git host sent this pack, so the request of the job is not the fault.
		f.discard(ctx, ref)

		return errPack
	}

	err = f.cfg.Store.Complete(ctx, in.Snapshot, pack, fence)
	if errors.Is(err, source.ErrConflict) || errors.Is(err, source.ErrNotFound) {
		// The store refused the pack, so no snapshot names the blob.
		f.discard(ctx, ref)
	}

	if err != nil {
		// Another error can come after the commit, or before a commit that is still
		// on its way. The snapshot can name the blob then, so the blob stays. The
		// next attempt finds a ready snapshot, and the sweep deletes a blob that no
		// snapshot names.
		return fmt.Errorf("%w: %w", errRecord, err)
	}

	return nil
}

// discard deletes the blob ref, which no snapshot names. The sweep deletes a blob
// that stays.
func (f *Fetch) discard(ctx context.Context, ref Ref) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	if err := f.cfg.Blobs.Delete(ctx, ref); err != nil {
		f.cfg.Logger.WarnContext(ctx, "cannot delete the pack of a failed fetch, so it stays for the sweep",
			slog.String("snapshot", ref.Snapshot), slog.String("error", durable.ErrorClass(err)))
	}
}

// errPack reports a pack that no snapshot can have, for example an empty one.
var errPack = errors.New("the pack of the code is not valid")

// errStore reports a pack that the blob store did not take.
var errStore = errors.New("the server could not store the code")

// errRecord reports a pack that the database did not record.
var errRecord = errors.New("the server could not record the code")

// errStopped ends the write of a pack whose fetch failed.
var errStopped = errors.New("the fetch of the code ended")

// transfer writes the pack of r to the blob ref, while the Git host sends it.
func (f *Fetch) transfer(
	ctx context.Context, getter Getter, r source.Request, ref Ref,
) (int64, string, error) {
	// The Getter bounds the network only. This limit also ends a blob store that
	// takes no more data.
	ctx, cancel := context.WithTimeout(ctx, f.cfg.Timeout)
	defer cancel()

	var putErr error

	pr, pw := io.Pipe()
	done := make(chan struct{})

	go func() {
		defer close(done)

		// The Git host sends no more after this. A blob store that ended with no
		// error and did not read the whole pack fails the fetch too.
		putErr = f.put(ctx, ref, pr)
		putErr = errors.Join(putErr, pr.CloseWithError(errors.Join(errStore, putErr)))
	}()

	// A panic of the Getter also ends the write. After a complete pack, this does
	// nothing.
	defer func() {
		pw.CloseWithError(errStopped)
		cancel()
		<-done
	}()

	counted := &meter{to: pw, sum: sha256.New(), size: 0}

	size, sum, err := getter.Fetch(ctx, r, counted)
	if err == nil {
		err = counted.check(size, sum)
	}

	if err == nil {
		err = pw.Close()
	} else {
		pw.CloseWithError(errStopped)
		cancel() // A store that takes no more data must not hold a fetch that failed.
	}

	<-done

	// An error of the store ends the fetch, so the store is the cause of both.
	if putErr != nil && (err == nil || errors.Is(err, errStore)) {
		return 0, "", putErr
	}

	if err != nil {
		return 0, "", fmt.Errorf("get the code: %w", err)
	}

	return size, sum, nil
}

// put writes the pack in r to the blob ref. It runs in a goroutine of its own, where
// a panic would stop the server, so it returns a panic as an error.
func (f *Fetch) put(ctx context.Context, ref Ref, r io.Reader) (err error) {
	defer func() {
		if v := recover(); v != nil {
			// The runner logs the class of an error only, so the stack goes to the log here.
			f.cfg.Logger.ErrorContext(ctx, "the write of a source pack panicked",
				slog.String("snapshot", ref.Snapshot), slog.String("stack", string(debug.Stack())))

			err = fmt.Errorf("%w: panic: %v", errStore, v)
		}
	}()

	if err = f.cfg.Blobs.Put(ctx, ref, r); err != nil {
		return fmt.Errorf("%w: %w", errStore, err)
	}

	return nil
}

// errMeter reports a Getter whose answer is not about the bytes that it sent.
var errMeter = errors.New("the size or the hash of the code is not the one of the bytes that arrived")

// meter counts and hashes the bytes of a pack, and refuses a pack above the limit.
//
// Defense in depth: the Getter has the same limit and computes the same values. The
// meter stays so that a Getter without them cannot fill the blob store, or record a
// hash that the blob does not have.
type meter struct {
	to   io.Writer
	sum  hash.Hash
	size int64
}

// Write implements io.Writer.
func (m *meter) Write(p []byte) (int, error) {
	if int64(len(p)) > source.MaxPack-m.size {
		return 0, source.ErrTooLarge
	}

	n, err := m.to.Write(p)
	m.size += int64(n)
	m.sum.Write(p[:n])

	if err != nil {
		return n, fmt.Errorf("write the pack: %w", err)
	}

	return n, nil
}

func (m *meter) check(size int64, sum string) error {
	if size != m.size || sum != hex.EncodeToString(m.sum.Sum(nil)) {
		return errMeter
	}

	return nil
}

// reasonOf returns the reason of a fetch that ends with err, and an empty text
// when the operation must run again. Each text is fixed or of a source.FailedError:
// the text of another error can name an address of the server, and the record of the
// operation has it.
func reasonOf(err error, last bool) string {
	var failed *source.FailedError

	switch {
	case errors.As(err, &failed):
		return visibleText(failed.Text())
	case errors.Is(err, source.ErrFetchFailed):
		return "the server cannot get the code from the Git host"
	case errors.Is(err, source.ErrTooLarge):
		return "the code of the commit is larger than the limit of the server"
	case errors.Is(err, portsource.ErrInvalid):
		return "the request for the code is not valid"
	case !last:
		return ""
	case errors.Is(err, errStore):
		return errStore.Error() + ", after too many attempts"
	case errors.Is(err, errRecord):
		return errRecord.Error() + ", after too many attempts"
	case errors.Is(err, context.DeadlineExceeded):
		return "the Git host did not send the code in time, after too many attempts"
	default:
		return "the server could not get the code from the Git host, after too many attempts"
	}
}

// visibleText returns s as a valid reason: a Git host controls a part of the text.
func visibleText(s string) string {
	s = strings.Map(func(r rune) rune {
		if ident.IsHiddenRune(r) {
			return ' '
		}

		return r
	}, strings.ToValidUTF8(s, "?"))

	if len(s) > source.MaxReason {
		s = strings.ToValidUTF8(s[:source.MaxReason], "")
	}

	return s
}
