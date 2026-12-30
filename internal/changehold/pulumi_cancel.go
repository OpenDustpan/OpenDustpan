package changehold

import "context"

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
