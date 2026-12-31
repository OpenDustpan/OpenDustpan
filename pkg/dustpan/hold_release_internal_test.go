package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

func holdSettings(t *testing.T, st *BuiltinStore) *settings {
	t.Helper()
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultSettings()
	WithInstallation("test")(cfg)
	WithBlobStore(blobs)(cfg)
	WithSecretWrapper(wrapper)(cfg)
	WithBuiltinStore(st)(cfg)
	if err := applyBuiltinStore(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.authorizer = identity.AdminOnly{}
	return cfg
}

func TestHoldReleaseConstruction(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		checkHoldConstructor(t, holdSettings(t, openSQLiteForJobTokens(t)))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		checkHoldConstructor(t, holdSettings(t, openPostgresForJobTokens(t)))
	})
}

func checkHoldConstructor(t *testing.T, cfg *settings) {
	t.Helper()
	svc, err := newServices(cfg, nil, cfg.authorizer)
	if err != nil {
		t.Fatal(err)
	}
	release, err := newHoldReleaseService(svc.holdRelease)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := svc.namespaces.Create(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	unit, err := identity.UnitObject(stack.InventoryTool, "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	var in changehold.Release
	in.Principal.Subject, in.Principal.Kind = "user:al", identity.KindPerson
	in.Fence, in.Unit = ns.Fence(), unit.WithUnitID("stk-a")
	in.By.RequestID = "refused-release"
	if denial := release.Release(t.Context(), &in); !errors.Is(denial, identity.ErrDenied) {
		t.Fatalf("denied release: %v", denial)
	}
	entries, err := auditStoreOf(cfg)
	if err != nil {
		t.Fatal(err)
	}
	page, err := entries.List(t.Context(), "acme", audit.Page{Size: 1, Before: 0})
	if err != nil || len(page.Entries) == 0 || page.Entries[0].RequestID != in.By.RequestID {
		t.Fatalf("missing release denial: %v", err)
	}
}

func TestHoldReleaseRequiresOneStore(t *testing.T) {
	t.Parallel()
	other := holdSettings(t, openSQLiteForJobTokens(t))
	cases := map[string]func(*settings){
		"workspace":  WithWorkspaceStore(other.workspaceStore),
		"state":      WithStateStore(other.stateStore),
		"stack":      WithStackStore(other.stackStore),
		"update":     WithUpdateStore(other.updateStore),
		"checkpoint": WithCheckpointStore(other.checkpointStore),
		"event":      WithEventStore(other.eventStore),
		"namespace":  WithNamespaceStore(other.namespaceStore),
		"inventory":  WithInventoryReader(other.inventoryReader),
		"keys":       WithSecretKeyStore(other.secretKeys),
		"jobs":       WithJobStore(other.jobStore),
		"allowlist":  WithIPAllowlistStore(other.ipAllowlists.store),
		"custom":     func(cfg *settings) { cfg.builtinStore.handle = nil },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := holdSettings(t, openSQLiteForJobTokens(t))
			set(cfg)
			svc, err := newServices(cfg, nil, cfg.authorizer)
			if err != nil {
				t.Fatal(err)
			}
			release, err := newHoldReleaseService(svc.holdRelease)
			if release != nil || !errors.Is(err, changeholdsvc.ErrMissingDependency) {
				t.Fatalf("mixed stores: %v", err)
			}
		})
	}
}

func TestHoldReleaseNeedsAuthorityAndJournal(t *testing.T) {
	t.Parallel()
	cfg := holdSettings(t, openSQLiteForJobTokens(t))
	svc, err := newServices(cfg, nil, cfg.authorizer)
	if err != nil {
		t.Fatal(err)
	}
	if svc.holdRelease == nil {
		t.Fatal("missing built-in release inputs")
	}
	noAuth := *svc.holdRelease
	noAuth.authorizer = nil
	noJournal := *svc.holdRelease
	writer := *noJournal.writer
	writer.Journal = nil
	noJournal.writer = &writer
	for _, in := range []*holdReleaseInputs{&noAuth, &noJournal} {
		release, err := newHoldReleaseService(in)
		if release != nil || !errors.Is(err, changeholdsvc.ErrMissingDependency) {
			t.Fatalf("incomplete service: %v", err)
		}
	}
}
