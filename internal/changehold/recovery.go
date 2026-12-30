package changehold

import (
	"maps"
	"regexp"
	"time"
)

// PreviewUnknown labels an opaque reason only in a release preview.
// It is not a valid reason for opening a hold.
const PreviewUnknown = "unknown"

// The job package imports changehold. Use the same ID form as job.ValidID
// for a damaged opening, where neither a display name nor a path is safe.
var (
	recoveryJob       = regexp.MustCompile(`^job-[a-z0-9-]{1,64}$`)
	recoveryOperation = regexp.MustCompile(`^op-[a-z0-9-]{1,64}$`)
)

func (h *Hold) unknownOpening() bool {
	return h.OpenCode != "" && !h.OpenCode.Valid()
}

// Only the opening reason may be opaque. Keep its exact bytes for the SQL
// comparison and history. Never invent a cause, job or operation.
func (h *Hold) recoverableOpening() bool {
	return KnownUnitID(string(h.OpenCode)) && h.recoveryIDs() &&
		!h.OpenedAt.IsZero() && !h.OpenedAt.Before(h.StartedAt)
}

func (h *Hold) recoveryIDs() bool {
	return recoveryJob.MatchString(h.Job) && recoveryOperation.MatchString(h.Operation)
}

// checkForRelease is only for the person's release. Ordinary guards and
// ownership checks for a running stack update still use strict decoding.
func (r ReleaseRequest) checkForRelease(rows []Row, u Unit, now time.Time) error {
	for i := range rows {
		h := &rows[i].Hold
		if !h.Ended() && h.unknownOpening() {
			return r.checkRecovery(rows, u, now)
		}
	}

	return r.CheckHolds(rows, u, now)
}

func (r ReleaseRequest) checkRecovery(rows []Row, u Unit, now time.Time) error {
	want, err := r.jobSet()
	if err != nil {
		return err
	}

	if err := validateRecoveryRows(rows, u, now); err != nil {
		return err
	}

	open := make(map[string]struct{})
	pending := false
	for i := range rows {
		row := &rows[i]
		h := &row.Hold
		if h.OpenedAt.IsZero() {
			if h.Live(row.Lease, now) {
				return ErrJobRuns
			}
			pending = true
		} else if err := row.checkRecoveryWriter(); err != nil {
			return err
		}
		open[h.Job] = struct{}{}
	}
	if !maps.Equal(open, want) {
		return ErrChanged
	}
	if pending {
		return ErrOpeningPending
	}

	return nil
}

// Validate every row before reporting a conflict. An unopened sibling is
// valid, but cannot end here even if its original lease has expired.
func validateRecoveryRows(rows []Row, u Unit, now time.Time) error {
	seen := make(map[Key]struct{}, len(rows))
	for i := range rows {
		row := &rows[i]
		h := &row.Hold
		if _, duplicate := seen[h.Key]; duplicate || h.UnitID != u.ID || !row.validForRecovery(now) {
			return ErrInvalid
		}
		seen[h.Key] = struct{}{}
	}

	return nil
}

func (row *Row) validForRecovery(now time.Time) bool {
	h := &row.Hold
	if h.Ended() || h.validateRecord() != nil {
		return false
	}
	if h.OpenedAt.IsZero() {
		return h.recoveryIDs() && row.AcceptedOutcome == "" && !now.Before(h.StartedAt)
	}

	return h.recoverableOpening() && ValidAcceptedOutcome(row.AcceptedOutcome) && !now.Before(h.OpenedAt)
}

func (row *Row) checkRecoveryWriter() error {
	// Standing-hold queries return zeroes for an absent operation. A
	// different token is not proof that the writer has stopped.
	if row.Lease.Token != 0 || (!row.Lease.Until.IsZero() && !row.Lease.Until.Equal(time.UnixMilli(0))) {
		return ErrJobRuns
	}
	if row.HasClaim {
		return ErrInUse
	}

	return nil
}
