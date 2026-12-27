package sandboxroute_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/runneronly/sandboxroute"
)

// TestProcessRefusesProxyRules checks the refusal: a unit with proxy rules
// never runs on the process isolation. The start fails with runner.ErrIsolation
// that names the unit, before any step or proxy starts. The other isolation
// kinds run the unit.
func TestProcessRefusesProxyRules(t *testing.T) {
	t.Parallel()

	err := sandboxroute.Refuse(runner.IsolationProcess, "u-network")
	if err == nil {
		t.Fatal("Refuse(process, u-network) = nil, want runner.ErrIsolation")
	}

	if !errors.Is(err, runner.ErrIsolation) {
		t.Fatalf("Refuse(process, u-network) = %v, want runner.ErrIsolation", err)
	}

	if !strings.Contains(err.Error(), "u-network") {
		t.Errorf("the refusal %q does not name the unit", err)
	}

	cases := []struct {
		name string
		iso  runner.Isolation
	}{
		{name: "firecracker", iso: runner.IsolationFirecracker},
		{name: "gvisor", iso: runner.IsolationGVisor},
		{name: "kubernetes", iso: runner.IsolationKubernetes},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := sandboxroute.Refuse(tc.iso, "u-network"); err != nil {
				t.Errorf("Refuse(%s, u-network) = %v, want nil", tc.iso, err)
			}
		})
	}
}
