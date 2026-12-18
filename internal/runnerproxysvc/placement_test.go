package runnerproxysvc_test

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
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

// TestProxyStartedPerClaimEnvironment checks that a claim whose unit has proxy
// rules gets one job proxy before any step starts, and that the address of the
// proxy is in the step environment only: not in the arguments of the launcher
// and not in another field of the spec. Two claims get two proxies.
//
// Guard under test: Coordinator.Start sets the address in Spec.Env and nowhere
// else; the proxy serves before Sandbox.Start (the CONNECT in onStart).
func TestProxyStartedPerClaimEnvironment(t *testing.T) {
	t.Parallel()

	first, second := startOneClaim(t), startOneClaim(t)

	if first == second {
		t.Errorf("two claims share the proxy address %s", first)
	}
}

// startOneClaim starts one proxied claim, checks that the proxy serves at the
// start of the sandbox and that only Env of the spec changed, ends the claim,
// and returns the address of its proxy.
func startOneClaim(t *testing.T) string {
	t.Helper()

	// A proxied claim runs on an isolation kind that keeps the drop of the
	// other packets; the process isolation refuses it.
	sb := newFakeSandbox(runner.IsolationGVisor)

	var live int

	sb.onStart = func(spec runner.SandboxSpec) {
		if got, err := connectVia(t.Context(), proxyOf(t, spec), "other.example:443"); err != nil || got != 403 {
			t.Errorf("the proxy is not ready at the start of the sandbox: %d, %v", got, err)
		}

		live++
	}

	claim := claimWith(newLogBuf())

	ph, err := coordinatorFor(sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claim)
	if err != nil {
		t.Fatal(err)
	}

	spec := sb.spec(t)
	addr := proxyOf(t, spec).addr

	if live != 1 || sb.starts.Load() != 1 {
		t.Errorf("proxies live at start %d, sandbox starts %d; want 1 and 1", live, sb.starts.Load())
	}

	checkOnlyEnvChanged(t, &claim.Spec, &spec, addr)

	sb.handle(t).End(0)

	if _, err = ph.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	return addr
}

// TestProxyStartedPerClaim checks that a claim with proxy rules has one job
// proxy and no direct route, for each isolation kind.
//
// Guard under test: PlanStart sets ProxiesPerClaim to one and DropOther to
// true, and the route of the sandbox allows RouteOnly alone. When the line
// "DropOther: true" in hostPlan is removed, the check "DropOther" below fails.
// When RouteOnly is left zero, the check of RouteOnly fails.
func TestProxyStartedPerClaim(t *testing.T) {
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

// TestProcessCoordinatorSetsNoStepUser checks that a coordinator of the
// process and the Kubernetes isolation kinds starts the launcher with no step
// user: the command line of the started sandbox has no --step-uid and no
// --step-gid. The Kubernetes claim carries proxy rules, so the check holds
// for a claim where the coordinator changes the spec; a claim with proxy
// rules on the process isolation never starts (TestCoordinatorRefusesProcessProxyRules),
// so its claim carries none.
func TestProcessCoordinatorSetsNoStepUser(t *testing.T) {
	t.Parallel()

	tests := []struct {
		iso     runner.Isolation
		handoff runner.Handoff
		op      *fakeOpener
	}{
		{runner.IsolationProcess, runner.HandoffPipe, openerFor()},
		{runner.IsolationKubernetes, runner.HandoffKubernetes, openerFor(inspectRule(testHost, 443))},
	}

	for _, tt := range tests {
		t.Run(string(tt.iso), func(t *testing.T) {
			t.Parallel()

			args := startedLauncherArgs(t, tt.iso, tt.handoff, tt.op)
			if len(args) == 0 {
				t.Fatal("the launcher has no command line")
			}

			for _, flag := range []string{"--step-uid", "--step-gid"} {
				if slices.Contains(args, flag) {
					t.Errorf("the launcher command line %q has %s", args, flag)
				}
			}
		})
	}
}

// startedLauncherArgs starts one claim on a sandbox of iso, with the proxy
// rules of op, with the launcher command line that a coordinator gives for
// handoff, ends the claim, and returns the command line of the started
// sandbox.
func startedLauncherArgs(t *testing.T, iso runner.Isolation, handoff runner.Handoff, op *fakeOpener) []string {
	t.Helper()

	sb := newFakeSandbox(iso)
	claim := claimWith(newLogBuf())
	cmd := launcher.Args{
		Mode: launcher.ModeRun, Server: "https://dustpan.example.com", Handoff: handoff,
		Coordinator: "", CAFile: "", TokenFile: "", WorkDir: "", SecretsDir: "", Dest: "",
		HelperArgs: nil, StepUser: nil, AllowTLS12: false, TLS12Destinations: nil,
	}

	if handoff == runner.HandoffKubernetes {
		cmd.Coordinator, cmd.CAFile, cmd.TokenFile = "https://coordinator.example.com", "/dustpan/ca.pem", "/dustpan/token"
	}

	claim.Spec.Args = launcher.Command(launcher.DefaultBinDir, &cmd)

	ph, err := coordinatorFor(sb, op).Start(t.Context(), claim)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	args := sb.spec(t).Args

	sb.handle(t).End(0)

	if _, err = ph.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	return args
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
