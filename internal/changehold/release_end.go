package changehold

import "time"

// ValidateRelease checks that the proposed end could have come from Release.
// It does not authorize the person or check the current set of holds.
func (h *Hold) ValidateRelease() error {
	if h == nil || h.EndKind != EndReleased {
		return ErrInvalidRelease
	}
	if err := h.Validate(); err != nil {
		return err
	}

	open := *h
	open.EndedAt, open.EndKind, open.EndedBy, open.EndReason = time.Time{}, "", "", ""
	_, err := open.Release(h.EndedBy, h.EndReason, h.EndedAt)

	return err
}
