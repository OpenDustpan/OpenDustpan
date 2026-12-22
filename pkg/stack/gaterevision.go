package stack

import "context"

type gateRevisionKey struct{}

// WithGateRevision returns a context for UpdateStore.StartUpdate. revision is
// the revision of the gate configuration of the stack that the check before
// the start read, or empty for a start with no such check. The store refuses
// the start of a mutating update with ErrGatesChanged when the revision that
// it reads in the transaction of the start is another one. A store that keeps
// no gates ignores it.
func WithGateRevision(ctx context.Context, revision string) context.Context {
	return context.WithValue(ctx, gateRevisionKey{}, revision)
}

// GateRevisionFrom returns the revision that WithGateRevision set, or empty.
// A store calls it in the transaction of StartUpdate.
func GateRevisionFrom(ctx context.Context) string {
	if revision, ok := ctx.Value(gateRevisionKey{}).(string); ok {
		return revision
	}

	return ""
}
