package dustpan

import (
	"strings"
	"testing"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/devsignin"
	"opendustpan.org/opendustpan/internal/metrics"
)

// TestExchangeLimitHookCounts proves that the metrics of the server count each result
// of the limit, and that a server with no metrics does not fail.
func TestExchangeLimitHookCounts(t *testing.T) {
	t.Parallel()

	cfg := new(settings)
	hook := exchangeLimitHook(cfg)

	hook(serverapi.ExchangeWaited)

	cfg.observed = metrics.NewServerMetrics("1.2.3", time.Time{})

	hook(serverapi.ExchangeWaited)
	hook(serverapi.ExchangeRefused)

	var out strings.Builder
	if err := cfg.observed.Write(&out); err != nil {
		t.Fatalf("write the metrics: %v", err)
	}

	for _, want := range []string{
		`dustpan_signin_exchange_limit_total{result="waited"} 1`,
		`dustpan_signin_exchange_limit_total{result="refused"} 1`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("metrics miss %q", want)
		}
	}
}

// TestNewSignInCountsTheExchangeLimit proves that the sign-in of a server has the
// hook of the metrics.
func TestNewSignInCountsTheExchangeLimit(t *testing.T) {
	t.Parallel()

	f := newBudgetFixture(t)
	f.cfg.publicURL = "https://dustpan.example"
	f.cfg.devSignIn = &devsignin.Config{Code: nil, Admin: noDevAdmin}
	f.cfg.observed = metrics.NewServerMetrics("1.2.3", time.Time{})

	policies, err := newSessionPolicyService(f.cfg)
	if err != nil {
		t.Fatalf("session policies: %v", err)
	}

	in, err := newSignIn(f.cfg, policies, nil, f.gates)
	if err != nil {
		t.Fatalf("new sign-in: %v", err)
	}

	if in == nil || in.OnExchangeLimit == nil {
		t.Fatal("the sign-in has no hook for the limit")
	}

	in.OnExchangeLimit(serverapi.ExchangeRefused)

	var out strings.Builder
	if err := f.cfg.observed.Write(&out); err != nil {
		t.Fatalf("write the metrics: %v", err)
	}

	if want := `dustpan_signin_exchange_limit_total{result="refused"} 1`; !strings.Contains(out.String(), want) {
		t.Errorf("metrics miss %q", want)
	}
}
