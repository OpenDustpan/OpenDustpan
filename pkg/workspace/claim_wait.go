package workspace

import (
	"context"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrInvalidWait refuses inconsistent intent without identifying either side.
var ErrInvalidWait = fmt.Errorf("%w: invalid-wait", ErrClaimInvalid)

// ClaimWait records a refused registration in workspace order. Neither this
// evidence nor its principal grants authority to act on a job.
type ClaimWait struct {
	NamespaceID                      namespace.ID
	WorkspaceID                      ID
	Seq                              int64
	JobID, ClaimID, PlanID, HolderID string
	Principal, Trigger               string
	StrictCase, HolderCase           StrictCase
	// SuccessorID stays empty until the transfer protocol is implemented.
	SuccessorID string
}

func waitFor(w *Workspace, c, holder *Claim, seq int64) ClaimWait {
	return ClaimWait{
		NamespaceID: w.NamespaceID,
		WorkspaceID: w.ID,
		Seq:         seq,
		JobID:       c.JobID,
		ClaimID:     c.ID,
		PlanID:      c.PlanID,
		HolderID:    c.BlockerID,
		Principal:   c.Principal,
		Trigger:     c.Trigger,
		StrictCase:  c.StrictCase,
		HolderCase:  holder.StrictCase,
		SuccessorID: "",
	}
}

// ValidateClaimWaits verifies the entire FIFO before exposing even its head.
// A holder may have ended since registration. Only the original transaction
// can append a wait and then only against a live holder.
func ValidateClaimWaits(ctx context.Context, tx ClaimTx, waits []ClaimWait) error {
	return checkWaitQueue(ctx, tx, waits, "")
}

func checkWaitQueue(ctx context.Context, tx ClaimTx, waits []ClaimWait, pending string) error {
	if len(waits) == 0 {
		return nil
	}
	w, err := tx.Workspace(ctx)
	if err != nil {
		return fmt.Errorf("read wait workspace: %w", err)
	}
	claims, err := tx.Claims(ctx)
	if err != nil {
		return fmt.Errorf("read wait claims: %w", err)
	}
	byID := make(map[string]*Claim, len(claims))
	for i := range claims {
		c := &claims[i]
		if byID[c.ID] != nil {
			return ErrInvalidWait
		}
		byID[c.ID] = c
	}
	return checkWaitRows(&w, byID, waits, pending)
}

func checkWaitRows(w *Workspace, byID map[string]*Claim, waits []ClaimWait, pending string) error {
	jobs := make(map[string]bool, len(waits))
	for i := range waits {
		row := &waits[i]
		c, h := byID[row.ClaimID], byID[row.HolderID]
		if c == nil || h == nil || jobs[row.JobID] || !validWaitPair(w, c, h) {
			return ErrInvalidWait
		}
		if pending != "" && row.ClaimID == pending && h.State != ClaimAccepted {
			return ErrInvalidWait
		}
		if *row != waitFor(w, c, h, int64(i)+1) {
			return ErrInvalidWait
		}
		jobs[row.JobID] = true
	}
	return nil
}

func validWaitPair(w *Workspace, c, h *Claim) bool {
	if w.NamespaceID == "" || c.WorkspaceID != w.ID || h.WorkspaceID != w.ID ||
		c.JobID == h.JobID {
		return false
	}
	if c.State != ClaimRefused || ValidateNewClaim(*c) != nil || !validWaitHolder(h) {
		return false
	}
	cause := strictConflict(h, c.StrictCase)
	if cause == StrictNone {
		return false
	}
	shared := firstShared(h.Addresses, c.Addresses)
	if shared != "" {
		cause = StrictNone
	}
	return c.OverlapAddress == shared && c.RefusalCase == cause
}

func validWaitHolder(h *Claim) bool {
	original := *h
	if original.State == ClaimEnded && !original.EndedAt.IsZero() {
		original.State, original.EndedAt = ClaimAccepted, time.Time{}
	}
	original.RenewedAt = time.Time{}
	return original.State == ClaimAccepted && ValidateNewClaim(original) == nil
}

// CheckWaitAppend permits an identical replay or a new position for the
// refusal inserted in this transaction. Never backfill an older refusal.
func CheckWaitAppend(ctx context.Context, tx ClaimTx, row ClaimWait, pending string) (bool, error) {
	waits, err := tx.Waits(ctx)
	if err != nil {
		return false, fmt.Errorf("read queue: %w", err)
	}
	if slices.Contains(waits, row) {
		return false, nil
	}
	if pending == "" || pending != row.ClaimID {
		return false, ErrInvalidWait
	}
	if err := checkWaitQueue(ctx, tx, append(waits, row), pending); err != nil {
		return false, err
	}
	return true, nil
}

func (t *memoryClaimTx) Waits(ctx context.Context) ([]ClaimWait, error) {
	if err := ValidateClaimWaits(ctx, t, t.waits); err != nil {
		return nil, err
	}
	return slices.Clone(t.waits), nil
}

func (t *memoryClaimTx) InsertWait(ctx context.Context, row ClaimWait) error {
	var pending string
	if n := len(t.pending); n > 0 {
		pending = t.pending[n-1].ID
	}
	if add, err := CheckWaitAppend(ctx, t, row, pending); err != nil || !add {
		return err
	}
	t.waits = append(t.waits, row)
	return nil
}

func checkWaitRetry(waits []ClaimWait, stored *Claim, call *registerCall) error {
	for i := range waits {
		row := &waits[i]
		if row.JobID != call.req.JobID {
			continue
		}
		// A wait for this job must have a matching refusal even if its holder ended.
		if stored == nil || stored.ID != row.ClaimID || row.Trigger != call.req.Trigger ||
			row.StrictCase != call.proof.strict || stored.BlockerID != row.HolderID || stored.State != ClaimRefused {
			return ErrInvalidWait
		}
	}
	return nil
}

func (q registrationQueue) appendRefusalWait(
	ctx context.Context,
	tx ClaimTx,
	w *Workspace,
	refused *Claim,
) (Claim, error) {
	claims := q.claims
	for i := range claims {
		if claims[i].ID == refused.BlockerID {
			row := waitFor(w, refused, &claims[i], q.next)
			if err := tx.InsertWait(ctx, row); err != nil {
				return Claim{}, fmt.Errorf("record wait: %w", err)
			}
			return *refused, nil
		}
	}
	return Claim{}, ErrInvalidWait
}
