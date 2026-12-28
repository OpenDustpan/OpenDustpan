package refusal_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestLimitRefusalIsNotHiddenByAGrantRefusal proves that the first refusal by
// an access limit gets its own entry, right after a refusal of the same action
// by the grants, and that a second one is only counted.
func TestLimitRefusalIsNotHiddenByAGrantRefusal(t *testing.T) {
	t.Parallel()

	limited := fmt.Errorf("%w: %w", identity.ErrDenied, &gate.RefusalError{
		Err: gate.ErrLimited, Record: "gdr-1", Messages: nil, Job: nil,
	})

	authz, store := &fakeAuthorizer{err: nil}, newFakeStore(nil)

	rec, err := refusal.New(authz, store,
		fakeNamespaces{}, slog.New(slog.DiscardHandler), func() {})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, refused := range []error{identity.ErrDenied, limited, limited} {
		authz.err = refused
		deny(t, rec, request(t, "/api/x"), person("bo@example.com"), identity.NamespaceObject("team"))
	}

	if len(store.entries) != 2 {
		t.Fatalf("%d entries, want one for the grants and one for the limit", len(store.entries))
	}

	if got := store.entries[1].Reason; !strings.Contains(got, "gate.limited, decision record gdr-1") {
		t.Errorf("reason = %q, want the code and the record", got)
	}
}
