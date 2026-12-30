package changehold

import (
	"context"
	"time"
)

// pulumiCancelKey distinguishes a tool request from the server's cleanup of
// an interrupted import or restore. Neither the client nor a job sets it.
type pulumiCancelKey struct{}

// WithPulumiCancel marks both writes of the cancel route: publishing a built
// checkpoint, if any, and ending the update. Each checks in its own transaction.
func WithPulumiCancel(ctx context.Context) context.Context {
	return context.WithValue(ctx, pulumiCancelKey{}, true)
}

// IsPulumiCancel reports whether this write serves the Pulumi cancel route.
func IsPulumiCancel(ctx context.Context) bool {
	cancel, ok := ctx.Value(pulumiCancelKey{}).(bool)

	return ok && cancel
}

// RefusePulumiCancel blocks the tool on an open hold, including a lost lease
// that the sweep has not seen yet. A live phase keeps the normal cancel rule.
func RefusePulumiCancel(rows []Row, u Unit, now time.Time) error {
	return checkRows(rows, u, now, func(h *Hold, s Standing) bool {
		return !h.Ended() && !h.Live(s.Lease, s.Now)
	})
}
