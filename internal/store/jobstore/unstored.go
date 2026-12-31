//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobstore

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ job.UnstoredStates = (*Store)(nil)

// DurableClaimWindow is the stored claim of the durable operation of a job
// phase: its token, the end of its lease and whether it still runs.
type DurableClaimWindow struct {
	Token     int64
	ExpiresAt time.Time
	Running   bool
}

// UnstoredTx reads and writes the recovery file records of one transaction.
type UnstoredTx interface {
	// DurableClaimWindow returns the stored claim of the durable operation.
	// A missing operation gives false.
	DurableClaimWindow(ctx context.Context, operation string) (DurableClaimWindow, bool, error)
	// LauncherSessionForClaim reports whether the session is a launcher
	// session of the exact operation and claim token.
	LauncherSessionForClaim(ctx context.Context, sessionID, operation string, token int64) (bool, error)
	// GetJobUnstoredState returns the receipt of the namespace, job, attempt and
	// invocation, or false.
	GetJobUnstoredState(
		ctx context.Context, ns namespace.Name, jobID job.ID, attempt, invocation string,
	) (job.UnstoredReceipt, bool, error)
	// ListJobUnstoredStates returns the receipts of one job, newest first.
	ListJobUnstoredStates(ctx context.Context, ns namespace.Name, jobID job.ID) ([]job.UnstoredReceipt, error)
	// InsertJobUnstoredState stores r and reports whether it wrote the row. A
	// row that exists already is not changed.
	InsertJobUnstoredState(ctx context.Context, r job.UnstoredReceipt) (bool, error)
}

// lateResultWindow is the window of ADR 439 after a claim lease ends. The
// recovery file is accepted through it, before the finish and without
// takeover, and after a manual release.
const lateResultWindow = 15 * time.Minute

// PutUnstoredState implements job.UnstoredStates.
//
//nolint:cyclop,funlen,gocognit // The upload checks the claim, window, receipt and key in one transaction.
func (s *Store) PutUnstoredState(
	ctx context.Context, in job.UnstoredStateInput,
) (job.UnstoredReceipt, bool, error) {
	var out job.UnstoredReceipt
	var created bool
	pc := in.PC

	err := s.run.Write(ctx, pc.Fence, func(raw Tx) error {
		tx, ok := raw.(UnstoredTx)
		if !ok {
			return fmt.Errorf("%w: the job store keeps no recovery file records", job.ErrInvalid)
		}

		row, found, err := raw.Job(ctx, pc.Job)
		if err != nil {
			return err
		}
		if !found || row.Namespace != pc.Fence.Namespace {
			return job.ErrNotFound
		}
		j, err := jobOf(&row)
		if err != nil {
			return err
		}
		if j.Restored != nil {
			return job.ErrUnstoredClosed
		}
		if pc.Phase < 0 || pc.Phase >= len(j.Phases) {
			return fmt.Errorf("%w: phase %d", job.ErrInvalid, pc.Phase)
		}
		p := &j.Phases[pc.Phase]
		if p.Operation != string(pc.Claim.Operation) {
			return job.ErrUnstoredClosed
		}
		if !p.ReportedAt.IsZero() {
			return job.ErrUnstoredClosed
		}
		if !unstoredStepBegan(&j, pc.Phase, pc.Claim.Token, in.Step) {
			return fmt.Errorf("%w: step %q did not begin under the claim", job.ErrInvalid, in.Step)
		}

		sessionOK, err := tx.LauncherSessionForClaim(ctx, in.SessionID, string(pc.Claim.Operation), pc.Claim.Token)
		if err != nil {
			return fmt.Errorf("check launcher session: %w", err)
		}
		if !sessionOK {
			return fmt.Errorf("%w: the session is not the launcher session of the claim", job.ErrClaimLost)
		}

		claim, found, err := tx.DurableClaimWindow(ctx, string(pc.Claim.Operation))
		if err != nil {
			return fmt.Errorf("read the durable claim: %w", err)
		}
		if !found || claim.Token != pc.Claim.Token || claim.ExpiresAt.IsZero() {
			return job.ErrUnstoredClosed
		}
		now, err := raw.Now(ctx)
		if err != nil {
			return err
		}
		if now.After(claim.ExpiresAt.Add(lateResultWindow)) {
			return job.ErrUnstoredClosed
		}
		timing := job.UnstoredLate
		if claim.Running && claim.ExpiresAt.After(now) {
			timing = job.UnstoredTimely
		}

		attempt := job.UnstoredAttemptID(j.ID, pc.Phase, string(pc.Claim.Operation), pc.Claim.Token)
		invocation := job.UnstoredInvocationID(attempt, in.Step)

		existing, found, err := tx.GetJobUnstoredState(ctx, pc.Fence.Namespace, j.ID, attempt, invocation)
		if err != nil {
			return fmt.Errorf("read existing recovery file: %w", err)
		}
		if found {
			if !sameUnstored(existing, in) {
				return job.ErrUnstoredConflict
			}
			out = existing
			return nil
		}

		rec := job.UnstoredReceipt{
			NamespaceID: row.NamespaceID, Job: j.ID, Attempt: attempt, Invocation: invocation,
			WorkspaceID: j.Spec.Unit.UnitID(), SessionID: in.SessionID, Step: in.Step,
			ClaimID: string(pc.Claim.Operation) + "/" + strconv.FormatInt(pc.Claim.Token, 10),
			Timing:  timing, Result: in.Result, Reason: in.Reason, SHA256: in.SHA256, Size: cloneSize(in.Size),
			ReceivedAt: now, ExpiresAt: now.Add(job.UnstoredStateRetention),
		}
		if in.Result == job.UnstoredKept {
			if in.ItemKey.Ref().Item == "" || in.BlobKey == "" || in.StoredSize <= 0 || !job.ValidMD5(in.StoredMD5) {
				return fmt.Errorf("%w: an incomplete kept recovery file", job.ErrInvalid)
			}
			rec.ItemKey = in.ItemKey.Record().ID
			rec.BlobKey = in.BlobKey
			rec.StoredMD5 = in.StoredMD5
			rec.StoredSize = in.StoredSize
			rec.StoredAt = now
		}

		inserted, err := tx.InsertJobUnstoredState(ctx, rec)
		if err != nil {
			return fmt.Errorf("insert recovery file: %w", err)
		}
		if !inserted {
			existing, found, readErr := tx.GetJobUnstoredState(ctx, pc.Fence.Namespace, j.ID, attempt, invocation)
			if readErr != nil {
				return fmt.Errorf("read recovery file after insert conflict: %w", readErr)
			}
			if !found || !sameUnstored(existing, in) {
				return job.ErrUnstoredConflict
			}
			out = existing
			return nil
		}

		if in.Result == job.UnstoredKept {
			item := history.ItemRef{
				Unit: jobHistoryUnit(&j),
				Kind: secret.ItemKindUnstoredState,
				Item: in.ItemKey.Ref().Item,
			}
			key, keyErr := newItemKey(ctx, raw, pc.Fence, item, in.ItemKey)
			if keyErr != nil {
				return keyErr
			}
			if key != rec.ItemKey {
				return fmt.Errorf("%w: the stored item key is not the prepared one", job.ErrInvalid)
			}
		}

		out, created = rec, true

		return nil
	})
	if err != nil {
		return job.UnstoredReceipt{}, false, err
	}

	return out, created, nil
}

// sameUnstored reports whether the stored receipt accepts the input as an
// identical retry.
func sameUnstored(existing job.UnstoredReceipt, in job.UnstoredStateInput) bool {
	if existing.Result != in.Result || existing.Reason != in.Reason || existing.SHA256 != in.SHA256 {
		return false
	}
	if (existing.Size == nil) != (in.Size == nil) {
		return false
	}
	if existing.Size != nil && *existing.Size != *in.Size {
		return false
	}

	return true
}

// cloneSize returns a copy of size, or nil.
func cloneSize(size *int64) *int64 {
	if size == nil {
		return nil
	}
	v := *size

	return &v
}

// unstoredStepBegan reports whether step is a changing step of the phase
// that recorded a start under token.
func unstoredStepBegan(j *job.Job, phase int, token int64, step string) bool {
	if phase < 0 || phase >= len(j.Phases) {
		return false
	}
	p := &j.Phases[phase]

	changed := false
	for i := range j.Spec.Steps {
		s := &j.Spec.Steps[i]
		if s.Name == step && s.Phase == p.Kind && s.ChangesResources {
			changed = true

			break
		}
	}
	if !changed {
		return false
	}

	for i := range p.Steps {
		r := &p.Steps[i]
		if r.Name == step && r.Token == token && !r.StartedAt.IsZero() {
			return true
		}
	}

	return false
}

// UnstoredState implements job.UnstoredStates.
func (s *Store) UnstoredState(
	ctx context.Context, ns namespace.Name, id job.ID, attempt, invocation string,
) (job.UnstoredReceipt, error) {
	var out job.UnstoredReceipt

	err := s.run.Read(ctx, func(raw Tx) error {
		tx, ok := raw.(UnstoredTx)
		if !ok {
			return fmt.Errorf("%w: the job store keeps no recovery file records", job.ErrInvalid)
		}
		rec, found, err := tx.GetJobUnstoredState(ctx, ns, id, attempt, invocation)
		if err != nil {
			return err
		}
		if !found {
			return job.ErrUnstoredNone
		}
		out = rec

		return nil
	})

	return out, err
}

// JobUnstoredStates implements job.UnstoredStates.
func (s *Store) JobUnstoredStates(
	ctx context.Context, ns namespace.Name, id job.ID,
) ([]job.UnstoredReceipt, error) {
	var out []job.UnstoredReceipt

	err := s.run.Read(ctx, func(raw Tx) error {
		tx, ok := raw.(UnstoredTx)
		if !ok {
			return fmt.Errorf("%w: the job store keeps no recovery file records", job.ErrInvalid)
		}
		rows, err := tx.ListJobUnstoredStates(ctx, ns, id)
		if err != nil {
			return err
		}
		out = rows

		return nil
	})

	return out, err
}

// ListExpiredUnstoredStates implements job.UnstoredRetention over the runner.
func (s *Store) ListExpiredUnstoredStates(
	ctx context.Context, now time.Time, limit int,
) ([]job.UnstoredExpired, error) {
	retention, ok := s.run.(job.UnstoredRetention)
	if !ok {
		return nil, fmt.Errorf("%w: the job store keeps no recovery file retention", job.ErrInvalid)
	}

	return retention.ListExpiredUnstoredStates(ctx, now, limit)
}

// PurgeExpiredUnstoredState implements job.UnstoredRetention over the runner.
func (s *Store) PurgeExpiredUnstoredState(
	ctx context.Context, fence namespace.Fence, item job.UnstoredExpired,
) (job.UnstoredReceipt, error) {
	retention, ok := s.run.(job.UnstoredRetention)
	if !ok {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: the job store keeps no recovery file retention", job.ErrInvalid)
	}

	return retention.PurgeExpiredUnstoredState(ctx, fence, item)
}
