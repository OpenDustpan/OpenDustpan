package changehold

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
)

// Release returns a copy of an open hold with the end recorded at database
// time. The caller must supply the subject of the person it authorized and
// check the complete set of holds and competing writers in the transaction
// that saves the change and its audit entry.
func (h *Hold) Release(subject, reason string, now time.Time) (Hold, error) {
	if err := h.Validate(); err != nil {
		return Hold{}, err
	}

	return h.releaseChecked(subject, reason, now)
}

// releaseChecked requires a validated opening or the complete recovery check.
func (h *Hold) releaseChecked(subject, reason string, now time.Time) (Hold, error) {
	switch {
	case h.Ended():
		return Hold{}, ErrNone
	case h.OpenedAt.IsZero():
		return Hold{}, fmt.Errorf("%w: the hold has no recorded opening", ErrInvalidRelease)
	case now.IsZero() || now.Before(h.OpenedAt):
		return Hold{}, fmt.Errorf("%w: missing release time or release before the opening", ErrInvalidRelease)
	case subject == "" || strings.TrimSpace(subject) != subject || !utf8.ValidString(subject) || ident.HasHidden(subject):
		return Hold{}, fmt.Errorf("%w: missing or invalid person", ErrInvalidRelease)
	case strings.TrimSpace(reason) == "":
		return Hold{}, fmt.Errorf("%w: give a reason", ErrInvalidRelease)
	}
	if err := audit.ValidateReason(reason); err != nil {
		return Hold{}, fmt.Errorf("%w: %w", ErrInvalidRelease, err)
	}

	released := *h
	released.EndedAt, released.EndKind = now, EndReleased
	released.EndedBy, released.EndReason = subject, reason

	return released, nil
}
