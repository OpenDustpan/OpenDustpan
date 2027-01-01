package tfe

import (
	"context"

	"opendustpan.org/opendustpan/internal/changehold"
)

// UseTestRelease records the call across the authorization boundary.
func (h *Handler) UseTestRelease(fn func(context.Context, *changehold.Release) error) {
	h.releaseHolds = fn
}
