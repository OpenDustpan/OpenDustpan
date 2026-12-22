package runnerproxysvc_test

import (
	"errors"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestNoProxyWithoutRules checks that a unit with no proxy rules runs with no
// job proxy and with its routing unchanged, for each isolation kind.
//
// Guard under test: Needed (len of Rules) in PlanStart and in New. When
// Needed always returns true, PlanStart returns a plan with DropOther and
// the check "plan" below fails, and New builds a server instead of ErrNoRules.
func TestNoProxyWithoutRules(t *testing.T) {
	t.Parallel()

	empty := assignment()
	empty.AllowedRanges = []string{"10.0.0.0/8"}
	empty.UpstreamURL = "http://pool-proxy.example:3128"
	host := netip.MustParseAddr("10.200.0.1")

	for _, iso := range []runnerproxysvc.Isolation{
		runnerproxysvc.IsolationFirecracker, runnerproxysvc.IsolationGVisor,
		runnerproxysvc.IsolationKubernetes, runnerproxysvc.IsolationProcess,
	} {
		t.Run(string(iso), func(t *testing.T) {
			t.Parallel()

			plan, err := runnerproxysvc.PlanStart(&empty, iso, host)
			if err != nil {
				t.Fatalf("PlanStart: %v", err)
			}

			// The zero plan: no proxy, no drop, no route. The routing of the
			// sandbox stays as it is.
			var zero runnerproxysvc.Plan

			if plan != zero {
				t.Errorf("plan %+v, want the zero plan", plan)
			}
		})
	}

	if runnerproxysvc.Needed(&empty) {
		t.Error("Needed is true for an assignment with no proxy rules")
	}

	withRule := assignment(inspectRule(testHost, 443))
	if !runnerproxysvc.Needed(&withRule) {
		t.Error("Needed is false for an assignment with a proxy rule")
	}
}

// TestNoServerWithoutRules is the denial test of the opt-in guard: New builds
// no job proxy for an assignment with no proxy rules. The error has a fixed
// text, and the job log stays empty.
func TestNoServerWithoutRules(t *testing.T) {
	t.Parallel()

	log := newLogBuf()
	a := assignment()
	a.UpstreamURL = "http://pool-proxy.example"
	cfg := &runnerproxysvc.Config{
		TLS:        tlspolicy.Policy{},
		Assignment: a,
		Upstream:   nil,
		Records:    &fakeSender{},
		Log:        log,
		Resolver:   nil,
	}

	srv, err := runnerproxysvc.New(cfg)
	if !errors.Is(err, runnerproxysvc.ErrNoRules) || srv != nil {
		t.Fatalf("New = %v, %v; want ErrNoRules and no server", srv, err)
	}

	if got := log.text(); got != "" {
		t.Errorf("the job log holds %q", got)
	}
}
