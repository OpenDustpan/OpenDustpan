package notifytest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
)

// FetcherHarness is one fresh, empty database for one case of the Fetcher
// suite.
type FetcherHarness struct {
	Outbox  notify.Outbox
	Fetcher notify.Fetcher
	Domain  Domain
}

// outboxHarness returns the part of h that the shared helpers use.
func (h FetcherHarness) outboxHarness() Harness {
	return Harness{
		Outbox: h.Outbox, Subscriptions: nil, Sinks: nil, Deliveries: nil, Domain: h.Domain, Objects: nil, Units: nil,
	}
}

// RunFetcher executes the conformance suite of notify.Fetcher.
func RunFetcher(t *testing.T, newHarness func(*testing.T) FetcherHarness) {
	t.Helper()

	t.Run("found", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		fence := setup(t, h.outboxHarness())
		appendOne(t, h.outboxHarness(), fence, sample("ntf-1", shop))
		got, err := h.Fetcher.Notification(t.Context(), scopeOfShop(), "ntf-1")
		if err != nil {
			t.Fatalf("Notification = %v, want ntf-1", err)
		}
		if got.ID != "ntf-1" || !got.Scope.SameID(scopeOfShop()) {
			t.Fatalf("Notification = %+v, want ntf-1 in shop", got)
		}
	})

	t.Run("absent ID", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		setup(t, h.outboxHarness())
		_, err := h.Fetcher.Notification(t.Context(), scopeOfShop(), "ntf-none")
		if !errors.Is(err, notify.ErrNotFound) {
			t.Fatalf("Notification of an absent ID = %v, want ErrNotFound", err)
		}
	})

	t.Run("same ID in another scope", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		fence := setup(t, h.outboxHarness())
		appendOne(t, h.outboxHarness(), fence, sample("ntf-1", shop))
		_, err := h.Fetcher.Notification(t.Context(), scopeOfOther(), "ntf-1")
		if !errors.Is(err, notify.ErrNotFound) {
			t.Fatalf("Notification of another scope = %v, want ErrNotFound", err)
		}
	})
}
