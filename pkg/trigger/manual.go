package trigger

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/manualtarget"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// readManual checks the lookup key even for a direct call with no prior
// resolution. Never use a different row for grants or refusal attribution.
func readManual(ctx context.Context, store Store, ns namespace.Name, id ID) (Trigger, error) {
	t, err := store.Get(ctx, ns, id)
	if err != nil {
		return Trigger{}, fmt.Errorf("trigger %s: %w", quote(string(id)), err)
	}

	// Defense in depth: the store looks a trigger up by its namespace and ID, and
	// the HTTP handler checks the row that it reads. This check does not rely on
	// them.
	if t.Unit.Namespace != ns || t.ID != id {
		return Trigger{}, ErrNotFound
	}

	// The caller was authorized on the unit of an earlier read. A row with
	// another unit or kind must not start a job on that decision.
	if !manualtarget.Matches(ctx, t.Unit, string(t.Kind)) {
		return Trigger{}, ErrNotFound
	}

	return t, nil
}
