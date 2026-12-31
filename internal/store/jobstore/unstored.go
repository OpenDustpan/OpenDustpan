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

type unstoredPut struct {
	in         job.UnstoredStateInput
	pc         job.PhaseClaim
	raw        Tx
	tx         UnstoredTx
	row        Row
	j          job.Job
	now        time.Time
	timing     string
	attempt    string
	invocation string
}

// PutUnstoredState implements job.UnstoredStates.
func (s *Store) PutUnstoredState(
	ctx context.Context, in job.UnstoredStateInput,
) (job.UnstoredReceipt, bool, error) {
	var (
		out     job.UnstoredReceipt
		created bool
	)
	pc := in.PC
	err := s.run.Write(ctx, pc.Fence, func(raw Tx) error {
		tx, ok := raw.(UnstoredTx)
		if !ok {
			return fmt.Errorf("%w: the job store keeps no recovery file records", job.ErrInvalid)
		}
		p := new(unstoredPut)
		p.in, p.pc, p.raw, p.tx = in, pc, raw, tx
		if err := p.loadJob(ctx); err != nil {
			return err
		}
		if err := p.resolveTiming(ctx); err != nil {
			return err
		}
		existing, found, err := p.readExisting(ctx)
		if err != nil {
			return err
		}
		if found {
			out = existing

			return nil
		}
		out, created, err = p.insertNew(ctx)

		return err
	})
	if err != nil {
		return job.UnstoredReceipt{}, false, err
	}

	return out, created, nil
}

func (p *unstoredPut) loadJob(ctx context.Context) error {
	row, found, err := p.raw.Job(ctx, p.pc.Job)
	if err != nil {
		return err
	}
	if !found || row.Namespace != p.pc.Fence.Namespace {
		return job.ErrNotFound
	}
	j, err := jobOf(&row)
	if err != nil {
		return err
	}
	if err := checkUnstoredPhase(&j, p.pc, p.in.Step); err != nil {
		return err
	}
	p.row, p.j = row, j

	return nil
}

func checkUnstoredPhase(j *job.Job, pc job.PhaseClaim, step string) error {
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
	if !unstoredStepBegan(j, pc.Phase, pc.Claim.Token, step) {
		return fmt.Errorf("%w: step %q did not begin under the claim", job.ErrInvalid, step)
	}

	return nil
}

func (p *unstoredPut) resolveTiming(ctx context.Context) error {
	sessionOK, err := p.tx.LauncherSessionForClaim(ctx, p.in.SessionID, string(p.pc.Claim.Operation), p.pc.Claim.Token)
	if err != nil {
		return fmt.Errorf("check launcher session: %w", err)
	}
	if !sessionOK {
		return fmt.Errorf("%w: the session is not the launcher session of the claim", job.ErrClaimLost)
	}
	claim, found, err := p.tx.DurableClaimWindow(ctx, string(p.pc.Claim.Operation))
	if err != nil {
		return fmt.Errorf("read the durable claim: %w", err)
	}
	if !found || claim.Token != p.pc.Claim.Token || claim.ExpiresAt.IsZero() {
		return job.ErrUnstoredClosed
	}
	now, err := p.raw.Now(ctx)
	if err != nil {
		return err
	}
	if now.After(claim.ExpiresAt.Add(lateResultWindow)) {
		return job.ErrUnstoredClosed
	}
	p.timing = job.UnstoredLate
	if claim.Running && claim.ExpiresAt.After(now) {
		p.timing = job.UnstoredTimely
	}
	p.now = now
	p.attempt = job.UnstoredAttemptID(p.j.ID, p.pc.Phase, string(p.pc.Claim.Operation), p.pc.Claim.Token)
	p.invocation = job.UnstoredInvocationID(p.attempt, p.in.Step)

	return nil
}

func (p *unstoredPut) readExisting(ctx context.Context) (job.UnstoredReceipt, bool, error) {
	existing, found, err := p.tx.GetJobUnstoredState(ctx, p.pc.Fence.Namespace, p.j.ID, p.attempt, p.invocation)
	if err != nil {
		return job.UnstoredReceipt{}, false, fmt.Errorf("read existing recovery file: %w", err)
	}
	if !found {
		var none job.UnstoredReceipt

		return none, false, nil
	}
	if !sameUnstored(existing, p.in) {
		return existing, true, job.ErrUnstoredConflict
	}

	return existing, true, nil
}

func (p *unstoredPut) insertNew(ctx context.Context) (job.UnstoredReceipt, bool, error) {
	rec, err := p.newReceipt()
	if err != nil {
		return job.UnstoredReceipt{}, false, err
	}
	inserted, err := p.tx.InsertJobUnstoredState(ctx, rec)
	if err != nil {
		return job.UnstoredReceipt{}, false, fmt.Errorf("insert recovery file: %w", err)
	}
	if !inserted {
		existing, found, readErr := p.readExisting(ctx)
		if readErr != nil {
			return job.UnstoredReceipt{}, false, readErr
		}
		if !found {
			return job.UnstoredReceipt{}, false, job.ErrUnstoredConflict
		}

		return existing, false, nil
	}
	if err := p.registerKept(ctx, rec); err != nil {
		return job.UnstoredReceipt{}, false, err
	}

	return rec, true, nil
}

func (p *unstoredPut) newReceipt() (job.UnstoredReceipt, error) {
	rec := job.UnstoredReceipt{
		NamespaceID: p.row.NamespaceID, Job: p.j.ID, Attempt: p.attempt, Invocation: p.invocation,
		WorkspaceID: p.j.Spec.Unit.UnitID(), SessionID: p.in.SessionID, Step: p.in.Step,
		ClaimID: string(p.pc.Claim.Operation) + "/" + strconv.FormatInt(p.pc.Claim.Token, 10),
		Timing:  p.timing, Result: p.in.Result, Reason: p.in.Reason, SHA256: p.in.SHA256,
		Size: cloneSize(p.in.Size), ReceivedAt: p.now, ExpiresAt: p.now.Add(job.UnstoredStateRetention),
		ItemKey: "", BlobKey: "", StoredMD5: "", StoredSize: 0, StoredAt: time.Time{},
		Reconciled: time.Time{}, StoredVersionID: "", StoredBy: "",
	}
	if p.in.Result != job.UnstoredKept {
		return rec, nil
	}
	if p.in.ItemKey.Ref().Item == "" || p.in.BlobKey == "" || p.in.StoredSize <= 0 || !job.ValidMD5(p.in.StoredMD5) {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: an incomplete kept recovery file", job.ErrInvalid)
	}
	rec.ItemKey = p.in.ItemKey.Record().ID
	rec.BlobKey = p.in.BlobKey
	rec.StoredMD5 = p.in.StoredMD5
	rec.StoredSize = p.in.StoredSize
	rec.StoredAt = p.now

	return rec, nil
}

func (p *unstoredPut) registerKept(ctx context.Context, rec job.UnstoredReceipt) error {
	if p.in.Result != job.UnstoredKept {
		return nil
	}
	item := history.ItemRef{
		Unit: jobHistoryUnit(&p.j),
		Kind: secret.ItemKindUnstoredState,
		Item: p.in.ItemKey.Ref().Item,
	}
	key, err := newItemKey(ctx, p.raw, p.pc.Fence, item, p.in.ItemKey)
	if err != nil {
		return err
	}
	if key != rec.ItemKey {
		return fmt.Errorf("%w: the stored item key is not the prepared one", job.ErrInvalid)
	}

	return nil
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
