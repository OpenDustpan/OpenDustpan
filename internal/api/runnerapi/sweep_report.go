package runnerapi

import (
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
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

	sp, err := h.phaseOf(r, &c.session)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.storeSweepReport(r, c, &sp); err != nil {
		h.recordSweepRefusal(r, c, &sp, err)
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
		return fmt.Errorf("%w: this server claims no sweeps", runner.ErrNotFound)
	}

	// Defense in depth: checkSession refuses a header that is not a SHA-256
	// before the handler runs; this check stays so that a new caller of
	// sweepReport cannot store a report with no signed hash.
	if len(c.contentSHA256) != sha256.Size {
		return fmt.Errorf("%w: the %s header is not a SHA-256 in hex", runner.ErrInvalid, protocol.HeaderContentSHA256)
	}

	body := &signedHashReader{source: r.Body, digest: sha256.New(), signed: c.contentSHA256, checked: false}
	if err := h.sweeps.Report(r.Context(), sp.claim.Claim, sp.claim.Fence, body); err != nil {
		return fmt.Errorf("sweep report: %w", err)
	}

	// Defense in depth: the report store must read the body to its end, where
	// the reader compares the hash. This check stays so that a store that
	// returns before the end of the body cannot accept a body that was never
	// compared with the signed hash.
	if !body.checked {
		return fmt.Errorf("%w: the report store ended before the end of the body", runner.ErrBadProof)
	}

	return nil
}

// actionSweepReportRefused is the action of the audit entry of a refused sweep
// report.
const actionSweepReportRefused identity.Action = "runner.sweep.report.refused"

// recordSweepRefusal writes the audit entry of a refused sweep report: a
// request that the server refuses with a client status. An error of the server
// writes no entry. The entry names the claim and the status, and never holds
// the bytes of the body.
func (h *Handler) recordSweepRefusal(r *http.Request, c *call, sp *sessionPhase, err error) {
	status, body := classifyProtocol(err)
	if status >= http.StatusInternalServerError {
		return
	}

	p := identity.Principal{
		Subject: c.session.Runner, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
	reason := fmt.Sprintf("sweep report refused: code %s; claim %s token %d", body.Code, c.session.Operation,
		c.session.Token)

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: actionSweepReportRefused, Object: identity.NamespaceObject(sp.pool.Namespace), Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// signedHashReader hashes what the source gives and compares the digest with
// the signed hash at the end of the stream.
type signedHashReader struct {
	source io.Reader
	digest hash.Hash
	signed []byte
	// checked is true after the reader compared the digest once.
	checked bool
}

// Read implements io.Reader. The end of the stream returns ErrBadProof when the
// body does not have the signed hash.
func (s *signedHashReader) Read(p []byte) (int, error) {
	n, err := s.source.Read(p)
	if n > 0 {
		_, _ = s.digest.Write(p[:n])
	}

	switch {
	case err == nil:
		return n, nil
	case err != io.EOF:
		return n, fmt.Errorf("read the sweep report: %w", err)
	case s.checked:
		return n, io.EOF
	default:
		s.checked = true

		return n, runner.CheckContentHash(s.signed, s.digest.Sum(nil))
	}
}
