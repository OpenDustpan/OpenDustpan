package setting_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// errGuardRefused is the refusal of recordGuard.
var errGuardRefused = errors.New("the guard refuses the change")

// errNoTransaction is the refusal of recordGuard when it gets no transaction.
var errNoTransaction = errors.New("the guard got no transaction")

// recordGuard records the resource that a change gives it, and refuses when
// refuse is set.
type recordGuard struct {
	refuse bool
	seen   *[]setting.Resource
}

func (g recordGuard) CheckChange(_ context.Context, tx setting.Tx, _ setting.Scope, after setting.Resource) error {
	if tx == nil {
		return errNoTransaction
	}

	*g.seen = append(*g.seen, after)

	if g.refuse {
		return errGuardRefused
	}

	return nil
}

// TestChangeRunsTheGuardsBeforeTheWrite proves that a change gives each guard
// the resource after the change, and that a refusal of a guard stops the
// change before it writes a value, a revision or an audit entry.
func TestChangeRunsTheGuardsBeforeTheWrite(t *testing.T) {
	t.Parallel()

	patch := setting.Patch{{Key: settingtest.KeyLimit, Value: "42", Delete: false}}

	t.Run("a refusal writes nothing", func(t *testing.T) {
		t.Parallel()

		var seen []setting.Resource

		svc, m := newService(t, nil)
		svc = svc.WithGuards(recordGuard{refuse: true, seen: &seen})

		_, err := svc.Patch(t.Context(), setting.InstallationScope(), patch, request("@server"))
		if !errors.Is(err, errGuardRefused) {
			t.Fatalf("Patch = %v, want the refusal of the guard", err)
		}

		checkNothingWritten(t, m)

		if len(seen) != 1 || valueOf(seen[0], settingtest.KeyLimit) != "42" {
			t.Fatalf("the guard saw %+v, want one resource with the new value", seen)
		}
	})

	t.Run("a pass writes the change", func(t *testing.T) {
		t.Parallel()

		var seen []setting.Resource

		base, m := newService(t, nil)
		svc := base.WithGuards(recordGuard{refuse: false, seen: &seen})

		if _, err := svc.Patch(t.Context(), setting.InstallationScope(), patch, request("@server")); err != nil {
			t.Fatalf("Patch: %v", err)
		}

		stored, err := m.Load(t.Context(), setting.InstallationScope())
		if err != nil || stored.Values[settingtest.KeyLimit] != "42" || stored.Revision != 1 {
			t.Fatalf("stored = %+v, %v; want the change", stored, err)
		}

		// WithGuards returns a copy: the first service has no guard.
		patch2 := setting.Patch{{Key: settingtest.KeyLimit, Value: "43", Delete: false}}
		req := request("@server")
		req.IfMatch = 1

		if _, err := base.Patch(t.Context(), setting.InstallationScope(), patch2, req); err != nil {
			t.Fatalf("Patch of the service with no guard: %v", err)
		}

		if len(seen) != 1 {
			t.Fatalf("the guard ran %d times, want 1", len(seen))
		}
	})
}

// valueOf returns the value of key in res.
func valueOf(res setting.Resource, key string) string {
	for i := range res.Items {
		if res.Items[i].Key == key {
			return res.Items[i].Value
		}
	}

	return ""
}
