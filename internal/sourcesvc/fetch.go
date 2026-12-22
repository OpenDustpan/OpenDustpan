package sourcesvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

// cleanupTimeout bounds the delete of a pack that no snapshot names.
const cleanupTimeout = 30 * time.Second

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
	Getter func(in source.FetchInput) Getter
	Logger *slog.Logger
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
			return nil, f.run(ctx, sc.Operation.Input, sc.Operation.Failures+1 >= maxAttempts)
		}}},
	}
}

// run gets the pack of the snapshot that input names. The step can run again after
// each stop: a snapshot at its end is not fetched again.
func (f *Fetch) run(ctx context.Context, input []byte, last bool) error {
	in, err := source.DecodeFetchInput(input)
	if err != nil {
		return durable.Permanent(err)
	}

	ns, err := f.cfg.Namespaces.NamespaceByID(ctx, in.NamespaceID)
	if err != nil {
		return permanentWhen(namespace.ErrNotFound, fmt.Errorf("read the namespace of a fetch: %w", err))
	}

	snapshot, err := f.cfg.Store.Get(ctx, ns.Name, in.Snapshot)
	if err != nil {
		return permanentWhen(source.ErrNotFound, fmt.Errorf("read the snapshot of a fetch: %w", err))
	}

	if snapshot.Ready {
		return nil
	}

	if snapshot.Failed != "" {
		return durable.Permanent(fmt.Errorf("%w: %s", source.ErrFetchFailed, snapshot.Failed))
	}

	fence := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}

	err = f.store(ctx, in, &snapshot, fence)
	if err == nil {
		return nil
	}

	reason := reasonOf(err, last)
	// A step that must stop, and a server in maintenance mode, say nothing about
	// the commit. The operation runs again.
	if reason == "" || ctx.Err() != nil || errors.Is(err, maintenance.ErrInMaintenance) {
		return err
	}

	if failErr := f.cfg.Store.Fail(ctx, in.Snapshot, reason, fence); failErr != nil {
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
var errContentNeeded = fmt.Errorf("%w: the source filter of the namespace allows submodules or Git LFS files, or "+
	"fails on a denied one. This server cannot get them. Remove these fields from the source filter and start the "+
	"job again", source.ErrFetchFailed)

// store gets the pack, stores it and makes the snapshot ready.
func (f *Fetch) store(ctx context.Context, in source.FetchInput, s *source.Snapshot, fence namespace.Fence) error {
	if len(s.Request.Filter.Submodules) != 0 || len(s.Request.Filter.LargeFiles) != 0 || s.Request.Filter.FailOnDenied {
		return errContentNeeded
	}

	// Each attempt has a blob of its own, so a late worker never changes a pack
	// that a launcher reads.
	ref := Ref{
		NamespaceID: in.NamespaceID, Namespace: fence.Namespace, Snapshot: in.Snapshot, Blob: source.NewPackBlob(),
	}

	size, sum, err := f.transfer(ctx, in, s.Request, ref)
	if err == nil {
		err = f.cfg.Store.Complete(ctx, in.Snapshot, source.Pack{Blob: ref.Blob, SHA256: sum, Size: size}, fence)
	}

	if err == nil {
		return nil
	}

	return f.settle(ctx, in, ref, err)
}

// settle ends an attempt that got the error cause. An error of Complete can come
// after its commit: when the snapshot names the blob ref, the attempt succeeded
// and settle returns nil. Else it deletes the blob and returns cause. The sweep
// deletes a blob that stays.
func (f *Fetch) settle(ctx context.Context, in source.FetchInput, ref Ref, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	now, err := f.cfg.Store.Get(ctx, ref.Namespace, in.Snapshot)

	switch {
	case err == nil && now.Ready && now.Pack.Blob == ref.Blob:
		return nil
	case err != nil && !errors.Is(err, source.ErrNotFound):
		f.cfg.Logger.WarnContext(ctx, "cannot tell whether a snapshot uses a pack, so the pack stays for the sweep",
			slog.String("snapshot", in.Snapshot), slog.Any("error", err))

		return cause
	}

	if err = f.cfg.Blobs.Delete(ctx, ref); err != nil {
		f.cfg.Logger.WarnContext(ctx, "cannot delete the pack of a failed fetch, so it stays for the sweep",
			slog.String("snapshot", in.Snapshot), slog.Any("error", err))
	}

	return cause
}

// errStore reports a pack that the blob store did not take.
var errStore = errors.New("the server could not store the code")

// errStopped ends the write of a pack whose fetch failed.
var errStopped = errors.New("the fetch of the code ended")

// transfer writes the pack of r to the blob ref, while the Git host sends it.
func (f *Fetch) transfer(
	ctx context.Context, in source.FetchInput, r source.Request, ref Ref,
) (int64, string, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)

	go func() {
		err := f.cfg.Blobs.Put(ctx, ref, pr)
		if err != nil {
			err = fmt.Errorf("%w: %w", errStore, err)
		}

		// The Git host sends no more after this. A blob store that ended with no
		// error and did not read the whole pack fails the fetch too.
		done <- errors.Join(err, pr.CloseWithError(errors.Join(errStore, err)))
	}()

	size, sum, err := f.cfg.Getter(in).Fetch(ctx, r, pw)
	if err != nil {
		pw.CloseWithError(errStopped)
	} else {
		err = pw.Close()
	}

	putErr := <-done
	// An error of the store ends the fetch, so the store is the cause of both.
	if putErr != nil && (err == nil || errors.Is(err, errStore)) {
		return 0, "", putErr
	}

	if err != nil {
		return 0, "", fmt.Errorf("get the code: %w", err)
	}

	return size, sum, nil
}

// reasonOf returns the reason of a fetch that ends with err, and an empty text
// when the operation must run again. Only the errors that the port calls final
// give their text to the job: another error can name an address of the server, and
// the log has it.
func reasonOf(err error, last bool) string {
	switch {
	case errors.Is(err, source.ErrFetchFailed), errors.Is(err, source.ErrTooLarge),
		errors.Is(err, portsource.ErrInvalid):
		return visibleText(err.Error())
	case !last:
		return ""
	case errors.Is(err, errStore):
		return "the server could not store the code, after too many attempts"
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
