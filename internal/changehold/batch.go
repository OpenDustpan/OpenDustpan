package changehold

import (
	"errors"
	"time"
)

// ErrOpeningPending means a hold already blocks writes but still needs its
// recorded opening, audit entry and notification. Read the rows again after
// the opening.
var ErrOpeningPending = errors.New("a change hold still needs its opening record")

// Prepare returns only the holds to update, in the order of the rows. It
// checks all jobs before preparing any end. An error returns no updates.
//
// The caller must authorize the person identified by subject, read all rows
// and check competing writers in the transaction that saves these ends and
// the release audit entry. Use database time for now.
func (r ReleaseRequest) Prepare(rows []Row, u Unit, subject string, now time.Time) ([]Hold, error) {
	if err := r.checkForRelease(rows, u, now); err != nil {
		return nil, err
	}

	updates := make([]Hold, 0, len(rows))
	for i := range rows {
		h := &rows[i].Hold
		if h.Ended() {
			continue
		}
		if h.OpenedAt.IsZero() {
			// A lost lease blocks even before the sweep. Only the opening
			// path can record why and when the hold opened.
			return nil, ErrOpeningPending
		}

		end, err := h.releaseChecked(subject, r.Reason, now)
		if err != nil {
			return nil, err
		}
		updates = append(updates, end)
	}

	return updates, nil
}
