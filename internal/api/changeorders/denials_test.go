package changeorders_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errDriver is a failure of the authorizer that is not an outage.
var errDriver = errors.New("driver detail")

// TestDenialsNameAnOutage writes a refusal, an outage and a second refusal of
// one check. The outage has its own key in the limiter, so its entry is not
// lost behind the refusal, and the second refusal adds none.
func TestDenialsNameAnOutage(t *testing.T) {
	t.Parallel()

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

	recorder, err := changeorders.NewRecorder(newAuthorizer(), store, namespaces, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}

	var p identity.Principal

	p.Subject = "alice"
	obj, action := identity.NamespaceObject("acme"), identity.ActionNamespaceRead
	d := changeorders.Denials{Recorder: recorder}

	d.Deny(t.Context(), p, action, obj, "no grant")
	d.Undecided(t.Context(), p, action, obj, fmt.Errorf("grants: %w", namespace.ErrUnavailable))
	d.Undecided(t.Context(), p, action, obj, errDriver)

	p.Subject = "bob"
	d.Undecided(t.Context(), p, action, obj, errDriver)

	want := []string{"no grant", refusal.ReasonStoreLost, refusal.ReasonFailed}

	got := store.denials()
	if len(got) != len(want) {
		t.Fatalf("entries = %+v, want %d", got, len(want))
	}

	for i, e := range got {
		if !strings.HasPrefix(e.Reason, want[i]) || strings.Contains(e.Reason, errDriver.Error()) {
			t.Errorf("reason %d = %q, want %q", i, e.Reason, want[i])
		}
	}
}
