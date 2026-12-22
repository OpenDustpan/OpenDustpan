package dustpan

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/pkg/audit"
)

// ChainReadiness serves the readiness probes of an api component whose audit
// chain gate reads its record from a test store.
type ChainReadiness struct {
	rd *readiness
}

// okPinger answers every Ping.
type okPinger struct{}

func (okPinger) Ping(context.Context) error { return nil }

// NewChainReadiness returns the probes of an api component with the chain
// setting on. The chain reads store on each probe and keeps a healthy record
// in its cache, so that a probe that uses the cache passes. The store and the
// blob store answer each ping. Each probe has the time budget timeout and
// writes its log entries to logger.
func NewChainReadiness(
	t *testing.T,
	store audit.ChainStore,
	timeout time.Duration,
	logger *slog.Logger,
) ChainReadiness {
	t.Helper()

	chain := newTestAuditChain(t, audit.ChainOn)
	chain.remember(initialChainRecord())
	chain.limit = time.Hour
	chain.store = store
	chain.logger = logger

	rd := newComponentReadiness(readinessSettings{
		streamStop: nil, components: Components{api: true, worker: false},
		store: okPinger{}, blobs: okPinger{},
		watch: nil, chainSource: chain, minimum: stubMinimum{err: nil}, writable: nil, timeout: timeout,
		failures: metrics.NewRegistry().NewCounter(readinessFailuresName, "Failed readiness probes.", nil, 0),
		logger:   logger,
	})

	return ChainReadiness{rd: rd}
}

// ServeAll serves GET /health/ready.
func (c ChainReadiness) ServeAll(w http.ResponseWriter, r *http.Request) { c.rd.ServeHTTP(w, r) }

// ServeOne serves GET /health/ready/{component}.
func (c ChainReadiness) ServeOne(w http.ResponseWriter, r *http.Request) { c.rd.ServeOne(w, r) }
