package dustpan

import (
	"context"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestShutdownFlushWritesGiveBackCounts proves that the flush at shutdown
// writes the counts of claim give-backs that no entry carries yet, so that no
// give-back leaves the count when the server stops.
func TestShutdownFlushWritesGiveBackCounts(t *testing.T) {
	t.Parallel()

	cfg, flush := newGiveBackFlushServer(t)

	// Three give-backs of one job in one window: the first writes its entry,
	// and the counter holds the count of the other two.
	written := 0
	for range 3 {
		cfg.giveBackCounter.Count("job-unread", "job-1", func(string, string, int) bool {
			written++

			return true
		})
	}

	if written != 1 {
		t.Fatalf("entries before the flush = %d, want 1", written)
	}

	flush(t.Context())

	chain, isChain := cfg.namespaceStore.(audit.ChainStore)
	if !isChain {
		t.Fatalf("the namespace store %T keeps no audit chain", cfg.namespaceStore)
	}

	last, ok, err := chain.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !ok {
		t.Fatalf("LastEntry = %v, %v", ok, err)
	}

	if last.JobID != "job-1" || last.Outcome != audit.OutcomeDenied ||
		!strings.Contains(last.Reason, ", 2 in the window") {
		t.Fatalf("last entry = %+v, want the denied entry of job-1 with the count 2", last)
	}
}

// newGiveBackFlushServer returns the settings of a server over a SQLite built-in
// store and its flush at shutdown.
func newGiveBackFlushServer(t *testing.T) (*settings, func(context.Context)) {
	t.Helper()

	st, err := OpenStore(t.Context(), "sqlite:"+sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	})

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the blob store: %v", err)
	}

	cfg := defaultSettings()
	WithInstallation("test")(cfg)
	WithBuiltinStore(st)(cfg)
	WithBlobStore(blobs)(cfg)

	if applyErr := applyBuiltinStore(cfg); applyErr != nil {
		t.Fatalf("apply the built-in store: %v", applyErr)
	}

	cfg.authorizer = identity.AdminOnly{}

	svc, err := newServices(cfg, nil, cfg.authorizer)
	if err != nil {
		t.Fatalf("services: %v", err)
	}

	flush, err := denialFlusher(
		cfg,
		svc,
		metrics.NewServerMetrics("test", time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)),
	)
	if err != nil {
		t.Fatalf("denial flusher: %v", err)
	}

	return cfg, flush
}

// TestShutdownFlushWritesBreakGlassLimitCounts proves that the flush at
// shutdown writes the count of the failed reads of the break-glass session
// limit that no entry carries yet, so that no failed read leaves the count
// when the server stops.
func TestShutdownFlushWritesBreakGlassLimitCounts(t *testing.T) {
	t.Parallel()

	cfg, flush := newGiveBackFlushServer(t)

	serverAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		t.Fatalf("server audit: %v", err)
	}

	failed := breakGlassLimitFailedOf(serverAudit, cfg.breakGlassLimitLimiter, cfg.logger, cfg.now, func() {})

	// Three failed reads in one window: the first writes its entry, and the
	// limiter holds the count of the other two.
	for range 3 {
		failed(t.Context(), session.ErrBreakGlassLimitUnread)
	}

	flush(t.Context())

	chain, isChain := cfg.namespaceStore.(audit.ChainStore)
	if !isChain {
		t.Fatalf("the namespace store %T keeps no audit chain", cfg.namespaceStore)
	}

	last, ok, err := chain.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !ok {
		t.Fatalf("LastEntry = %v, %v", ok, err)
	}

	if last.Action != session.ActionBreakGlassLimitUnread || last.Outcome != audit.OutcomeFailure ||
		!strings.Contains(last.Reason, "2 further failed reads") {
		t.Fatalf("last entry = %+v, want the failure entry of the limit read with the count 2", last)
	}
}
