//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package runnerapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// putUnstoredState receives the recovery file errored.tfstate of a changing
// step. The session proof signs the SHA-256 header and the bytes must match
// it. A live or ended launcher session of the same claim may send the file
// until the finish, takeover, restore fence or stored deadline.
func (h *Handler) putUnstoredState(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	if h.unstored == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: this server keeps no recovery file", runner.ErrNotFound))

		return
	}

	step, err := stepOf(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	sp, j, err := h.unstoredPhase(r, c)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, job.MaxUnstoredStateBytes+1))
	if err != nil {
		h.writeError(ctx, w, fmt.Errorf("%w: the recovery file is not readable", runner.ErrInvalid))

		return
	}
	if len(body) > job.MaxUnstoredStateBytes {
		h.writeError(ctx, w, fmt.Errorf("%w: the recovery file is at least %d bytes, the limit is %d bytes",
			job.ErrUnstoredTooLarge, len(body), job.MaxUnstoredStateBytes))

		return
	}

	// Defense in depth: the session proof signs the content hash header and
	// the store checks the same hash again. This check stays so that a new
	// caller of the route cannot skip the comparison of the received bytes.
	sum := sha256.Sum256(body)
	if hashErr := runner.CheckContentHash(c.contentSHA256, sum[:]); hashErr != nil {
		h.writeError(ctx, w, fmt.Errorf("%w: recovery file: %w", runner.ErrBadProof, hashErr))

		return
	}

	if _, err = h.unstored.PutKept(ctx, sp.claim, j.Spec.Unit, c.session.ID, step, body, c.contentSHA256); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// unstoredPhase returns the claim and job of the recovery file upload. A
// live session gives its running claim. An ended launcher session gives the
// job and phase of its claim when no other runner took the phase and no
// restore ended the job; the store checks the window under its transaction.
//
//nolint:cyclop,funlen,gocognit // The phase lookup handles the live and ended launcher sessions.
//nolint:cyclop,gocognit // The phase lookup handles the live and ended launcher sessions.
func (h *Handler) unstoredPhase(r *http.Request, c *call) (sessionPhase, job.Job, error) {
	var none sessionPhase

	if h.jobs == nil {
		return none, job.Job{}, fmt.Errorf("%w: this server reads no jobs", runner.ErrNotFound)
	}

	if c.late == nil {
		sp, err := h.phaseOf(r, &c.session)
		if err != nil {
			return none, job.Job{}, err
		}
		if sp.sweep {
			return none, job.Job{}, fmt.Errorf("%w: a sweep has no recovery file", runner.ErrInvalid)
		}
		j, err := h.jobs.Get(r.Context(), sp.claim.Job)
		if err != nil {
			return none, job.Job{}, err
		}

		return sp, j, nil
	}

	if c.late.Job == "" {
		return none, job.Job{}, fmt.Errorf("%w: the claim of the session has no job", runner.ErrClaimLost)
	}
	ctx := r.Context()
	if restored := h.afterRestore(ctx, c.late.Job); restored != nil {
		return none, job.Job{}, restored
	}

	j, err := h.jobs.Get(ctx, job.ID(c.late.Job))
	if err != nil {
		return none, job.Job{}, err
	}
	phase := -1
	for i := range j.Phases {
		if j.Phases[i].Operation == c.session.Operation {
			phase = i

			break
		}
	}
	if phase < 0 {
		return none, job.Job{}, fmt.Errorf("%w: the job is not at the phase of the session", runner.ErrClaimLost)
	}
	rn, err := h.members.Runner(ctx, c.session.Runner)
	if err != nil {
		return none, job.Job{}, err
	}
	pool, err := h.pools.Pool(ctx, rn.Pool)
	if err != nil {
		return none, job.Job{}, err
	}
	fence, err := h.fenceOf(r, rn.Namespace)
	if err != nil {
		return none, job.Job{}, err
	}

	return sessionPhase{
		claim: job.PhaseClaim{
			Job: j.ID, Phase: phase, Fence: fence,
			Claim: durable.Claim{
				Operation: durable.ID(c.session.Operation), Owner: c.session.Runner, Token: c.session.Token,
				ExpiresAt: time.Time{},
			},
		},
		op: durable.Operation{
			ID:    durable.ID(c.session.Operation),
			State: durable.StateRunning,
		},
		pool:  pool,
		sweep: false,
	}, j, nil
}

// finishUnstoredState verifies or records the recovery file fact of a finish.
// A kept file must be in the server for this attempt and step; a lost file is
// recorded as the loss of this attempt and never replaces a kept file.
func (h *Handler) finishUnstoredState(
	ctx context.Context, c *call, sp *sessionPhase, report *job.UnstoredState,
) error {
	if report == nil {
		return nil
	}
	if h.unstored == nil {
		return fmt.Errorf("%w: this server keeps no recovery file", job.ErrInvalid)
	}
	switch report.Result {
	case job.UnstoredKept:
		if err := h.unstored.CheckFinishKept(ctx, sp.claim, report.Step, *report); err != nil {
			if errors.Is(err, job.ErrUnstoredNone) {
				return fmt.Errorf("%w: kept recovery file: %w", job.ErrInvalid, err)
			}

			return err
		}
	case job.UnstoredLost:
		if _, err := h.unstored.PutLost(ctx, sp.claim, c.session.ID, report.Step, *report); err != nil {
			if errors.Is(err, job.ErrUnstoredConflict) {
				// The finish names the kept file as the server's receipt; a
				// lost report for the same step is not a valid finish.
				return fmt.Errorf("%w: lost recovery file: a kept file exists for the step", job.ErrInvalid)
			}

			return err
		}
	default:
		return fmt.Errorf("%w: recovery file result %q", job.ErrInvalid, report.Result)
	}

	return nil
}
