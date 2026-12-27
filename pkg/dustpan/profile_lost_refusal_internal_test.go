package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// noEntriesStore is a namespace store that keeps no audit entry.
type noEntriesStore struct{ *sqlite.Store }

func (noEntriesStore) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errAuditDown
}

// TestProfileServiceCountsALostRefusal proves the wiring of newProfileService: a
// refused create whose audit entry is lost adds one to the audit append failure
// counter of the server, and the caller gets the refusal.
func TestProfileServiceCountsALostRefusal(t *testing.T) {
	t.Parallel()

	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	namespaces, err := namespace.NewService(namespace.Config{Store: store, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	if _, err = namespaces.Create(t.Context(), "acme"); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	observed := metrics.NewServerMetrics("test", time.Unix(1_700_000_000, 0))

	profiles, err := newProfileService(profileInputs{
		store: store.Profiles(), openSessions: store.ProfileSessions(), entries: noEntriesStore{Store: store},
		namespaces: namespaces, sealer: struct{ profile.Sealer }{Sealer: nil}, authenticator: nil,
		authorizer: allowAllAuthorizer{}, addressGate: nil, sessions: nil, policies: nil, idempotency: nil,
		denialLimiter: nil, onFailure: observed.IncAuditAppendFailure, logger: slog.New(slog.DiscardHandler),
		now: nil, retention: 0, fresh: nil, notifier: nil, units: nil, deletedUnits: nil,
	})
	if err != nil {
		t.Fatalf("profile service: %v", err)
	}

	var principal identity.Principal

	principal.Subject = "admin"

	caller := profile.Actor{Principal: principal, By: profilePurgeEntry()}

	_, _, err = profiles.Create(t.Context(), &caller, "acme", profile.NewProfile{
		Name: "app", Document: []byte("schemaVersion: 1\nimports: [{ profile: a, merge: false }]\n"), Reason: "",
	})
	if !errors.Is(err, profile.ErrInvalid) || errors.Is(err, errAuditDown) {
		t.Errorf("create = %v, want only the refusal", err)
	}

	var text strings.Builder
	if err = observed.Registry().Write(&text); err != nil {
		t.Fatalf("write the metrics: %v", err)
	}

	if !strings.Contains(text.String(), "dustpan_audit_append_failures_total 1") {
		t.Errorf("metrics = %q, want dustpan_audit_append_failures_total 1", text.String())
	}
}
