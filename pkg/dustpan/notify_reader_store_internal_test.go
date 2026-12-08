package dustpan

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// readerStore is what the reader test needs of a real store: the namespace
// store of the namespace service and the principal store.
type readerStore interface {
	namespace.Store
	principal.Store
}

// TestReaderReadsThePrincipalByItsStableID proves, over a real store, that the
// Reader finds the principal by its stable ID and not by its subject: a
// subscription keeps the ID as its creator, and the ID differs from the
// subject. The subject is refused as an unknown principal. Layer: the Reader
// and the principal store, in SQLite and in PostgreSQL. Store the subject in
// place of the ID and the dispatcher sends nothing: the first check fails.
func TestReaderReadsThePrincipalByItsStableID(t *testing.T) {
	t.Parallel()

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()

		st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
		if err != nil {
			t.Fatalf("open the SQLite store: %v", err)
		}

		t.Cleanup(func() {
			if closeErr := st.Close(); closeErr != nil {
				t.Errorf("close: %v", closeErr)
			}
		})

		checkReaderByStableID(t, st)
	})

	t.Run("postgres", func(t *testing.T) {
		t.Parallel()

		base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL case")
		}

		st, err := postgres.Open(t.Context(), freshPostgresSchemaURL(t, base))
		if err != nil {
			t.Fatalf("open the PostgreSQL store: %v", err)
		}

		t.Cleanup(st.Close)

		checkReaderByStableID(t, st)
	})
}

func checkReaderByStableID(t *testing.T, st readerStore) {
	t.Helper()

	const (
		stableID = "prn-readerreaderreader001"
		subject  = "ada"
	)

	ctx := t.Context()

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	ns, err := namespaces.Create(ctx, "acme")
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	err = st.CreatePrincipal(ctx, principal.Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), ID: stableID, Subject: subject, DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
		DisabledAt: time.Time{},
	}, storetest.ServerChange(time.Unix(0, 0), "principal:"+stableID))
	if err != nil {
		t.Fatalf("create principal: %v", err)
	}

	cfg := defaultSettings()
	cfg.namespaceStore = st

	principals, err := newPrincipalService(cfg, nil)
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	denials := &stubDenials{entries: nil, err: nil}
	reader := &notifyReader{
		principals: principals, namespaces: namespaces,
		authz: stubAuthz{allow: map[string]bool{
			subject + "|" + notify.ActionRead + "|" + "acme":                                true,
			subject + "|" + string(identity.ActionUnitRead) + "|" + "opentofu:acme/network": true,
		}, err: nil},
		denials: denials,
	}

	n := readerNotification(notify.NewNamespaceScope(ns.ID, ns.Name), "opentofu:acme/network")

	if ok, err := reader.CanRead(ctx, stableID, n); err != nil || !ok {
		t.Fatalf(
			"CanRead by the stable ID = %v, %v (denials %+v); want true: the principal is stored by its ID",
			ok,
			err,
			denials.entries,
		)
	}

	if len(denials.entries) != 0 {
		t.Fatalf("denial entries after the allowed read = %d, want none", len(denials.entries))
	}

	if ok, err := reader.CanRead(ctx, subject, n); err != nil || ok {
		t.Fatalf("CanRead by the subject = %v, %v; want false and no error: a subject is no stable ID", ok, err)
	}

	if len(denials.entries) != 1 {
		t.Fatalf("denial entries after the read by the subject = %d, want one", len(denials.entries))
	}
}
