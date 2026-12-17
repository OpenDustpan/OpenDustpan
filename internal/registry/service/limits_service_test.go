package service_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// TestServiceLimits_Hostile sends each namespace straight to the service, as
// if the handler had not checked it.
func TestServiceLimits_Hostile(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)

	for _, ns := range []namespace.Name{"gamma", "", "acme/../beta", "acme\n"} {
		l, err := e.svc.Limits(context.Background(), ns)
		if !errors.Is(err, registry.ErrNotFound) {
			t.Errorf("Limits(%q) = %v, want registry.ErrNotFound", ns, err)
		}

		if l.RequestBytes() != 0 || l.Files() != 0 {
			t.Errorf("Limits(%q) returned values %+v for a refused namespace", ns, l)
		}
	}

	l, err := e.svc.Limits(context.Background(), acme)
	if err != nil {
		t.Fatalf("Limits(acme): %v", err)
	}

	if l.RequestBytes() != e.svc.RequestBytes() {
		t.Fatalf("Limits(acme).RequestBytes() = %d, want %d", l.RequestBytes(), e.svc.RequestBytes())
	}
}
