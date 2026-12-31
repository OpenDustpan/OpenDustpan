//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ job.RecordStore = (*Store)(nil)

// claimed loads the job of pc in the transaction tx and checks the claim, as
// every write of an executor does: the job is running or canceling at the phase
// of pc with the operation of its claim, and the claim is the live claim of
// that operation on the clock of the database. The fence is checked by the
// runner before fn runs.
func claimed(ctx context.Context, tx Tx, pc job.PhaseClaim) (job.Job, error) {
	j, err := loadJob(ctx, tx, pc.Job, pc.Fence.Namespace)
	if err != nil {
		return job.Job{}, err
	}

	if !runsPhase(&j, pc) {
		return job.Job{}, job.LostClaim(&j)
	}

	if claimErr := tx.CheckClaim(ctx, pc.Claim); claimErr != nil {
		return job.Job{}, fmt.Errorf("claim of job %s: %w: %w", j.ID, job.ErrClaimLost, claimErr)
	}

	return j, nil
}

// save replaces the row of j, which was read at version prev, with the next
// version, at the time of the database and strictly after the stored update
// time of the row.
func save(ctx context.Context, tx Tx, j *job.Job) error {
	now, err := tx.Now(ctx)
	if err != nil {
		return err
	}

	prev := j.Version
	j.UpdatedAt = nextUpdateAt(now, j.UpdatedAt)
	j.Version = prev + 1

	return update(ctx, tx, j, prev)
}

// stepKey returns the key of the record of the step called name under the claim
// pc.
func stepKey(pc *job.PhaseClaim, name string) job.StepKey {
	return job.StepKey{Phase: pc.Phase, Token: pc.Claim.Token, Name: name, LateAt: time.Time{}}
}

// claimedLog is claimed for a write to the log of step, with the key of the write. For
// the proxy log it also takes the claim that ended the phase, for a short time on the
// clock of the database. Each other step needs the live claim.
func claimedLog(ctx context.Context, tx Tx, pc *job.PhaseClaim, step string) (job.Job, job.StepKey, error) {
	j, err := claimed(ctx, tx, *pc)
	if err == nil {
		return j, stepKey(pc, step), nil
	}

	if step != job.ProxyLogStep || !errors.Is(err, job.ErrClaimLost) {
		return job.Job{}, job.StepKey{}, err
	}

	// The load checks the namespace of the job against the fence.
	j, err = loadJob(ctx, tx, pc.Job, pc.Fence.Namespace)
	if err != nil {
		return job.Job{}, job.StepKey{}, err
	}

	now, err := tx.Now(ctx)
	if err != nil {
		return job.Job{}, job.StepKey{}, err
	}

	key, err := job.LateProxyKey(&j, pc, now)
	if err != nil {
		return job.Job{}, job.StepKey{}, err
	}

	return j, key, nil
}

// appendLate appends entry, the audit entry of a late write to a proxy log. It appends
// nothing for a write under the live claim, which has no entry.
func appendLate(ctx context.Context, tx Tx, entry *audit.Entry) error {
	if entry == nil {
		return nil
	}

	return tx.AppendAudit(ctx, []audit.Entry{*entry})
}

// MarkProxyLog implements job.RecordStore.
func (s *Store) MarkProxyLog(ctx context.Context, pc job.PhaseClaim, session string, m job.ProxyLogMark) error {
	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, key, err := claimedLog(ctx, tx, &pc, job.ProxyLogStep)
		if err != nil {
			return err
		}

		changed, err := job.MarkProxyLogRecord(&j, key, session, m)
		if err != nil || !changed {
			return err
		}

		none := proxyrecord.RecordCounts{Allowed: 0, Refused: 0}
		if auditErr := appendLate(ctx, tx, job.LateProxyEntry(&j, key, none, &m)); auditErr != nil {
			return auditErr
		}

		return save(ctx, tx, &j)
	})
}

// BeginStep implements job.RecordStore.
func (s *Store) BeginStep(ctx context.Context, pc job.PhaseClaim, name string) error {
	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, err := claimed(ctx, tx, pc)
		if err != nil {
			return err
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		changed, err := job.BeginStepRecord(&j, stepKey(&pc, name), now)
		if err != nil || !changed {
			return err
		}

		if err := beginHold(ctx, tx, begunStep{job: &j, pc: &pc, name: name, at: now}); err != nil {
			return err
		}

		return save(ctx, tx, &j)
	})
}

// BeginCommit implements job.RecordStore.
func (s *Store) BeginCommit(ctx context.Context, pc job.PhaseClaim, in job.DeliveryIntent) error {
	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, err := claimed(ctx, tx, pc)
		if err != nil {
			return err
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		changed, err := job.BeginCommitRecord(&j, stepKey(&pc, job.WriteBackStepCommit), in, now)
		if err != nil || !changed {
			return err
		}

		return save(ctx, tx, &j)
	})
}

// EndStep implements job.RecordStore.
func (s *Store) EndStep(
	ctx context.Context, pc job.PhaseClaim, name string, end job.StepEndRecord,
) error {
	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, err := claimed(ctx, tx, pc)
		if err != nil {
			return err
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		changed, err := job.EndStepRecord(&j, stepKey(&pc, name), end, now)
		if err != nil || !changed {
			return err
		}

		return save(ctx, tx, &j)
	})
}

// OpenProxyLog implements job.RecordStore.
func (s *Store) OpenProxyLog(ctx context.Context, pc job.PhaseClaim, o job.ProxyLogOpen) error {
	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, err := claimed(ctx, tx, pc)
		if err != nil {
			return err
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		changed, err := job.OpenProxyLogRecord(&j, &pc, o, now)
		if err != nil || !changed {
			return err
		}

		return save(ctx, tx, &j)
	})
}

// logTemplate returns the log version of l, or nil for a write that brings no new log.
func logTemplate(l *job.NewLog) *job.LogRef {
	if l == nil {
		return nil
	}

	return &l.Log
}

// ReserveLogChunk implements job.RecordStore.
func (s *Store) ReserveLogChunk(
	ctx context.Context, pc job.PhaseClaim, step string, c job.ChunkReserve, newLog *job.NewLog,
) (job.ChunkPlan, error) {
	var plan job.ChunkPlan

	err := s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, key, err := claimedLog(ctx, tx, &pc, step)
		if err != nil {
			return err
		}

		if lateErr := job.CheckLateRecords(&j, key, c.Newest); lateErr != nil {
			return lateErr
		}

		ns := pc.Fence.Namespace

		lookup := func(version string, seq int) (job.ChunkRow, bool, error) {
			return tx.Chunk(ctx, ns, version, seq)
		}

		// The caps of the log are checked here, against the job row of this
		// transaction, so a refused chunk keeps no row and no counter.
		// Defense in depth: the session handler refuses a chunk number at the
		// step chunk cap too; this check stays so that it does not rely on the
		// handler, and it is the only check of the byte and phase caps.
		plan, err = c.Caps.PlanChunk(&j, key, c, logTemplate(newLog), lookup)
		if err != nil {
			return err
		}

		if plan.CreateLog {
			if createErr := createLog(ctx, tx, &j, &logCreate{pc: &pc, key: key, log: newLog}); createErr != nil {
				return createErr
			}
		}

		if plan.Insert {
			return tx.InsertChunk(
				ctx,
				ns,
				plan.Version,
				c.Seq,
				job.ChunkRow{SHA256: c.SHA256, Size: c.Size, Confirmed: false, BlobKey: ""},
			)
		}

		return nil
	})
	if err != nil {
		return job.ChunkPlan{}, err
	}

	return plan, nil
}

// newItemKey stores the record of the prepared item key of the new item
// of the job j, in the transaction tx, and returns the ID of the stored record.
//
// Defense in depth: the service prepares the key for the same item, and the
// item key part of the transaction checks the namespace against the fence. This
// check stays so that a record never lands for another item, or for an item of
// another unit, than the row that commits with it.
func newItemKey(
	ctx context.Context, tx Tx, fence namespace.Fence, item history.ItemRef, key secret.PreparedItemKey,
) (secret.ItemKeyID, error) {
	want, err := item.KeyRef()
	if err != nil {
		return "", fmt.Errorf("%w: item key of %s %s: %w", job.ErrInvalid, item.Kind, item.Item, err)
	}

	if err = key.CheckItem(want); err != nil {
		return "", fmt.Errorf("%w: item key of %s %s: %w", job.ErrInvalid, item.Kind, item.Item, err)
	}

	stored, err := tx.ItemKeys(fence).CreateItemKey(ctx, key)
	if err != nil {
		return "", fmt.Errorf("create item key of %s %s: %w", item.Kind, item.Item, err)
	}

	return stored.ID, nil
}

// logCreate is the creation of a log version: the claim that runs the step,
// the step, and the new version.
type logCreate struct {
	pc  *job.PhaseClaim
	key job.StepKey
	log *job.NewLog
}

// createLog sets the new log version on the step record of j, stores its
// lookup row and saves j.
func createLog(ctx context.Context, tx Tx, j *job.Job, lc *logCreate) error {
	log := lc.log.Log

	key, err := newItemKey(ctx, tx, lc.pc.Fence, job.LogItem(jobHistoryUnit(j), log.ID), lc.log.Key)
	if err != nil {
		return err
	}

	log.ItemKey = key

	if createErr := job.CreateLogRecord(j, lc.key, &log); createErr != nil {
		return createErr
	}

	now, err := tx.Now(ctx)
	if err != nil {
		return err
	}

	row := LogRow{
		ID:        log.ID,
		Job:       j.ID,
		Phase:     lc.pc.Phase,
		Step:      lc.key.Name,
		Token:     lc.pc.Claim.Token,
		CreatedMs: now.UnixMilli(),
		ExpiresMs: log.ExpiresAt.UnixMilli(),
	}
	if insertErr := tx.InsertLog(ctx, lc.pc.Fence.Namespace, row); insertErr != nil {
		return insertErr
	}

	return save(ctx, tx, j)
}

// ConfirmLogChunk implements job.RecordStore.
func (s *Store) ConfirmLogChunk(ctx context.Context, pc job.PhaseClaim, c job.ChunkConfirm) (bool, error) {
	// A sealed chunk is never empty. A confirm with no stored bytes would leave
	// a counted chunk that a backup cannot copy.
	if c.Stored.Size <= 0 {
		return false, fmt.Errorf("%w: chunk %d of log %s has no stored size", job.ErrInvalid, c.Seq, c.Version)
	}

	// Defense in depth: the recorder makes the key from the same parts, and the
	// blob view checks the namespace. This check stays so that a row never
	// names a blob that is not an attempt of its own chunk.
	if _, err := job.ChunkBlobKey(pc.Job, c.Version, c.Seq, c.BlobKey); err != nil {
		return false, err
	}

	won := false

	err := s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		outcome, confirmErr := confirmChunk(ctx, tx, &pc, &c)
		won = outcome.won

		if confirmErr != nil || outcome.repeat {
			// A repeat of a confirm that committed with the same blob key
			// writes nothing and answers true at any age: the row names the
			// blob, so the caller must keep it.
			return confirmErr
		}

		// The attempt window is checked after every read and write of the
		// transaction, so a lock wait that holds the confirm past the deadline
		// is refused. The error rolls the transaction back: a late attempt
		// changes nothing.
		return checkChunkAttempt(ctx, tx, &c)
	})
	if err != nil {
		return false, err
	}

	return won, nil
}

// confirmChunk counts the chunk c in the job of pc and marks its row, with the
// blob key and the stored size and MD5, in the transaction tx. The first
// confirm of a row wins and returns true. A row that is confirmed already
// stays as it is, and the call returns true only when the row holds c.BlobKey:
// the same attempt confirmed twice. The outcome marks that repeat, which
// writes nothing.
func confirmChunk(ctx context.Context, tx Tx, pc *job.PhaseClaim, c *job.ChunkConfirm) (chunkOutcome, error) {
	j, key, err := claimedLog(ctx, tx, pc, c.Step)
	if err != nil {
		return chunkOutcome{won: false, repeat: false}, err
	}

	// Defense in depth: the reserve checks the times too. This check stays because the
	// phase can end between the two transactions.
	if lateErr := job.CheckLateRecords(&j, key, c.Newest); lateErr != nil {
		return chunkOutcome{won: false, repeat: false}, lateErr
	}

	row, ok, err := tx.Chunk(ctx, pc.Fence.Namespace, c.Version, c.Seq)
	if err != nil {
		return chunkOutcome{won: false, repeat: false}, err
	}

	if !ok {
		return chunkOutcome{
			won:    false,
			repeat: false,
		}, fmt.Errorf(
			"%w: chunk %d of log %s was not reserved",
			job.ErrInvalid,
			c.Seq,
			c.Version,
		)
	}

	changed, err := job.ConfirmChunkRecord(&j, key, c.Version, c.Seq, row)
	if err != nil {
		return chunkOutcome{won: false, repeat: false}, err
	}

	if row.Confirmed {
		same := row.BlobKey == c.BlobKey

		return chunkOutcome{won: same, repeat: same}, nil
	}

	confirmErr := tx.ConfirmChunk(
		ctx, pc.Fence.Namespace, c.Version, c.Seq, StoredChunk{Digest: c.Stored, BlobKey: c.BlobKey},
	)
	if confirmErr != nil {
		return chunkOutcome{won: false, repeat: false}, confirmErr
	}

	if changed {
		if countErr := job.CountProxyRecords(&j, key, c.Counts); countErr != nil {
			return chunkOutcome{won: false, repeat: false}, countErr
		}

		if auditErr := appendLate(ctx, tx, job.LateProxyEntry(&j, key, c.Counts, nil)); auditErr != nil {
			return chunkOutcome{won: false, repeat: false}, auditErr
		}

		if saveErr := save(ctx, tx, &j); saveErr != nil {
			return chunkOutcome{won: false, repeat: false}, saveErr
		}
	}

	return chunkOutcome{won: true, repeat: false}, nil
}

// gatePlan loads the job of pc and applies the rules of a plan write. For a
// plan that read a state version that is not the current one, the phase fails
// in the transaction tx, with the end of its operation, and the commit keeps
// that. gatePlan then returns the job and the stale error in stale, and the
// caller returns with no further write. The caller gives the stale error to its
// own caller after the commit.
func gatePlan(ctx context.Context, tx Tx, pc *job.PhaseClaim) (planGate, error) {
	j, err := claimed(ctx, tx, *pc)
	if err != nil {
		return planGate{}, err
	}

	current, err := tx.StateVersion(ctx, pc.Fence.Namespace, j.Spec.Unit.UnitID())
	if err != nil {
		return planGate{}, err
	}

	checkErr := job.CheckPutPlan(&j, pc.Phase, current)

	switch {
	case checkErr == nil:
		return planGate{j: j, stale: nil}, nil
	case !errors.Is(checkErr, job.ErrPlanStale):
		return planGate{}, checkErr
	}

	if failErr := failPhase(ctx, tx, &j, pc, checkErr); failErr != nil {
		return planGate{}, failErr
	}

	return planGate{j: j, stale: checkErr}, nil
}

// planGate is the result of gatePlan: the job, and the stale error when the
// plan read a state version that is not the current one.
type planGate struct {
	j     job.Job
	stale error
}

// isStale reports whether the plan read a state version that is not current.
func (g *planGate) isStale() bool { return g.stale != nil }

// ReservePlan implements job.RecordStore.
func (s *Store) ReservePlan(ctx context.Context, pc job.PhaseClaim, np *job.NewPlan) (job.PlanRef, error) {
	var (
		out   job.PlanRef
		stale error
	)

	err := s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		g, err := gatePlan(ctx, tx, &pc)
		if err != nil {
			return err
		}

		if g.isStale() {
			stale = g.stale

			return nil
		}

		j := g.j

		// A repeat of a reserve returns the plan that the first one recorded,
		// with no second item key. The check of the claim above ran again.
		repeat, found, err := reservedRepeat(ctx, tx, &j, &pc, np.Plan.ID)
		if err != nil {
			return err
		}

		if found {
			out = *repeat

			return nil
		}

		p := np.Plan

		key, err := newItemKey(ctx, tx, pc.Fence, job.PlanItem(jobHistoryUnit(&j), p.ID), np.Key)
		if err != nil {
			return err
		}

		p.ItemKey, p.Parts, p.StateVersion = key, nil, j.Phases[pc.Phase].StateVersion

		body, err := json.Marshal(encodeReservePlan(&p, pc))
		if err != nil {
			return fmt.Errorf("encode plan %s: %w", p.ID, err)
		}

		out = p

		return tx.InsertPlan(ctx, pc.Fence.Namespace, PlanRow{
			ID: p.ID, Job: j.ID, Body: string(body), CreatedMs: p.CreatedAt.UnixMilli(),
			// A reserve has no content. PutPlan sets the end of the period.
			ExpiresMs: 0,
		})
	})
	if err != nil {
		return job.PlanRef{}, err
	}

	if stale != nil {
		return job.PlanRef{}, fmt.Errorf("reserve plan: %w", stale)
	}

	return out, nil
}

// PutPlan implements job.RecordStore.
func (s *Store) PutPlan(ctx context.Context, pc job.PhaseClaim, p job.PlanRef) (job.PlanRef, error) {
	var (
		out   job.PlanRef
		stale error
	)

	err := s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		g, err := gatePlan(ctx, tx, &pc)
		if err != nil {
			return err
		}

		if g.isStale() {
			stale = g.stale

			return nil
		}

		j := g.j

		reserved, reserveErr := checkReserved(ctx, tx, &j, &pc, &p)
		if reserveErr != nil {
			return reserveErr
		}

		// Defense in depth: the recorder builds the parts and checks its
		// uploads, and the plan comes from the reserved row. This check
		// stays so that a caller of the store cannot record a plan that has
		// other parts, times or a retention than the reserve gave.
		if partsErr := job.CheckPlanParts(p.Parts); partsErr != nil {
			return partsErr
		}

		plan := *reserved
		plan.Parts, plan.StateVersion = p.Parts, j.Phases[pc.Phase].StateVersion
		j.Phases[pc.Phase].Plan = &plan

		body, err := json.Marshal(encodePlan(&plan))
		if err != nil {
			return fmt.Errorf("encode plan %s: %w", plan.ID, err)
		}

		row := PlanRow{
			ID: plan.ID, Job: j.ID, Body: string(body), CreatedMs: plan.CreatedAt.UnixMilli(),
			ExpiresMs: plan.ExpiresAt.UnixMilli(),
		}
		if updateErr := tx.UpdatePlan(ctx, pc.Fence.Namespace, row); updateErr != nil {
			return updateErr
		}

		out = plan

		return save(ctx, tx, &j)
	})
	if err != nil {
		return job.PlanRef{}, err
	}

	if stale != nil {
		return job.PlanRef{}, fmt.Errorf("put plan: %w", stale)
	}

	return out, nil
}

// reservedRepeat returns the reserved plan id when a reserve recorded it for
// the job j, and found true. It returns found false when no row has the ID. A
// row of another job, or a row that has parts, is job.ErrConflict: a reserve
// never takes over the plan of another job, and never reopens a plan that has
// its parts.
//
// Defense in depth: the recorder derives the ID from the claim, so a reserve
// of the plan of another job does not come from it. This check stays so that a
// caller of the store cannot reserve a plan row of another job.
func reservedRepeat(
	ctx context.Context, tx Tx, j *job.Job, pc *job.PhaseClaim, id string,
) (*job.PlanRef, bool, error) {
	row, ok, err := tx.Plan(ctx, pc.Fence.Namespace, id)
	if err != nil || !ok {
		return nil, false, err
	}

	if row.Job != j.ID {
		return nil, false, fmt.Errorf("%w: plan %s belongs to another job", job.ErrConflict, id)
	}

	var body planBody
	if err = json.Unmarshal([]byte(row.Body), &body); err != nil {
		return nil, false, fmt.Errorf("%w: plan %s: %w", ErrDamaged, id, err)
	}

	reserved := decodePlan(&body)

	switch {
	case reserved == nil:
		return nil, false, fmt.Errorf("%w: plan %s: no plan in the row", ErrDamaged, id)
	case len(reserved.Parts) > 0:
		return nil, false, fmt.Errorf("%w: plan %s has parts", job.ErrConflict, id)
	}

	return reserved, true, nil
}

// checkReserved checks that p is the plan that a reserve recorded for the job
// j under the phase and the claim of pc: the row exists, belongs to j, has no
// part, names the same item key, and its reserve names the phase, the
// operation and the token of pc. It returns the plan of the row.
func checkReserved(ctx context.Context, tx Tx, j *job.Job, pc *job.PhaseClaim, p *job.PlanRef) (*job.PlanRef, error) {
	row, ok, err := tx.Plan(ctx, pc.Fence.Namespace, p.ID)
	if err != nil {
		return nil, err
	}

	if !ok || row.Job != j.ID {
		return nil, fmt.Errorf("%w: plan %s was not reserved for job %s", job.ErrNotFound, p.ID, j.ID)
	}

	var body planBody
	if err = json.Unmarshal([]byte(row.Body), &body); err != nil {
		return nil, fmt.Errorf("%w: plan %s: %w", ErrDamaged, p.ID, err)
	}

	reserved := decodePlan(&body)

	switch {
	case reserved == nil:
		return nil, fmt.Errorf("%w: plan %s: no plan in the row", ErrDamaged, p.ID)
	case len(reserved.Parts) > 0:
		return nil, fmt.Errorf("%w: plan %s has parts", job.ErrConflict, p.ID)
	case reserved.ItemKey != p.ItemKey:
		return nil, fmt.Errorf("%w: plan %s has another item key than its reserve", job.ErrInvalid, p.ID)
	case body.ReservePhase != pc.Phase || body.ReserveOperation != string(pc.Claim.Operation) ||
		body.ReserveToken != pc.Claim.Token:
		// Defense in depth: the write checks the live claim of pc before this
		// read. This check stays so that a later claim of the same job cannot
		// fill the reserve that another claim made, and a row without the
		// binding fields is refused.
		return nil, fmt.Errorf("%w: plan %s was reserved by another phase or claim", job.ErrConflict, p.ID)
	}

	return reserved, nil
}

// failPhase fails the current phase of j and ends the operation of the claim
// of pc in the transaction tx, with the reason why.
func failPhase(ctx context.Context, tx Tx, j *job.Job, pc *job.PhaseClaim, why error) error {
	msg := why.Error()

	c := job.Change{
		Job: j.ID, Version: j.Version, Event: job.EventPhaseFailed, Wait: job.WaitNone, Reason: msg, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: &job.OperationEnd{
			Delay:    0,
			Claim:    pc.Claim,
			Kind:     job.EndFail,
			Reported: false, LeaseLost: false, Refusal: "", Avoid: nil,
			Failure: durable.Failure{Message: msg, Final: true, RetryAfter: 0},
		},
	}

	// The change holds no approval, so it needs no fresh step. alwaysFresh
	// fails closed all the same.
	req := applyRequest{change: &c, fence: pc.Fence, by: "", readFresh: alwaysFresh}
	if _, err := applyIn(ctx, tx, req); err != nil {
		return fmt.Errorf("fail the phase of a stale plan: %w", err)
	}

	return nil
}

// Delivered implements job.RecordStore.
func (s *Store) Delivered(ctx context.Context, pc job.PhaseClaim, d job.DeliveryResult, e audit.Entry) error {
	entries := []audit.Entry{e}

	if err := checkEntries(entries, pc.Fence); err != nil {
		return err
	}

	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, err := claimed(ctx, tx, pc)
		if err != nil {
			return err
		}

		changed, err := job.CheckDelivered(&j, pc.Phase, &d)
		if err != nil || !changed {
			return err
		}

		j.Delivery = &d

		if saveErr := save(ctx, tx, &j); saveErr != nil {
			return saveErr
		}

		return tx.AppendAudit(ctx, entries)
	})
}

// Plan implements job.RecordStore.
func (s *Store) Plan(ctx context.Context, ns namespace.Name, id string) (job.ArtifactRecord, error) {
	var out job.ArtifactRecord

	err := s.run.Read(ctx, func(tx Tx) error {
		row, ok, err := tx.Plan(ctx, ns, id)
		if err != nil {
			return err
		}

		if !ok {
			return job.ErrNotFound
		}

		j, err := loadJob(ctx, tx, row.Job, ns)
		if err != nil {
			return err
		}

		var body planBody
		if err = json.Unmarshal([]byte(row.Body), &body); err != nil {
			return fmt.Errorf("%w: plan %s: %w", ErrDamaged, id, err)
		}

		plan := decodePlan(&body)
		if plan == nil || len(plan.Parts) == 0 {
			// A plan with no part is a reserve: its parts are not stored yet.
			return job.ErrNotFound
		}

		out = job.ArtifactRecord{Job: j.ID, Unit: j.Spec.Unit, Step: "", Plan: plan, Log: nil, ChunkKeys: nil}

		return nil
	})
	if err != nil {
		return job.ArtifactRecord{}, err
	}

	return out, nil
}

// Log implements job.RecordStore.
func (s *Store) Log(ctx context.Context, ns namespace.Name, version string) (job.ArtifactRecord, error) {
	var out job.ArtifactRecord

	err := s.run.Read(ctx, func(tx Tx) error {
		row, ok, err := tx.Log(ctx, ns, version)
		if err != nil {
			return err
		}

		if !ok {
			return job.ErrNotFound
		}

		j, err := loadJob(ctx, tx, row.Job, ns)
		if err != nil {
			return err
		}

		log := logOfRow(&j, &row)
		if log == nil {
			return fmt.Errorf("%w: log %s is not in the step record of job %s", ErrDamaged, version, j.ID)
		}

		keys, keysErr := chunkKeysOf(ctx, tx, ns, version)
		if keysErr != nil {
			return keysErr
		}

		out = job.ArtifactRecord{Job: j.ID, Unit: j.Spec.Unit, Step: row.Step, Plan: nil, Log: log, ChunkKeys: keys}

		return nil
	})
	if err != nil {
		return job.ArtifactRecord{}, err
	}

	return out, nil
}

// chunkKeysOf returns the blob key of each confirmed chunk of the log version,
// by chunk number. It returns ErrDamaged for rows whose numbers are not 0, 1,
// 2 and so on.
func chunkKeysOf(ctx context.Context, tx Tx, ns namespace.Name, version string) ([]string, error) {
	rows, err := tx.ChunkKeys(ctx, ns, version)
	if err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(rows))

	for i, r := range rows {
		if r.Seq != i {
			return nil, fmt.Errorf("%w: log %s holds chunk %d where chunk %d is next", ErrDamaged, version, r.Seq, i)
		}

		keys = append(keys, r.BlobKey)
	}

	return keys, nil
}

// logOfRow returns the log version of row in the step record of j, or nil.
// It searches the current and the earlier versions of that one step record, so a
// version that a redaction moved to Earlier is still readable.
func logOfRow(j *job.Job, row *LogRow) *job.LogRef {
	if row.Phase < 0 || row.Phase >= len(j.Phases) {
		return nil
	}

	if row.Step == job.ProxyLogStep {
		return proxyLogOfRow(&j.Phases[row.Phase], row)
	}

	for i := range j.Phases[row.Phase].Steps {
		r := &j.Phases[row.Phase].Steps[i]
		if r.Name != row.Step || r.Token != row.Token {
			continue
		}

		// Only this step record may hold the version: a version of another step
		// is not the log of this row.
		if r.Log != nil && r.Log.ID == row.ID {
			return r.Log
		}

		for e := range r.Earlier {
			if r.Earlier[e].ID == row.ID {
				return &r.Earlier[e]
			}
		}
	}

	return nil
}

// proxyLogOfRow returns the log version of row in the proxy logs of p, or nil.
func proxyLogOfRow(p *job.Phase, row *LogRow) *job.LogRef {
	for i := range p.ProxyLogs {
		l := &p.ProxyLogs[i]
		if l.Token == row.Token && l.Log != nil && l.Log.ID == row.ID {
			return l.Log
		}
	}

	return nil
}

// ChunkRowCheck is a stored chunk row that CheckChunkRow checks: the chunk
// Seq of the log Log of the job Job.
type ChunkRowCheck struct {
	Job, Log  string
	Seq, Size int64
	SHA256    string
	// Confirmed is true when the chunk counts in its log. BlobKey is the key of
	// the blob of the attempt that won it.
	Confirmed bool
	BlobKey   string
}

// CheckChunkRow returns an error that wraps ErrDamaged unless a stored chunk
// row has the rules of a reserve: a number below job.MaxLogChunks, a size from
// 0 to job.MaxLogChunk and a SHA-256. A chunk that is confirmed has the blob
// key of an attempt of this chunk of this log (job.ChunkBlobKey), and a chunk
// that is not has none. A restore uses it on the rows of a staged backup.
func CheckChunkRow(r *ChunkRowCheck) error {
	if r.Seq < 0 || r.Seq >= job.MaxLogChunks || r.Size < 0 || r.Size > job.MaxLogChunk || !job.ValidHash(r.SHA256) {
		return fmt.Errorf("%w: chunk %d of log %s is not valid", ErrDamaged, r.Seq, r.Log)
	}

	if !r.Confirmed {
		if r.BlobKey != "" {
			return fmt.Errorf("%w: chunk %d of log %s is not confirmed and has a blob key", ErrDamaged, r.Seq, r.Log)
		}

		return nil
	}

	if _, err := job.ChunkBlobKey(job.ID(r.Job), r.Log, int(r.Seq), r.BlobKey); err != nil {
		return fmt.Errorf(
			"%w: chunk %d of log %s has a blob key that is not its own: %w",
			ErrDamaged,
			r.Seq,
			r.Log,
			err,
		)
	}

	return nil
}

// ParsePlan returns the plan that the JSON body of the row with the ID id
// holds. It returns an error that wraps ErrDamaged for a body that is not JSON
// and for a plan with another ID. It does not check the parts.
func ParsePlan(id, body string) (*job.PlanRef, error) {
	var b planBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return nil, fmt.Errorf("%w: plan %s: %w", ErrDamaged, id, err)
	}

	p := decodePlan(&b)
	if p == nil || p.ID != id {
		return nil, fmt.Errorf("%w: plan %s does not match its row", ErrDamaged, id)
	}

	return p, nil
}

// CheckPlanRow returns an error that wraps ErrDamaged unless body is the JSON
// of a plan with the ID id and valid parts, and expiresMs is the end of its
// retention period. With another value, the server would keep the plan after the
// end of the period, and nobody would see why. A restore uses it on the rows of
// a staged backup, so that a row that the server would not have written never
// goes live.
func CheckPlanRow(id, body string, expiresMs int64) error {
	p, err := ParsePlan(id, body)
	if err != nil {
		return err
	}

	// A reserved plan has no part yet. A filled plan has the parts that PutPlan
	// accepts, with the same rules: no kind twice and no part above the size
	// limit.
	if len(p.Parts) == 0 {
		return checkExpiryColumn("plan", id, expiresMs, 0)
	}

	if err := job.CheckPlanParts(p.Parts); err != nil {
		return fmt.Errorf("%w: plan %s has parts that are not valid: %w", ErrDamaged, id, err)
	}

	return checkExpiryColumn("plan", id, expiresMs, expiryColumn(p.ExpiresAt, p.RedactedAt))
}

// expiryColumn returns the end of the retention period that the lookup row of an
// item with content holds: 0 after the redaction.
func expiryColumn(expiresAt, redactedAt time.Time) int64 {
	if !redactedAt.IsZero() {
		return 0
	}

	return expiresAt.UnixMilli()
}

// checkExpiryColumn returns an error that wraps ErrDamaged when the lookup row of the
// item id does not hold the end that its record gives.
func checkExpiryColumn(what, id string, got, want int64) error {
	if got != want {
		return fmt.Errorf("%w: %s %s has the end of its retention period at %d and its row has %d",
			ErrDamaged, what, id, want, got)
	}

	return nil
}

// LogExpiries holds the end of the retention period of each log version that a job
// records, by the ID of the version. The value is the one that the lookup row holds.
type LogExpiries map[string]int64

// ParseLogExpiries reads the log versions of the job body body. It returns an error
// that wraps ErrDamaged for a body that does not decode.
func ParseLogExpiries(body string) (LogExpiries, error) {
	var b jobBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return nil, fmt.Errorf("%w: job body: %w", ErrDamaged, err)
	}

	out := LogExpiries{}

	for i := range b.Phases {
		for k := range b.Phases[i].ProxyLogs {
			if l := b.Phases[i].ProxyLogs[k].Log; l != nil {
				out[l.ID] = expiryColumn(l.ExpiresAt, l.RedactedAt)
			}
		}

		for k := range b.Phases[i].Steps {
			step := &b.Phases[i].Steps[k]
			if step.Log != nil {
				out[step.Log.ID] = expiryColumn(step.Log.ExpiresAt, step.Log.RedactedAt)
			}

			for e := range step.Earlier {
				out[step.Earlier[e].ID] = expiryColumn(step.Earlier[e].ExpiresAt, step.Earlier[e].RedactedAt)
			}
		}
	}

	return out, nil
}

// CheckRow returns an error that wraps ErrDamaged when the lookup row of the log version
// id holds another end than the job records. A version that the job does not record is a
// reserve that no redaction committed. The sweep cannot redact it, so any value passes.
func (l LogExpiries) CheckRow(id string, expiresMs int64) error {
	want, ok := l[id]
	if !ok {
		return nil
	}

	return checkExpiryColumn("log version", id, expiresMs, want)
}

// chunkOutcome is the answer of confirmChunk: won is the answer of the
// confirm, and repeat is true for a repeat of a confirm that the row holds
// with the same blob key.
type chunkOutcome struct {
	won    bool
	repeat bool
}

// checkChunkAttempt returns blob.ErrAttemptExpired when the attempt of c is
// outside its time window by the clock of the database.
func checkChunkAttempt(ctx context.Context, tx Tx, c *job.ChunkConfirm) error {
	now, err := tx.Now(ctx)
	if err != nil {
		return err
	}

	if attemptErr := blob.CheckAttempt(c.AttemptStartedAt, now); attemptErr != nil {
		return fmt.Errorf("confirm chunk %d of log %s: %w", c.Seq, c.Version, attemptErr)
	}

	return nil
}

var _ job.ArtifactKeyStore = (*Store)(nil)

// ArtifactNames implements job.ArtifactKeyStore. It reads the job first, so an
// unknown job and a job of another namespace are job.ErrNotFound, never an
// empty set.
func (s *Store) ArtifactNames(ctx context.Context, ns namespace.Name, id job.ID) (job.ArtifactNames, error) {
	var out job.ArtifactNames

	err := s.run.Read(ctx, func(tx Tx) error {
		if _, err := loadJob(ctx, tx, id, ns); err != nil {
			return err
		}

		plans, err := tx.JobPlanIDs(ctx, ns, id)
		if err != nil {
			return err
		}

		chunks, err := tx.JobChunkKeys(ctx, ns, id)
		if err != nil {
			return err
		}

		parts, err := storedPartKinds(ctx, tx, ns, plans)
		if err != nil {
			return err
		}

		out = job.ArtifactNames{Plans: plans, Parts: parts, ChunkKeys: chunks}

		return nil
	})
	if err != nil {
		return job.ArtifactNames{}, err
	}

	return out, nil
}

// SweepCursors keeps the place of the walk of the job artifact sweep. The
// Runner of each SQL adapter implements it; the store forwards to it.
type SweepCursors interface {
	ArtifactSweepCursor(ctx context.Context) (job.ID, error)
	SetArtifactSweepCursor(ctx context.Context, after job.ID) error
}

// errNoSweepCursors is the answer of a store whose Runner keeps no place of
// the walk. The sweep then fails closed: it stores no place.
var errNoSweepCursors = fmt.Errorf("%w: the store keeps no place of the walk of the artifact sweep",
	job.ErrUnsupported)

// ArtifactSweepCursor implements job.ArtifactKeyStore.
func (s *Store) ArtifactSweepCursor(ctx context.Context) (job.ID, error) {
	c, ok := s.run.(SweepCursors)
	if !ok {
		return "", errNoSweepCursors
	}

	after, err := c.ArtifactSweepCursor(ctx)
	if err != nil {
		return "", fmt.Errorf("read the place of the walk: %w", err)
	}

	return after, nil
}

// SetArtifactSweepCursor implements job.ArtifactKeyStore.
func (s *Store) SetArtifactSweepCursor(ctx context.Context, after job.ID) error {
	c, ok := s.run.(SweepCursors)
	if !ok {
		return errNoSweepCursors
	}

	if err := c.SetArtifactSweepCursor(ctx, after); err != nil {
		return fmt.Errorf("store the place of the walk: %w", err)
	}

	return nil
}

// storedPartKinds returns, for each plan of ids that has parts, the kinds of its
// parts. A reserved plan has no entry. A row that does not decode is
// ErrDamaged, so the sweep deletes nothing for a job whose plan it cannot read.
func storedPartKinds(ctx context.Context, tx Tx, ns namespace.Name, ids []string) (map[string][]job.OutputKind, error) {
	out := make(map[string][]job.OutputKind, len(ids))

	for _, id := range ids {
		row, ok, err := tx.Plan(ctx, ns, id)
		if err != nil {
			return nil, err
		}

		if !ok {
			continue
		}

		var body planBody
		if err = json.Unmarshal([]byte(row.Body), &body); err != nil {
			return nil, fmt.Errorf("%w: plan %s: %w", ErrDamaged, id, err)
		}

		plan := decodePlan(&body)
		if plan == nil {
			return nil, fmt.Errorf("%w: plan %s: no plan in the row", ErrDamaged, id)
		}

		for i := range plan.Parts {
			out[id] = append(out[id], plan.Parts[i].Kind)
		}
	}

	return out, nil
}
