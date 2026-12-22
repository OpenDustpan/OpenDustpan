package dustpan

import (
	"strings"
	"testing"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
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
