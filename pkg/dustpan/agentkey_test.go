package dustpan_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/secret"
)

func TestHMACKeyStartup(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	opts := fullServerOptions(t, p.st, p.blobs, p.authn)
	var previous []byte
	for range 2 {
		srv, err := dustpan.NewServer(opts...)
		if err != nil {
			t.Fatal(err)
		}
		if err = srv.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		sealed, err := p.st.ReadAgentHMACKey(t.Context())
		if err != nil || len(sealed) == 0 || previous != nil && !bytes.Equal(previous, sealed) {
			t.Fatal("missing or replaced key")
		}
		previous = sealed
		wantKeyCreations(t, listServer(t, p.st), 1)
	}
}

func TestHMACKeyDevStartup(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	var logs bytes.Buffer
	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithInstallationKind(installation.KindDev), dustpan.WithInstallationKindStore(p.st),
		dustpan.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for range 2 {
		srv, err := dustpan.NewServer(opts...)
		if err != nil {
			t.Fatal(err)
		}
		if err = srv.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err = p.st.ReadAgentHMACKey(t.Context()); !errors.Is(err, agent.ErrHMACKeyMissing) {
			t.Fatal("expected an absent dev key")
		}
		if _, err = p.st.GetInstallationKey(t.Context(), agent.HMACKeyID); !errors.Is(err, secret.ErrKeyNotFound) {
			t.Fatal("expected no wrapping key for the agent")
		}
		wantKeyCreations(t, listServer(t, p.st), 0)
		wantKeyLog(t, &logs, "level=INFO", "the dev server makes no agent HMAC key")
	}
}

// lockedKey returns a value with the length of a sealed key that starts with
// canary. No installation key opens it.
func lockedKey(canary []byte) []byte {
	return append(bytes.Clone(canary), bytes.Repeat([]byte("x"), agent.SealedHMACKeySize-len(canary))...)
}

// wantKeyLog checks for one line about the agent key, and empties logs.
func wantKeyLog(t *testing.T, logs *bytes.Buffer, parts ...string) {
	t.Helper()
	found := 0
	for line := range strings.Lines(logs.String()) {
		if !strings.Contains(line, "agent HMAC key") {
			continue
		}
		found++
		for _, part := range parts {
			if !strings.Contains(line, part) {
				t.Errorf("log line %q does not hold %q", line, part)
			}
		}
	}
	if found != 1 {
		t.Errorf("%d log lines about the agent key, want 1", found)
	}
	logs.Reset()
}

// TestHMACKeyMaintenanceStartup proves that a start in maintenance mode passes
// with a key that does not open, and that the log names the cause.
func TestHMACKeyMaintenanceStartup(t *testing.T) {
	t.Parallel()
	for _, kind := range []installation.Kind{installation.KindProduction, installation.KindDev} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			checkMaintenanceStart(t, kind)
		})
	}
}

func checkMaintenanceStart(t *testing.T, kind installation.Kind) {
	t.Helper()
	p := newPorts(t)
	canary := []byte("synthetic-value-for-maintenance")
	stored := lockedKey(canary)
	if err := p.st.CreateAgentHMACKey(t.Context(), stored, time.Unix(1730000000, 0)); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	srv, err := dustpan.NewServer(append(
		fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithInstallationKind(kind),
		dustpan.WithInstallationKindStore(p.st),
		dustpan.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	// The refused start makes the session key, which needs a start that
	// can write.
	if err = srv.Start(t.Context()); !errors.Is(err, agent.ErrHMACKeyOpen) {
		t.Fatalf("start = %v, want %v", err, agent.ErrHMACKeyOpen)
	}
	if err = p.st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	if err = srv.Start(t.Context()); err != nil {
		t.Fatalf("start in maintenance mode: %v", err)
	}
	if bytes.Contains(logs.Bytes(), canary) {
		t.Fatal("the log holds the stored value")
	}
	wantKeyLog(t, &logs, "level=ERROR", agent.ErrHMACKeyOpen.Error())
}

// noAgentKeys is a store without the agent ports. The two embedded types have
// ReadAgentHMACKey at one depth, so the method set of noAgentKeys holds none.
type noAgentKeys struct {
	*sqlite.Store
	hiddenKey
}

type hiddenKey struct{}

func (hiddenKey) ReadAgentHMACKey() {}

func TestHMACKeyCustomStore(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	var logs bytes.Buffer
	srv, err := dustpan.NewServer(append(
		fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithNamespaceStore(noAgentKeys{Store: p.st, hiddenKey: hiddenKey{}}),
		dustpan.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = p.st.ReadAgentHMACKey(t.Context()); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("expected no key")
	}
	wantKeyLog(t, &logs, "level=INFO", "the store keeps no agent HMAC key")
}

func TestHMACKeyStartupRefusal(t *testing.T) {
	t.Parallel()
	for _, kind := range []installation.Kind{installation.KindProduction, installation.KindDev} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			checkKeyRefusal(t, kind)
		})
	}
}

func checkKeyRefusal(t *testing.T, kind installation.Kind) {
	t.Helper()
	p := newPorts(t)
	canary := []byte("synthetic-value-for-startup")
	stored := lockedKey(canary)
	if err := p.st.CreateAgentHMACKey(t.Context(), stored, time.Unix(1730000000, 0)); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	opts := append(
		fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithInstallationKind(kind),
		dustpan.WithInstallationKindStore(p.st),
		dustpan.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
	)
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = srv.Start(t.Context()); err == nil || err.Error() != agent.ErrHMACKeyOpen.Error() {
			t.Fatalf("start = %v, want %v", err, agent.ErrHMACKeyOpen)
		}
		rec := serveOnce(t, srv.Handler(), http.MethodGet, "/api/agent/secrets")
		const want = `{"message":"` + startRefusalText + `","code":503,"errorCode":"maintenance.in-maintenance"}`
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != want+"\n" ||
			bytes.Contains(logs.Bytes(), canary) {
			t.Fatal("startup gate or redaction failed")
		}
		got, readErr := p.st.ReadAgentHMACKey(t.Context())
		if readErr != nil || !bytes.Equal(got, stored) {
			t.Fatal("key changed on failure")
		}
		// Only the initial fixture insert can have a creation entry.
		wantKeyCreations(t, listServer(t, p.st), 1)
	}
}

func TestHMACKeyAfterApproval(t *testing.T) {
	t.Parallel()
	st := openChainStore(t)
	ctx := t.Context()
	var logs bytes.Buffer
	pending := runChainServer(t, st, audit.ChainOff,
		dustpan.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	waitForRecord(t, st, func(rec audit.ChainRecord) bool { return rec.Pending })
	wantMaintenance(t, st, maintenance.StateMaintenance)
	wantWaitingChange(t, pending)
	if _, err := st.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("expected no key before approval")
	}
	approveAndWait(t, st, pending, audit.ChainStateOff)
	wantKeyLog(t, &logs, "level=WARN", "waits for a restart")
	if _, err := st.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("approval created a key")
	}
	runChainServer(t, st, audit.ChainOff)
	if key, err := st.ReadAgentHMACKey(ctx); err != nil || len(key) == 0 {
		t.Fatal("missing key after restart")
	}
	wantKeyCreations(t, listServer(t, st), 1)
}

func wantKeyCreations(t *testing.T, entries []audit.Entry, want int) {
	t.Helper()
	count := 0
	for i := range entries {
		if entries[i].Action == "agent:hmac-key:create" {
			count++
		}
	}
	if count != want {
		t.Fatalf("got %d key creation entries, want %d", count, want)
	}
}
