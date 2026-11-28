package dustpan

import (
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestPasskeyGuardWithoutGrantsRefusesEveryCaller checks that, without an
// access service, the rotation guard refuses an administrator too: the
// rotation fails closed and does not fall back to a rule that no grant shows.
func TestPasskeyGuardWithoutGrantsRefusesEveryCaller(t *testing.T) {
	t.Parallel()

	guard := noGrantsGuard{}

	admin := identity.Principal{
		Subject: "admin", DisplayName: "admin", Admin: true, TokenID: "",
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: identity.CredentialSession, JobID: "",
	}

	err := guard.CheckPrincipalGrants(t.Context(), admin, "prn-bg-1")
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("principal check of an administrator without grants = %v, want identity.ErrDenied", err)
	}

	err = guard.CheckGroupGrants(t.Context(), admin, "grp-1", "", principal.GroupChangeAddMember)
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("group check of an administrator without grants = %v, want identity.ErrDenied", err)
	}
}

// TestNewServerExtrasWithoutAccessRefusesRotation proves that newServerExtras
// with no access service wires the rotation to refuse even an administrator:
// removing the nil-access fallback would wire AdminOnlyGuard and let the
// administrator pass the reach check, so this test calls newServerExtras and
// rotates through its passkey service.
func TestNewServerExtrasWithoutAccessRefusesRotation(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	principals, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: st, Guard: principal.AdminOnlyGuard{}, Namespaces: nil, Tokens: nil,
		GroupReach: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.publicURL = "https://dustpan.example.com"
	cfg.logger = slog.New(slog.DiscardHandler)
	cfg.now = time.Now

	// The test wires only the rotation guard; every service stays nil.
	var noServices services

	deps := installationDeps{
		services: noServices, backups: nil, maint: nil, observed: nil, chain: nil, policies: nil, signIn: nil,
	}

	extras, err := newServerExtras(cfg, deps, principals)
	if err != nil {
		t.Fatalf("newServerExtras without access: %v", err)
	}

	if extras.passkeys == nil {
		t.Fatal("passkey service without access = nil, want a service that refuses")
	}

	at := time.Date(2026, time.November, 28, 22, 0, 0, 0, time.UTC)
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-bg-1",
		Subject: "break-glass:recovery", DisplayName: "Recovery", Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}

	if err := st.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(p.ID))); err != nil {
		t.Fatalf("create break-glass account: %v", err)
	}

	admin := identity.Principal{
		Subject: "admin", DisplayName: "admin", Admin: true, TokenID: "",
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: identity.CredentialSession, JobID: "",
	}

	actor := &mfasvc.Actor{
		Entry: audit.Entry{
			At: at, Namespace: audit.ServerScope, Subject: "admin", IDPSubject: "", TokenID: "",
			Action: "test", Object: "x", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
			SourceIP: "192.0.2.1", UserAgent: "dustpan-test", Channel: audit.ChannelAPI, Kind: audit.KindChange,
			Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
			FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
		},
		PrincipalID: "prn-admin",
		SessionID:   "ses-admin",
		Caller:      admin,
		SignedInAt:  at,
		Fresh:       true,
	}

	next := mfa.Passkey{
		CreatedAt: time.Time{}, LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-next",
		PersonID: "prn-bg-1", Name: "next-key", CredentialID: []byte("credential-next"),
		PublicKey: []byte("cose-key"), Transports: nil, AAGUID: [16]byte{}, SignCount: 0,
		BackupEligible: false,
	}

	if err := extras.passkeys.RotatePasskey(t.Context(), actor, p.ID, "pky-old", next); !errors.Is(
		err, identity.ErrDenied,
	) {
		t.Fatalf("rotate through newServerExtras without access = %v, want identity.ErrDenied", err)
	}
}
