package dustpan

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/pkg/audit"
)

type probeChainStore struct {
	audit.ChainStore

	record  audit.ChainRecord
	err     error
	reads   int
	bounded bool
}

func (s *probeChainStore) ChainRecord(ctx context.Context) (audit.ChainRecord, error) {
	s.reads++
	_, s.bounded = ctx.Deadline()
	return s.record, s.err
}

// TestReadinessReflectsChainGate keeps a healthy record in the cache while
// the shared store changes. Only the probe should see the new state.
func TestReadinessReflectsChainGate(t *testing.T) {
	t.Parallel()
	chain := newTestAuditChain(t, audit.ChainOn)
	chain.remember(initialChainRecord())
	chain.limit = time.Hour
	store := new(probeChainStore)
	store.ChainStore = chain.store
	chain.store = store
	rd := newComponentReadiness(readinessSettings{
		streamStop: nil, components: Components{api: true, worker: false},
		store: stubPinger{err: nil, block: false}, blobs: stubPinger{err: nil, block: false},
		watch: nil, chainSource: chain, minimum: nil, writable: nil, timeout: time.Second,
		failures: metrics.NewRegistry().NewCounter(readinessFailuresName, "Failed readiness probes.", nil, 0),
		logger:   slog.New(slog.DiscardHandler),
	})
	for _, row := range []struct {
		name     string
		state    audit.ChainState
		pending  bool
		err      error
		want     int
		fragment string
	}{
		{"read failure", audit.ChainStateOn, false, errProbeStoreCanary, 503, `"failed":["chain-gate"]`},
		{"invalid", "invalid-private-state", true, nil, 503, `"failed":["chain-gate"]`},
		{"missing", "", false, nil, 503, `"failed":["chain-gate"]`},
		{"mismatch", audit.ChainStateOff, false, nil, 503, `"failed":["chain-gate"]`},
		{"approval", audit.ChainStateOff, true, nil, 200, `"audit-chain":"waiting"`},
		{"recovery", audit.ChainStateOn, false, nil, 200, `"audit-chain":"admits"`},
	} {
		store.record.State, store.record.Pending, store.err = row.state, row.pending, row.err
		for _, path := range []string{"/health/ready", "/health/ready/api"} {
			store.reads = 0
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
			rec := httptest.NewRecorder()
			if path == "/health/ready" {
				rd.ServeHTTP(rec, req)
			} else {
				req.SetPathValue("component", "api")
				rd.ServeOne(rec, req)
			}
			body := rec.Body.String()
			if rec.Code != row.want || !strings.Contains(body, row.fragment) ||
				strings.Contains(body, errProbeStoreCanary.Error()) ||
				strings.Contains(body, "invalid-private-state") {
				t.Errorf("%s %s: got %d %s, want %d with %s", row.name, path, rec.Code, body, row.want, row.fragment)
			}
			if store.reads != 1 || !store.bounded {
				t.Errorf("%s: reads = %d, bounded = %t", row.name, store.reads, store.bounded)
			}
		}
	}
}
