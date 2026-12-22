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

	if t.Unit.Namespace != ns || t.ID != id {
		return Trigger{}, ErrNotFound
	}

	if !manualtarget.Matches(ctx, t.Unit, string(t.Kind)) {
		return Trigger{}, ErrNotFound
	}

	return t, nil
}
