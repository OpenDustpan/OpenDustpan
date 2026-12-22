package dustpan_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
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
	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithInstallationKind(installation.KindDev), dustpan.WithInstallationKindStore(p.st))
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
	}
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
	if err := p.st.CreateAgentHMACKey(t.Context(), canary, time.Unix(1730000000, 0)); err != nil {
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
		if err = srv.Start(t.Context()); !errors.Is(err, agent.ErrHMACKey) {
			t.Fatal("unexpected startup result")
		}
		rec := serveOnce(t, srv.Handler(), http.MethodGet, "/api/agent/secrets")
		const want = `{"message":"` + startRefusalText + `","code":503,"errorCode":"maintenance.in-maintenance"}`
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != want+"\n" ||
			bytes.Contains(logs.Bytes(), canary) {
			t.Fatal("startup gate or redaction failed")
		}
		got, readErr := p.st.ReadAgentHMACKey(t.Context())
		if readErr != nil || !bytes.Equal(got, canary) {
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
	pending := runChainServer(t, st, audit.ChainOff)
	waitForRecord(t, st, func(rec audit.ChainRecord) bool { return rec.Pending })
	wantMaintenance(t, st, maintenance.StateMaintenance)
	wantWaitingChange(t, pending)
	if _, err := st.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("expected no key before approval")
	}
	approveAndWait(t, st, pending, audit.ChainStateOff)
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
	for _, entry := range entries {
		if entry.Action == "agent:hmac-key:create" {
			count++
		}
	}
	if count != want {
		t.Fatalf("got %d key creation entries, want %d", count, want)
	}
}
