package dustpan

import (
	"context"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/notify"
)

type stubReader struct{}

func (stubReader) ScopeRefusal(context.Context, string, notify.Scope) (string, error) {
	return "", nil
}

func (stubReader) CanRead(_ context.Context, _ string, _ notify.Notification) (bool, error) {
	return true, nil
}

func TestNotifyDispatcherWiring(t *testing.T) {
	t.Parallel()

	// Without a Reader the dispatcher refuses to start.
	cfg := defaultSettings()
	var svc services
	if _, err := newNotifyDispatcher(cfg, svc); err == nil {
		t.Fatal("newNotifyDispatcher without Reader = nil, want error")
	}

	// With a Reader and a sink store the server wires the dispatcher with
	// the same senders as the test route.
	path := sqlitetest.Path(t)
	s, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	cfg.sinks.store = s.Notifications()
	cfg.sinks.reader = stubReader{}
	cfg.logger = slog.New(slog.DiscardHandler)
	d, err := newNotifyDispatcher(cfg, svc)
	if err != nil {
		t.Fatalf("newNotifyDispatcher = %v, want dispatcher", err)
	}
	if d == nil {
		t.Fatal("dispatcher is nil")
	}
}
