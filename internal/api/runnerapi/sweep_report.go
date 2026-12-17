package runnerapi

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sweepReport streams the report of a sweep under the claim of its session. The
// proof signed the value of the header Dustpan-Content-SHA256 as the hash of
// the body, and the reader compares it with the hash of what the store got. A
// body with another hash ends the upload with bad-proof, and the report store
// drops the staged report.
func (h *Handler) sweepReport(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	// The session store refuses a session whose claim is lost in
	// checkSession, before this handler. A phase error here is a race between
	// that check and this read. It reaches the server, so it writes an audit
	// entry under the namespace of the runner. A runner that the lookup does
	// not find, for example a runner removed after the session check, keeps the
	// installation scope, so that the refusal is audited all the same.
	sp, err := h.phaseOf(r, &c.session)
	if err != nil {
		obj := identity.ServerObject()
		if rn, rnErr := h.members.Runner(ctx, c.session.Runner); rnErr == nil {
			obj = identity.NamespaceObject(rn.Namespace)
		}

		h.recordSweepRefusal(r, c, obj, err)
		h.writeError(ctx, w, err)

		return
	}

	if err = h.storeSweepReport(r, c, &sp); err != nil {
		h.recordSweepRefusal(r, c, identity.NamespaceObject(sp.pool.Namespace), err)
		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// storeSweepReport checks the request and gives the body to the claimer.
func (h *Handler) storeSweepReport(r *http.Request, c *call, sp *sessionPhase) error {
	if !sp.sweep {
		return fmt.Errorf("%w: the report of a sweep belongs to a sweep", runner.ErrInvalid)
	}

	if h.sweeps == nil {
		return errSweepStoreOff
	}

	// Defense in depth: the report store counts the stream too; this check
	// stays so that a declared body above the bound is refused before the
	// handler reads a byte. An unknown declared size skips this check, and
	// the bounded reader below stops the stream instead.
	if r.ContentLength > unmanaged.MaxReportBytes {
		return fmt.Errorf(
			"%w: the report declares %d bytes, above %d",
			runner.ErrReportTooLarge,
			r.ContentLength,
			unmanaged.MaxReportBytes,
		)
	}

	// Defense in depth: checkSession refuses a header that is not a SHA-256
	// before the handler runs; this check stays so that a new caller of
	// sweepReport cannot store a report with no signed hash.
	if len(c.contentSHA256) != sha256.Size {
		return fmt.Errorf("%w: the %s header is not a SHA-256 in hex", runner.ErrInvalid, protocol.HeaderContentSHA256)
	}

	// Defense in depth: the report store counts the stream too; this bound
	// stays so that an unbounded body stops at the handler even when the
	// store reads without a bound.
	bounded := &sweepBoundReader{source: r.Body, limit: unmanaged.MaxReportBytes, seen: 0}
	body := &signedHashReader{
		source: bounded, digest: sha256.New(), signed: c.contentSHA256, failed: nil, checked: false, matched: false,
	}
	if err := h.sweeps.Report(r.Context(), sp.claim.Claim, sp.claim.Fence, body); err != nil {
		return fmt.Errorf("sweep report: %w", err)
	}

	// Defense in depth: the reader returns an error for a body with another
	// hash, and the report store must read the body to its end and return that
	// error before it ends the sweep. This check stays so that a store that
	// returns before the end of the body, or that drops the error of the read,
	// is detected and the runner gets a refusal. It only detects the mismatch:
	// it runs after the store returns, so it cannot undo an end of the sweep
	// that the store already wrote.
	if !body.checked || !body.matched || body.failed != nil {
		return fmt.Errorf(
			"%w: the report store did not compare the whole body with the signed hash", runner.ErrBadProof,
		)
	}

	return nil
}

// actionSweepReportRefused is the action of the audit entry of a refused sweep
// report.
const actionSweepReportRefused identity.Action = "runner.sweep.report.refused"

// actionSweepFinishRefused is the action of the audit entry of a refused
// finish of a sweep session. A sweep has no finish.
const actionSweepFinishRefused identity.Action = "runner.sweep.finish.refused"

// recordSweepRefusal writes the audit entry of a refused sweep report: a
// request that the server refuses, with a client status or a server status.
// The entry names the claim and the status, and never holds the bytes of the
// body. It lands in the scope of obj.
func (h *Handler) recordSweepRefusal(r *http.Request, c *call, obj identity.Object, err error) {
	h.recordSweepRequestRefusal(r, c, sweepRequest{action: actionSweepReportRefused, what: "sweep report"}, obj, err)
}

// recordSweepFinishRefusal writes the audit entry of a refused finish of a
// sweep session, with the same fields as the entry of a refused report.
func (h *Handler) recordSweepFinishRefusal(r *http.Request, c *call, obj identity.Object, err error) {
	h.recordSweepRequestRefusal(r, c, sweepRequest{action: actionSweepFinishRefused, what: "sweep finish"}, obj, err)
}

// sweepRequest names a request of a sweep session in its refusal entry: the
// action of the entry and the words that start its reason.
type sweepRequest struct {
	action identity.Action
	what   string
}

// recordSweepRequestRefusal writes the audit entry of a refused request of a
// sweep session under the action of req. The reason starts with the words of
// req, then names the code, the claim and the token.
func (h *Handler) recordSweepRequestRefusal(
	r *http.Request, c *call, req sweepRequest, obj identity.Object, err error,
) {
	_, body := classifyProtocol(err)

	p := identity.Principal{
		Subject: c.session.Runner, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
	reason := fmt.Sprintf("%s refused: code %s; claim %s token %d", req.what, catalogCodeOf(err, body),
		c.session.Operation, c.session.Token)

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: req.action, Object: obj, Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// actionSweepClaimReleased is the action of the audit entry of a sweep claim
// that the claimer took, refused and released.
const actionSweepClaimReleased identity.Action = "runner.sweep.claim.released"

// actionSweepClaimRefused is the action of the audit entry of a sweep claim
// that the server refused before it took a claim: a pool of another purpose, a
// fence of another namespace, a kind of another pool, or a refusal of the claim
// transaction.
const actionSweepClaimRefused identity.Action = "runner.sweep.claim.refused"

// recordSweepClaimFailure writes the audit entry of a sweep claim that the
// server refused. When err wraps runner.ErrSweepClaimRefused, the claimer took
// the claim, refused it and released it, and the entry says so. When err wraps
// runner.ErrSweepClaimDenied, the claimer refused the claim before any claim
// existed. The sentinels runner.ErrInvalid, runner.ErrNotFound and
// namespace.ErrFenced keep the record for a refusal that reaches the handler
// without the denial sentinel, as the defense in depth of the classification.
// An error that wraps durable.ErrNoWork and no sentinel of a refusal is an
// idle poll and writes no entry. Any other error is a failure of the server:
// the poll answers 500 and the function writes one entry with the reason
// server-failure. A refused claim keeps the poll answer 204: its error also
// wraps durable.ErrNoWork, and the caller returns no work after this record.
func (h *Handler) recordSweepClaimFailure(
	r *http.Request, rn *runner.Runner, pool *runner.Pool, err error,
) {
	if errors.Is(err, runner.ErrSweepClaimRefused) {
		h.recordSweepRelease(r, rn, pool)

		return
	}

	if errors.Is(err, runner.ErrSweepClaimDenied) ||
		errors.Is(err, runner.ErrInvalid) || errors.Is(err, runner.ErrNotFound) ||
		errors.Is(err, namespace.ErrFenced) {
		h.recordSweepClaimDenial(r, rn, pool, actionSweepClaimRefused,
			fmt.Sprintf("sweep claim refused: pool %s, its fence or its kind did not allow the claim", pool.ID))

		return
	}

	// An error that wraps only durable.ErrNoWork is an idle poll: no claim and
	// no refusal, so it writes no entry.
	if errors.Is(err, durable.ErrNoWork) {
		return
	}

	// An error that no sentinel matches is a failure of the server. The poll
	// answers 500, and the entry gives the reason server-failure.
	h.recordSweepClaimDenial(r, rn, pool, actionSweepClaimRefused, "server-failure")
}

// recordSweepClaimDenial writes the audit entry of a sweep claim of the runner
// rn on the pool, with the action and the reason.
func (h *Handler) recordSweepClaimDenial(
	r *http.Request, rn *runner.Runner, pool *runner.Pool, action identity.Action, reason string,
) {
	p := identity.Principal{
		Subject: rn.ID, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: action, Object: identity.NamespaceObject(pool.Namespace), Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// recordSweepRelease writes the audit entry of a sweep claim that the claimer
// released after it took the claim: the pool or the fence changed during the
// claim, or the state move failed. The operation stays queued.
func (h *Handler) recordSweepRelease(r *http.Request, rn *runner.Runner, pool *runner.Pool) {
	h.recordSweepClaimDenial(r, rn, pool, actionSweepClaimReleased, fmt.Sprintf(
		"sweep claim released: pool %s changed, its fence moved, or its state move failed during the claim", pool.ID,
	))
}

// sweepBoundReader stops the body of a sweep report above limit bytes: the
// read past the bound returns an error that wraps runner.ErrReportTooLarge,
// so the handler answers 413. A body within the bound passes through.
type sweepBoundReader struct {
	source io.Reader
	// limit is the most bytes that the reader gives.
	limit int64
	// seen is the bytes given so far.
	seen int64
}

// Read implements io.Reader. A body within the bound passes through,
// ending with the EOF of the source. The read past the bound returns an
// error that wraps runner.ErrReportTooLarge, before the byte past the bound
// reaches the caller.
func (b *sweepBoundReader) Read(p []byte) (int, error) {
	if b.seen >= b.limit {
		return b.probe()
	}

	if room := b.limit - b.seen; int64(len(p)) > room {
		p = p[:room]
	}

	n, err := b.source.Read(p)
	b.seen += int64(n)

	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		return n, io.EOF
	default:
		return n, fmt.Errorf("read the sweep report: %w", err)
	}
}

// probe reads past the bound: one more byte overflows, and the EOF of the
// source ends a body that is exactly at the bound. A read of no bytes with
// no error tries again, as a body read does.
func (b *sweepBoundReader) probe() (int, error) {
	var one [1]byte

	for {
		n, err := b.source.Read(one[:])
		b.seen += int64(n)

		switch {
		case n > 0:
			return 0, fmt.Errorf("%w: the sweep report is above %d bytes", runner.ErrReportTooLarge, b.limit)
		case err == nil:
			continue
		case errors.Is(err, io.EOF):
			return 0, io.EOF
		default:
			return 0, fmt.Errorf("read the sweep report: %w", err)
		}
	}
}

// signedHashReader hashes what the source gives and compares the digest with
// the signed hash at the end of the stream.
type signedHashReader struct {
	source io.Reader
	digest hash.Hash
	signed []byte
	failed error
	// checked is true after the reader compared the digest once.
	checked bool
	// matched is true when that comparison found the signed hash.
	matched bool
}

// Read implements io.Reader. The end of the stream returns ErrBadProof when the
// body does not have the signed hash.
func (s *signedHashReader) Read(p []byte) (int, error) {
	// The first end of the stream is the only result. A retry after a broken
	// stream or a hash mismatch gets the same error again, and a read after
	// a compared end gets EOF. The source is never read again, so a retry
	// can never reach a clean EOF that accepts the digest of a prefix.
	if s.failed != nil {
		return 0, s.failed
	}
	if s.checked {
		return 0, io.EOF
	}

	n, err := s.source.Read(p)
	if n > 0 {
		_, _ = s.digest.Write(p[:n])
	}

	switch {
	case err == nil:
		return n, nil
	case err != io.EOF:
		s.failed = fmt.Errorf("read the sweep report: %w", err)

		return n, s.failed
	default:
		s.checked = true
		hashErr := runner.CheckContentHash(s.signed, s.digest.Sum(nil))
		s.matched = hashErr == nil
		s.failed = hashErr

		return n, hashErr
	}
}
