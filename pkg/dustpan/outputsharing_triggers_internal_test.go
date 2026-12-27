package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// openJobReadStore opens a SQLite store and the settings of the job reads over
// it, as the server sets them.
func openJobReadStore(t *testing.T) *settings {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.jobStore = st.Jobs()
	cfg.inventoryReader = st
	cfg.triggerStore = st.Triggers()
	cfg.authorizer = identity.AdminOnly{}

	return cfg
}

// addTestJobReads runs addJobReads over cfg and returns the services.
func addTestJobReads(t *testing.T, cfg *settings) (*services, error) {
	t.Helper()

	collections, err := newCollectionService(cfg)
	if err != nil || collections == nil {
		t.Fatalf("collection service: %v, %v", collections, err)
	}

	var svc services
	svc.collections = collections

	return &svc, svc.addJobReads(cfg)
}

// TestJobReadsCheckTriggers proves that the server wires the saver check of
// trigger jobs into the output reads of jobs over the built-in store.
func TestJobReadsCheckTriggers(t *testing.T) {
	t.Parallel()

	cfg := openJobReadStore(t)

	svc, err := addTestJobReads(t, cfg)
	if err != nil {
		t.Fatalf("addJobReads = %v", err)
	}

	if svc.jobReads == nil || !svc.jobReads.ChecksTriggers() {
		t.Fatal("the job reads do not check the saver of a trigger job")
	}
}

// TestJobReadsWithoutTriggerStore checks that a server with no trigger store
// has no saver check: no job has a trigger.
func TestJobReadsWithoutTriggerStore(t *testing.T) {
	t.Parallel()

	cfg := openJobReadStore(t)
	cfg.triggerStore = nil

	svc, err := addTestJobReads(t, cfg)
	if err != nil {
		t.Fatalf("addJobReads = %v", err)
	}

	if svc.jobReads == nil || svc.jobReads.ChecksTriggers() {
		t.Fatal("want job reads with no saver check")
	}
}

// TestTriggerReadCheckNeedsPorts checks that a trigger store without
// principal records or an authorizer is an error, not a silent fallback.
func TestTriggerReadCheckNeedsPorts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(cfg *settings)
	}{
		{"no principal records", func(cfg *settings) {
			cfg.namespaceStore = struct{ namespace.Store }{Store: cfg.namespaceStore}
		}},
		{"no authorizer", func(cfg *settings) { cfg.authorizer = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := openJobReadStore(t)
			tc.change(cfg)

			check, err := newTriggerReadCheck(cfg)
			if !errors.Is(err, errTriggerReadPorts) || check != nil {
				t.Fatalf("newTriggerReadCheck = %v, %v, want errTriggerReadPorts", check, err)
			}
		})
	}
}
