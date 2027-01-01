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

// TestProfileServiceCountsALostRefusal proves the wiring of sharedProfileService: a
// refused create whose audit entry is lost adds one to the audit append failure
// counter of the server, and the caller gets the audit fault.
func TestProfileServiceCountsALostRefusal(t *testing.T) {
	t.Parallel()

	store, namespaces := lostEntryStore(t)
	observed := metrics.NewServerMetrics("test", time.Unix(1_700_000_000, 0))

	var (
		svc services
		cfg settings
	)

	svc.namespaces = namespaces
	cfg.profiles.store, cfg.profiles.sessions = store.Profiles(), store.ProfileSessions()
	cfg.profiles.attachments = store.ProfileAttachments()
	cfg.namespaceStore, cfg.authorizer = noEntriesStore{Store: store}, allowAllAuthorizer{}
	cfg.logger, cfg.softDeleteRetention = slog.New(slog.DiscardHandler), time.Hour
	cfg.now, cfg.observed = lostEntryTime, observed

	profiles, err := sharedProfileService(svc, &cfg)
	if err != nil {
		t.Fatalf("profile service: %v", err)
	}

	caller := lostEntryCaller()

	_, _, err = profiles.Create(t.Context(), &caller, "acme", profile.NewProfile{
		Name: "app", Document: []byte("schemaVersion: 1\nimports: [{ profile: a, merge: false }]\n"), Reason: "",
	})
	if errors.Is(err, profile.ErrInvalid) || !errors.Is(err, errAuditDown) {
		t.Errorf("create = %v, want only the audit fault", err)
	}

	wantOneLostEntry(t, observed)
}

// TestProfilePurgerCountsALostDenial proves the same for the wiring of the purge: a
// denied purge whose audit entry is lost adds one to the counter.
func TestProfilePurgerCountsALostDenial(t *testing.T) {
	t.Parallel()

	store, namespaces := lostEntryStore(t)
	observed := metrics.NewServerMetrics("test", time.Unix(1_700_000_000, 0))

	profiles, err := newProfileService(lostEntryInputs(store, namespaces, store, observed))
	if err != nil {
		t.Fatalf("profile service: %v", err)
	}

	caller := lostEntryCaller()

	p, _, err := profiles.Create(t.Context(), &caller, "acme", profile.NewProfile{
		Name: "app", Document: []byte("schemaVersion: 1\n"), Reason: "",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	err = profiles.Delete(t.Context(), &caller, profile.Target{Namespace: "acme", Ref: profile.RefByID(p.ID)},
		profile.Removal{IfLatest: 0, Reason: ""})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}

	var (
		svc services
		cfg settings
	)

	svc.namespaces = namespaces
	cfg.profiles.store, cfg.profiles.sessions = store.Profiles(), store.ProfileSessions()
	cfg.namespaceStore, cfg.authorizer = noEntriesStore{Store: store}, denyAllAuthorizer{}
	cfg.logger, cfg.softDeleteRetention = slog.New(slog.DiscardHandler), time.Hour
	cfg.now = func() time.Time { return lostEntryTime().Add(48 * time.Hour) }

	purger, err := newProfilePurger(svc, &cfg, observed.IncAuditAppendFailure)
	if err != nil {
		t.Fatalf("purger: %v", err)
	}

	if _, err = purger.run(t.Context()); !errors.Is(err, errAuditDown) {
		t.Errorf("run = %v, want the fault of the entry", err)
	}

	wantOneLostEntry(t, observed)
}

// lostEntryTime is the clock of the profile service of these tests.
func lostEntryTime() time.Time { return time.Unix(1_700_000_000, 0).UTC() }

// lostEntryCaller is the administrator of these tests.
func lostEntryCaller() profile.Actor {
	var principal identity.Principal

	principal.Subject = "admin"

	return profile.Actor{Principal: principal, By: profilePurgeEntry()}
}

// lostEntryStore returns a store with the namespace acme.
func lostEntryStore(t *testing.T) (*sqlite.Store, *namespace.Service) {
	t.Helper()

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

	return store, namespaces
}

// lostEntryInputs are the inputs of a profile service that writes its audit
// entries to entries.
func lostEntryInputs(
	store *sqlite.Store, namespaces *namespace.Service, entries namespace.Store, observed *metrics.ServerMetrics,
) profileInputs {
	return profileInputs{
		store: store.Profiles(), openSessions: store.ProfileSessions(),
		attachments: store.ProfileAttachments(), entries: entries,
		namespaces: namespaces, sealer: struct{ profile.Sealer }{Sealer: nil}, authenticator: nil,
		authorizer: allowAllAuthorizer{}, addressGate: nil, sessions: nil, policies: nil, idempotency: nil,
		denialLimiter: nil, onFailure: observed.IncAuditAppendFailure, logger: slog.New(slog.DiscardHandler),
		now: lostEntryTime, retention: time.Hour, fresh: nil, notifier: nil, units: nil, deletedUnits: nil,
		profiles: nil,
	}
}

// wantOneLostEntry checks that the counter of the server is 1.
func wantOneLostEntry(t *testing.T, observed *metrics.ServerMetrics) {
	t.Helper()

	var text strings.Builder
	if err := observed.Registry().Write(&text); err != nil {
		t.Fatalf("write the metrics: %v", err)
	}

	if !strings.Contains(text.String(), "dustpan_audit_append_failures_total 1") {
		t.Errorf("metrics = %q, want dustpan_audit_append_failures_total 1", text.String())
	}
}
