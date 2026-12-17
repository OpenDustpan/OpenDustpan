package dustpan_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// noEntries is a namespace store that appends the entries of @server and no
// entry of a namespace. The embedded interfaces hide every other method of the
// store, so the type does not implement audit.Store.
type noEntries struct {
	namespace.Store
	audit.ServerStore
}

// noServerEntries is a namespace store that appends the entries of the
// namespaces and none of @server.
type noServerEntries struct {
	namespace.Store
	auditEntries
}

// auditEntries names audit.Store, so that noServerEntries can embed it next to
// namespace.Store.
type auditEntries = audit.Store

// TestNewServerNeedsAuditStores proves that NewServer fails closed. Every
// refusal and every override writes an audit entry, so a namespace store that
// keeps no entries cannot serve any adapter. Each case checks the text of
// checkAuditStores, so that a removed check fails the test and a later error
// that names the same interface does not hide it.
func TestNewServerNeedsAuditStores(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		wrap  func(st *sqlite.Store) namespace.Store
		wants string
	}{
		{
			name:  "no audit.Store, for the refusals of the OpenTofu, Pulumi, inventory, jobs, runner and context adapters",
			wrap:  func(st *sqlite.Store) namespace.Store { return noEntries{Store: st, ServerStore: st} },
			wants: "audit.Store, for the entries of refusals and overrides",
		},
		{
			name:  "no audit.ServerStore, for the installation API and the temporary administrators",
			wrap:  func(st *sqlite.Store) namespace.Store { return noServerEntries{Store: st, auditEntries: st} },
			wants: "audit.ServerStore, for the entries of the installation scope",
		},
		{
			name:  "neither",
			wrap:  func(st *sqlite.Store) namespace.Store { return bareNamespaceStore{st} },
			wants: "audit.Store, for the entries of refusals and overrides",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st, blobs, authn := requireServerPorts(t)
			opts := append(fullServerOptions(t, st, blobs, authn), dustpan.WithNamespaceStore(tt.wrap(st)))

			_, err := dustpan.NewServer(opts...)
			if !errors.Is(err, dustpan.ErrMissingOption) {
				t.Fatalf("NewServer with %s: err = %v, want ErrMissingOption", tt.name, err)
			}

			if !strings.Contains(err.Error(), tt.wants) {
				t.Fatalf("err = %q, want it to name %s", err, tt.wants)
			}
		})
	}
}

// probeChainStore answers ChainRecord with record and err. With wait set, it
// waits until the probe deadline passed and then answers record without an
// error, as a store adapter that ignores the context can do.
type probeChainStore struct {
	audit.ChainStore

	record  audit.ChainRecord
	err     error
	wait    bool
	reads   atomic.Int32
	bounded atomic.Bool
}

func (s *probeChainStore) ChainRecord(ctx context.Context) (audit.ChainRecord, error) {
	s.reads.Add(1)
	_, bounded := ctx.Deadline()
	s.bounded.Store(bounded)
	if s.wait {
		<-ctx.Done()
	}

	return s.record, s.err
}

// errChainReadCanary is the read failure of the chain store. A probe body
// must never hold its text.
var errChainReadCanary = errors.New("chain-read-canary-must-not-leak")

// TestReadinessReflectsSinkLagAndChainGate keeps a healthy record in the cache
// of the chain gate while the shared store changes. Only a fresh read of the
// store decides the probe. The body names the check only, never the reason or
// the stored state.
func TestReadinessReflectsSinkLagAndChainGate(t *testing.T) {
	t.Parallel()

	const chainGate = `"failed":["chain-gate"]`

	for _, row := range []struct {
		name     string
		state    audit.ChainState
		pending  bool
		err      error
		wait     bool
		want     int
		fragment string
	}{
		{"read failure", audit.ChainStateOn, false, errChainReadCanary, false, http.StatusServiceUnavailable, chainGate},
		{"valid record after the deadline", audit.ChainStateOn, false, nil, true, http.StatusServiceUnavailable, chainGate},
		{"invalid state", "invalid-private-state", true, nil, false, http.StatusServiceUnavailable, chainGate},
		{"missing state", "", false, nil, false, http.StatusServiceUnavailable, chainGate},
		{"mismatch", audit.ChainStateOff, false, nil, false, http.StatusServiceUnavailable, chainGate},
		{"approval", audit.ChainStateOff, true, nil, false, http.StatusOK, `"audit-chain":"waiting"`},
		{"recovery", audit.ChainStateOn, false, nil, false, http.StatusOK, `"audit-chain":"admits"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			for _, path := range []string{"/health/ready", "/health/ready/api"} {
				store := new(probeChainStore)
				store.record.State, store.record.Pending = row.state, row.pending
				store.err, store.wait = row.err, row.wait

				code, body := serveChainProbe(t, store, path)
				if code != row.want || !strings.Contains(body, row.fragment) {
					t.Errorf("%s: got %d %s, want %d with %s", path, code, body, row.want, row.fragment)
				}
				if store.reads.Load() != 1 || !store.bounded.Load() {
					t.Errorf("%s: reads = %d, bounded = %t", path, store.reads.Load(), store.bounded.Load())
				}
			}
		})
	}
}

// serveChainProbe serves one probe at path for an api component whose chain
// reads store, and returns the status and the body. It fails the test when
// the body holds the read error, the stored state or a reason.
func serveChainProbe(t *testing.T, store *probeChainStore, path string) (int, string) {
	t.Helper()

	probes := dustpan.NewChainReadiness(t, store, 50*time.Millisecond, slog.New(slog.DiscardHandler))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	rec := httptest.NewRecorder()

	if path == "/health/ready" {
		probes.ServeAll(rec, req)
	} else {
		req.SetPathValue("component", "api")
		probes.ServeOne(rec, req)
	}

	body := rec.Body.String()
	for _, secret := range []string{errChainReadCanary.Error(), "invalid-private-state", "reason"} {
		if strings.Contains(body, secret) {
			t.Errorf("%s: body %s holds %q", path, body, secret)
		}
	}

	return rec.Code, body
}
