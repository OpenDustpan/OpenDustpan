package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/registry/sweep"
	"opendustpan.org/opendustpan/pkg/durable"
)

// TestRegistrySweepNeedsItsPorts proves that a server with a registry that
// lacks a store of the sweep says in its log that it deletes no registry file.
// A server with no registry has nothing to sweep and logs nothing.
func TestRegistrySweepNeedsItsPorts(t *testing.T) {
	t.Parallel()

	st := openScheduleChainStore(t)

	for name, tc := range map[string]struct {
		change func(cfg *settings)
		want   string
	}{
		"no blob store":    {change: func(cfg *settings) { cfg.blobStore = nil }, want: "blob_store=false"},
		"no durable store": {change: func(cfg *settings) { cfg.durableStore = nil }, want: "durable_store=false"},
		"no authorizer":    {change: func(cfg *settings) { cfg.authorizer = nil }, want: "authorizer=false"},
		"no registry":      {change: func(cfg *settings) { cfg.registry = nil }, want: ""},
	} {
		var log strings.Builder

		cfg := defaultSettings()
		cfg.namespaceStore, cfg.durableStore, cfg.blobStore = st, st.DurableOperations(), openRestoreBlobs(t, "blobs")
		cfg.registry = &registrySettings{releases: st.Registry(), keys: st.RegistryKeys()}
		cfg.logger = slog.New(slog.NewTextHandler(&log, nil))
		tc.change(cfg)

		var workers assembleWorkersOut
		if err := workers.configureRegistrySweep(cfg); err != nil || workers.registry != nil {
			t.Errorf("%s: sweep = %v, %v, want none", name, workers.registry, err)
		}

		warned := strings.Contains(log.String(), "the server deletes no registry file")
		if warned != (tc.want != "") || !strings.Contains(log.String(), tc.want) {
			t.Errorf("%s: log = %q, want %q", name, log.String(), tc.want)
		}
	}
}

var errSweepFailed = errors.New("a namespace failed")

// failedSweep is a sweep that deleted files and then ended with an error.
type failedSweep struct{}

func (failedSweep) Sweep(context.Context, durable.Claim) (sweep.Result, error) {
	var res sweep.Result

	res.Staged, res.Content = 2, 3

	return res, errSweepFailed
}

// TestFailedRegistrySweepCountsItsDeletes proves that the metrics hold the files
// that a run with an error deleted, and no time of a completed run.
func TestFailedRegistrySweepCountsItsDeletes(t *testing.T) {
	t.Parallel()

	var (
		s    Server
		step durable.StepContext
		out  strings.Builder
	)

	s.registrySweeper = failedSweep{}
	s.observed = metrics.NewServerMetrics("dev", time.Unix(1_800_000_000, 0))

	if _, err := s.registrySweepStep(t.Context(), step); !errors.Is(err, errSweepFailed) {
		t.Fatalf("step = %v, want the error of the run", err)
	}

	if err := s.observed.Write(&out); err != nil {
		t.Fatalf("write metrics: %v", err)
	}

	for _, want := range []string{
		`dustpan_registry_sweep_deleted_total{kind="staged"} 2`,
		`dustpan_registry_sweep_deleted_total{kind="content"} 3`,
	} {
		if !strings.Contains(out.String(), want+"\n") {
			t.Errorf("metrics do not hold %q", want)
		}
	}

	if strings.Contains(out.String(), "dustpan_registry_sweep_last_run_time_seconds 1") {
		t.Error("the metrics hold the time of a run that did not complete")
	}
}
