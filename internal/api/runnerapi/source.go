package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/secret"
)

// SourceReader reads the code of the runner jobs. sourcesvc.Reader implements it.
type SourceReader interface {
	// OfJob returns the snapshot of the job id in the namespace ns, or
	// source.ErrNotFound.
	OfJob(ctx context.Context, ns namespace.Name, id string) (source.Snapshot, error)
	// Open returns the pack of the ready snapshot s, or blob.ErrNotFound. The caller
	// closes it.
	Open(ctx context.Context, s *source.Snapshot) (io.ReadCloser, error)
}

// errSourceNotReady reports a job whose code the server still gets.
var errSourceNotReady = errors.New("the server still gets the code of this job")

// The causes of a job without code that the log names.
var (
	errNoSnapshots   = errors.New("this server has no source snapshots")
	errOtherSnapshot = errors.New("the snapshot of the job has another commit or namespace")
)

// sourceFailedError reports a job whose code never comes.
type sourceFailedError struct {
	// reason is a fixed text, or the reason of the snapshot, which has no address and no
	// secret.
	reason string
	cause  error
}

// Error implements error.
func (e *sourceFailedError) Error() string { return e.reason }

// Unwrap returns the cause, for the log.
func (e *sourceFailedError) Unwrap() error { return e.cause }

// sourceGone returns the refusal of a job whose code is not on the server, for example
// after a restore of a backup: a backup has no code.
func sourceGone(cause error) error {
	return &sourceFailedError{reason: "the source of this job is not on the server; start the job again", cause: cause}
}

// assignedSource returns the source of the assignment of j, or nil for a job that names
// no commit. It names the commit also when the pack is not ready, or never comes. So the
// launcher never reads such a job as one without code: it asks the source path, which
// gives the reason.
func (h *Handler) assignedSource(ctx context.Context, ns namespace.Name, j *job.Job) (*protocol.Source, error) {
	at := j.Spec.Location
	if at.Revision == "" {
		return nil, nil //nolint:nilnil // The job has no code.
	}

	out := &protocol.Source{
		Commit: at.Revision, ObjectFormat: formatOf(at.Revision), PackSHA256: "", PackSize: 0,
		Directory: at.Directory, Submodules: nil, LargeFiles: nil,
	}

	s, err := h.jobSnapshot(ctx, ns, j)
	if _, failed := errors.AsType[*sourceFailedError](err); failed || errors.Is(err, errSourceNotReady) {
		return out, nil
	}

	if err != nil {
		return nil, err
	}

	out.PackSHA256, out.PackSize = s.Pack.SHA256, s.Pack.Size

	return out, nil
}

// formatOf returns the object format of the repository with the commit.
func formatOf(commit string) string {
	if source.ValidCommit(source.FormatSHA256, commit) {
		return string(source.FormatSHA256)
	}

	return string(source.FormatSHA1)
}

// jobSnapshot returns the ready snapshot of j. It returns errSourceNotReady while the
// server gets the code, and a sourceFailedError when the code never comes. The job of the
// claim names the snapshot, and no value of the request does.
func (h *Handler) jobSnapshot(ctx context.Context, ns namespace.Name, j *job.Job) (source.Snapshot, error) {
	var none source.Snapshot

	if h.sources == nil {
		return none, sourceGone(errNoSnapshots)
	}

	s, err := h.sources.OfJob(ctx, ns, string(j.ID))
	if errors.Is(err, source.ErrNotFound) {
		return none, sourceGone(err)
	}

	if err != nil {
		return none, fmt.Errorf("source of the job: %w", err)
	}

	switch {
	case s.Request.Commit != j.Spec.Location.Revision || s.Request.Namespace != ns:
		// Defense in depth: the start of the job links it to the snapshot of its commit,
		// and the store looks in the namespace of the claim only. This check stays so that
		// a wrong link never gives a step other code than the job names.
		return none, sourceGone(errOtherSnapshot)
	case s.Failed != "":
		return none, &sourceFailedError{reason: s.Failed, cause: nil}
	case !s.Ready:
		return none, errSourceNotReady
	default:
		return s, nil
	}
}

// getSource streams the git pack of the code of the job of the session. The headers have
// the commit, the size and the hash of the record, so the launcher checks what it got.
func (h *Handler) getSource(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	s, err := h.sourceOf(r, c)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	rc, err := h.sources.Open(ctx, &s)
	if errors.Is(err, blob.ErrNotFound) || errors.Is(err, secret.ErrShredded) {
		err = sourceGone(err)
	}

	if err != nil {
		h.writeError(ctx, w, fmt.Errorf("open the source: %w", err))

		return
	}

	defer func() {
		if closeErr := rc.Close(); closeErr != nil {
			h.logger.WarnContext(ctx, "close source failed", slog.String("error", closeErr.Error()))
		}
	}()

	// A launcher that reads nothing must not hold the stream and its blob for ever. The
	// launcher itself waits no longer than this for its source.
	conn := http.NewResponseController(w)
	if err = conn.SetWriteDeadline(time.Now().Add(runner.SourceWait)); err != nil {
		h.writeError(ctx, w, fmt.Errorf("limit the time of the source: %w", err))

		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(s.Pack.Size, 10))
	w.Header().Set(protocol.HeaderCommit, s.Request.Commit)
	w.Header().Set(protocol.HeaderPackSHA256, s.Pack.SHA256)

	if _, err = io.Copy(w, rc); err != nil {
		// The status went out with the first bytes. The answer is shorter than its
		// Content-Length, so the connection closes and the launcher fails.
		h.logger.WarnContext(ctx, "stream source failed", slog.String("session", c.session.ID),
			slog.String("operation", c.session.Operation), slog.String("error", err.Error()))

		return
	}

	// The next request of this connection has its own time.
	if err = conn.SetWriteDeadline(time.Time{}); err != nil {
		h.logger.WarnContext(ctx, "end the time limit of the source failed", slog.String("error", err.Error()))
	}
}

// sourceOf returns the ready snapshot of the job of the session of c.
func (h *Handler) sourceOf(r *http.Request, c *call) (source.Snapshot, error) {
	var none source.Snapshot

	if h.jobs == nil {
		return none, fmt.Errorf("%w: this server runs no job phases", runner.ErrNotFound)
	}

	sp, err := h.phaseOf(r, &c.session)
	if err != nil {
		return none, err
	}

	// Defense in depth: a sweep has no job, so the read of the job below finds none. This
	// check stays so that another job reader cannot give a sweep the code of a job.
	if sp.sweep {
		return none, fmt.Errorf("%w: a sweep has no source", runner.ErrNotFound)
	}

	j, err := h.jobs.Get(r.Context(), sp.claim.Job)
	if err != nil {
		return none, fmt.Errorf("get job: %w", err)
	}

	if j.Spec.Location.Revision == "" {
		return none, fmt.Errorf("%w: the job names no commit", runner.ErrNotFound)
	}

	return h.jobSnapshot(r.Context(), sp.claim.Fence.Namespace, &j)
}

// classifySource maps the refusals of the source path, and passes any other error to
// classifyProxy.
func classifySource(
	err error, mk func(status int, code string, sentinels ...error) (int, protocol.Error),
) (int, protocol.Error) {
	if errors.Is(err, errSourceNotReady) {
		return mk(http.StatusConflict, protocol.ErrorSourceNotReady, errSourceNotReady)
	}

	if failed, ok := errors.AsType[*sourceFailedError](err); ok {
		return http.StatusConflict, protocol.Error{
			Code: protocol.ErrorSourceFailed, Message: failed.reason, Supported: "",
		}
	}

	return classifyProxy(err, mk)
}
