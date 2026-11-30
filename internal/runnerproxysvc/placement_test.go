package runnerproxysvc_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
)

// checkOnlyExit checks one plan of a claim with proxy rules.
func checkOnlyExit(t *testing.T, plan runnerproxysvc.Plan, route netip.Addr) {
	t.Helper()

	if !plan.Proxy || plan.ProxiesPerClaim != 1 {
		t.Errorf("proxies per claim %d (proxy %v), want exactly one", plan.ProxiesPerClaim, plan.Proxy)
	}

	if !plan.DropOther {
		t.Error("DropOther is false: the sandbox keeps a direct route")
	}

	if plan.RouteOnly != route || plan.Listen.Addr() != route {
		t.Errorf("route %v and listen %v, want the one address %v", plan.RouteOnly, plan.Listen, route)
	}

	if plan.Listen.Port() != 0 || plan.Listen.Addr().IsUnspecified() {
		t.Errorf("listen %v: the port is picked at bind and the address is one address", plan.Listen)
	}
}

// TestProxyIsOnlyExit checks that a claim with proxy rules has one job proxy
// and no direct route, for each isolation kind.
//
// Guard under test: PlanStart sets ProxiesPerClaim to one and DropOther to
// true, and the route of the sandbox allows RouteOnly alone. When the line
// "DropOther: true" in hostPlan is removed, the check "DropOther" below fails.
// When RouteOnly is left zero, the check of RouteOnly fails.
func TestProxyIsOnlyExit(t *testing.T) {
	t.Parallel()

	host := netip.MustParseAddr("10.200.0.1")
	loopback := netip.MustParseAddr("127.0.0.1")
	a := assignment(inspectRule(testHost, 443))

	tests := []struct {
		iso    runnerproxysvc.Isolation
		onHost bool
		route  netip.Addr
	}{
		{runnerproxysvc.IsolationFirecracker, true, host},
		{runnerproxysvc.IsolationGVisor, true, host},
		{runnerproxysvc.IsolationKubernetes, false, loopback},
		{runnerproxysvc.IsolationProcess, false, loopback},
	}

	for _, tt := range tests {
		t.Run(string(tt.iso), func(t *testing.T) {
			t.Parallel()

			plan, err := runnerproxysvc.PlanStart(&a, tt.iso, host)
			if err != nil {
				t.Fatalf("PlanStart: %v", err)
			}

			checkOnlyExit(t, plan, tt.route)

			if plan.OnHost != tt.onHost {
				t.Errorf("OnHost %v, want %v", plan.OnHost, tt.onHost)
			}

			if plan.Isolation != tt.iso {
				t.Errorf("isolation %q, want %q", plan.Isolation, tt.iso)
			}
		})
	}
}

// hostileCase is one input that PlanStart refuses.
type hostileCase struct {
	iso  runnerproxysvc.Isolation
	addr netip.Addr
	want error
}

func hostileCases() map[string]hostileCase {
	fc, gv := runnerproxysvc.IsolationFirecracker, runnerproxysvc.IsolationGVisor
	ok := netip.MustParseAddr("10.0.0.1")

	return map[string]hostileCase{
		"no host address": {fc, netip.Addr{}, runnerproxysvc.ErrHostAddress},
		"unspecified":     {gv, netip.MustParseAddr("0.0.0.0"), runnerproxysvc.ErrHostAddress},
		"unspecified v6":  {gv, netip.MustParseAddr("::"), runnerproxysvc.ErrHostAddress},
		"multicast":       {fc, netip.MustParseAddr("224.0.0.1"), runnerproxysvc.ErrHostAddress},
		"mapped":          {fc, netip.MustParseAddr("::ffff:10.0.0.1"), runnerproxysvc.ErrHostAddress},
		"unknown kind":    {runnerproxysvc.Isolation("docker"), ok, runnerproxysvc.ErrIsolation},
		"empty kind":      {runnerproxysvc.Isolation(""), ok, runnerproxysvc.ErrIsolation},
		"hostile kind":    {runnerproxysvc.Isolation("process\r\nX"), ok, runnerproxysvc.ErrIsolation},
	}
}

// TestPlanRefusesHostileInput is the denial test of the placement guard. Each
// hostile input gets a fixed error and no plan, so the claim fails before a
// step starts. Guard under test: the address check and the default case of
// PlanStart. When either is removed, the matching case below gets a plan.
func TestPlanRefusesHostileInput(t *testing.T) {
	t.Parallel()

	a := assignment(inspectRule(testHost, 443))

	for name, tt := range hostileCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			plan, err := runnerproxysvc.PlanStart(&a, tt.iso, tt.addr)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error %v, want %v", err, tt.want)
			}

			if plan.Proxy || plan.DropOther {
				t.Errorf("plan %+v with an error", plan)
			}

			// The text is fixed: it holds no address and no input.
			for _, bad := range []string{"10.0.0.1", "224.0.0.1", "docker", "\r", "\n"} {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("the error text %q holds %q", err.Error(), bad)
				}
			}
		})
	}
}
