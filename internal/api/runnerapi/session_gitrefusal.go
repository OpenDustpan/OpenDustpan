package runnerapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// eventGitRequestRefused is the event of the entry of a git request of a step
// that the launcher refused for its repository.
const eventGitRequestRefused = "git-request-refused"

// gitRefusalKeyKind is the Kind of the limiter key of the refused git requests
// of one step.
const gitRefusalKeyKind = "runner:git-refusals"

// checkGitRefusals checks the refused git requests of a step end. Each entry
// has a known reason, a repository only for the reason git-other-repository,
// and a count from 1 to protocol.MaxGitRefusalCount. No two entries have the
// same reason and repository. A step end has at most protocol.MaxGitRefusals
// entries, so one step end writes at most that many audit entries.
//
// Defense in depth: the launcher builds these entries from its own reasons and
// checks the repository; this check stays so that a launcher of another
// release, or another client, cannot store other text or an unbounded list. It
// does not rely on the audit store or on the decoder.
func checkGitRefusals(refusals []protocol.GitRefusal) error {
	if len(refusals) > protocol.MaxGitRefusals {
		return fmt.Errorf("%w: a step end has at most %d git refusal entries", runner.ErrInvalid,
			protocol.MaxGitRefusals)
	}

	type key struct {
		reason     protocol.GitRefusedReason
		repository string
	}

	seen := make(map[key]bool, len(refusals))

	for _, g := range refusals {
		if !slices.Contains(protocol.GitRefusedReasons(), g.Reason) {
			return fmt.Errorf("%w: the git refusal reason is not valid", runner.ErrInvalid)
		}

		// The error never holds the repository: the text comes from a step.
		if g.Reason == protocol.GitRefusedRepository && !validGitRepository(g.Repository) {
			return fmt.Errorf("%w: the repository of a git refusal is not a repository path", runner.ErrInvalid)
		}

		if g.Reason != protocol.GitRefusedRepository && g.Repository != "" {
			return fmt.Errorf("%w: only the git refusal reason %s has a repository", runner.ErrInvalid,
				protocol.GitRefusedRepository)
		}

		k := key{reason: g.Reason, repository: strings.ToLower(g.Repository)}
		if seen[k] {
			return fmt.Errorf("%w: a git refusal is listed twice", runner.ErrInvalid)
		}

		seen[k] = true

		if g.Count < 1 || g.Count > protocol.MaxGitRefusalCount {
			return fmt.Errorf("%w: a git refusal count is 1 to %d", runner.ErrInvalid, protocol.MaxGitRefusalCount)
		}
	}

	return nil
}

// recordStepGitRefusals writes one audit entry with the outcome denied for each
// refused git request of a step end. The job, the namespace, the unit, the step
// and the connection come from the claim of the session. Only the reason, the
// repository and the count come from the launcher, after checkGitRefusals.
//
// The limiter lets one end of a step write its entries in each window, so a
// launcher that repeats the end does not fill the log. A failed append gives
// the write back and returns an error: the launcher sends the end again, and
// the retry writes each entry.
func (h *Handler) recordStepGitRefusals(
	r *http.Request, c *call, sp *sessionPhase, step string, refusals []protocol.GitRefusal,
) error {
	if len(refusals) == 0 {
		return nil
	}

	ctx := r.Context()

	key := denylimit.Key{
		Principal: c.session.ID, Action: source.ActionFetch, Kind: gitRefusalKeyKind, Scope: step,
	}

	decision := h.limiter.Allow(key)

	defer h.flushHandoffPending(ctx, r, decision.Flush)

	if !decision.Write {
		return nil
	}

	report := gitRefusalReport{step: step, refusals: refusals, suppressed: decision.Suppressed}

	if decision.Overflow {
		// The table of the limiter is full: its count stands for the refusals
		// of other keys, so it gets an entry of its own.
		if err := h.appendServerEntry(ctx, handoffOverflowEntry(h.now(), decision.Suppressed)); err != nil {
			h.limiter.Release(key, decision)

			return fmt.Errorf("%w: append the count of the limiter: %w", namespace.ErrUnavailable, err)
		}

		report.suppressed = 0
	}

	if err := h.appendGitRefusals(ctx, r, c, sp, &report); err != nil {
		h.limiter.Release(key, decision)

		return fmt.Errorf("%w: append the entries of the git refusals: %w", namespace.ErrUnavailable, err)
	}

	return nil
}

// gitRefusalReport is the refused git requests of one step end. suppressed is
// the number of earlier ends of the step whose entries the limiter held back
// or the audit store did not take.
type gitRefusalReport struct {
	step       string
	refusals   []protocol.GitRefusal
	suppressed int
}

// appendGitRefusals appends the entries of recordStepGitRefusals, with the
// fence of the claim.
func (h *Handler) appendGitRefusals(
	ctx context.Context, r *http.Request, c *call, sp *sessionPhase, report *gitRefusalReport,
) error {
	j, err := h.jobs.Get(ctx, sp.claim.Job)
	if err != nil {
		return fmt.Errorf("get job: %w", err)
	}

	rule := runner.AuditRule{Action: source.ActionFetch, Kind: audit.KindSecurity}

	for _, g := range report.refusals {
		e := h.entry(r, sp.claim.Fence.Namespace, c.session.ID, rule, h.now())
		e.Outcome = audit.OutcomeDenied
		e.Object = j.Spec.Unit.String()
		e.JobID = string(sp.claim.Job)
		e.Reason = string(g.Reason)
		e.Changes = []audit.Change{
			auditChange(changeEvent, eventGitRequestRefused),
			auditChange(changeStep, report.step),
			auditChange(changeReason, string(g.Reason)),
			auditChange("connection", logtext.Clean(j.Spec.Location.Connection)),
			auditChange("count", strconv.FormatInt(g.Count, 10)),
		}

		if g.Repository != "" {
			// Defense in depth: checkGitRefusals allows no control character;
			// this cleaning stays so that a new caller cannot put a line break
			// in the entry.
			e.Changes = append(e.Changes, auditChange("repository", logtext.Clean(g.Repository)))
		}

		if report.suppressed > 0 {
			e.Changes = append(e.Changes, auditChange("suppressed", strconv.Itoa(report.suppressed)))
		}

		if _, err = h.audit.Append(ctx, sp.claim.Fence, e); err != nil {
			return fmt.Errorf("append entry: %w", err)
		}
	}

	return nil
}
