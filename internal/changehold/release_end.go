package changehold

import "time"

// ValidateRelease checks that the proposed end is a valid person release.
// It does not authorize the person or check the current set of holds.
func (h *Hold) ValidateRelease() error {
	if h == nil || h.EndKind != EndReleased {
		return ErrInvalidRelease
	}
	if err := h.validateRecord(); err != nil {
		return err
	}

	if h.unknownOpening() && !h.recoverableOpening() {
		return ErrInvalid
	}

	open := *h
	open.EndedAt, open.EndKind, open.EndedBy, open.EndReason = time.Time{}, "", "", ""
	_, err := open.releaseChecked(h.EndedBy, h.EndReason, h.EndedAt)

	return err
}
