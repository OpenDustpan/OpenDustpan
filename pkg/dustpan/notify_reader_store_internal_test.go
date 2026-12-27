package dustpan

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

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

		st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
		if err != nil {
			t.Fatalf("open the SQLite store: %v", err)
		}

		t.Cleanup(func() {
			if closeErr := st.Close(); closeErr != nil {
				t.Errorf("close: %v", closeErr)
			}
		})

		checkReaderByStableID(t, st, st.SettingStore())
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

		checkReaderByStableID(t, st, st.SettingStore())
	})
}

const readerStoreID = "prn-readerreaderreader001"

type readerStore interface {
	stubStores
	stack.Store
	inventory.Reader
	audit.Store
}

func checkReaderByStableID(t *testing.T, st readerStore, settingsStore setting.Store) {
	t.Helper()

	const (
		stableID = readerStoreID
		subject  = "ada"
	)

	ctx := t.Context()

	namespaces, err := namespace.NewService(namespace.Config{
		Store: st, Now: func() time.Time { return time.Unix(1, 0) }, Installation: "test-region",
	})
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
		units:      nil,
		principals: principals, namespaces: namespaces,
		authz: stubAuthz{allow: map[string]bool{
			subject + "|" + notify.ActionRead + "|" + "acme":                                true,
			subject + "|" + string(identity.ActionUnitRead) + "|" + "opentofu:acme/network": true,
			subject + "|" + string(identity.ActionJobRead) + "|" + "opentofu:acme/network":  true,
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

	t.Run("delayed notification", func(t *testing.T) {
		checkDelayedStore(t, st, namespaces, ns, settingsStore)
	})
}

func checkDelayedStore(
	t *testing.T, st readerStore, namespaces *namespace.Service, ns namespace.Namespace,
	settingsStore setting.Store,
) {
	t.Helper()
	const sourceID = "stk-source-canary"
	const id = readerStoreID
	target := seedStack(t, st, ns, "app/target-canary", delayedTarget)
	source := seedStack(t, st, ns, "app/source-canary", sourceID)
	n := readerNotification(notify.NewNamespaceScope(ns.ID, ns.Name), target.String())
	n.Type, n.ObjectID = delayedType, target.UnitID()
	n.Attributes = map[string]string{sourceKey: source.UnitID(), "extra": "metadata-canary"}
	at := time.Unix(2, 0)
	cfg := defaultSettings()
	cfg.logger = slog.New(slog.DiscardHandler)
	cfg.namespaceStore, cfg.inventoryReader = st, st
	WithSettings(settingsStore, access.SettingDeclarations(), nil)(cfg)
	cfg.now = func() time.Time { return at }
	grants := wireAccess(t, cfg)
	ctx := t.Context()
	var admin identity.Principal
	admin.Subject, admin.Admin = "admin", true
	role, err := grants.CreateRole(ctx, storetest.ServerChange(at, "role:read"), admin, access.RoleInput{
		Name:        "read-scope",
		Description: "Read the namespace.",
		Actions:     []identity.Action{identity.ActionNamespaceRead},
	})
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	grant := func(o identity.Object, roleID string) access.Grant {
		g, grantErr := grants.Grant(ctx, nsChange(at, ns.Name, "grant:ada"), admin, access.GrantInput{
			ExpiresAt: nil, Object: o, Role: roleID, Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
		})
		if grantErr != nil {
			t.Fatalf("grant: %v", grantErr)
		}
		return g
	}
	grant(identity.NamespaceObject(ns.Name), role.ID)
	grant(target, access.RoleViewer)
	sourceGrant := grant(source, access.RoleViewer)

	var svc services
	svc.namespaces, svc.access = namespaces, grants
	r, built, err := productionNotifyReader(cfg, svc, notifyWiringMetrics())
	if err != nil || !built || r == nil {
		t.Fatalf("production reader = %v, %v", built, err)
	}
	recipients, err := notify.Readers(ctx, n, []string{id}, r)
	if err != nil || len(recipients) != 1 || recipients[0] != id {
		t.Fatalf("recipients = %v, %v", recipients, err)
	}
	_, err = grants.Revoke(ctx, nsChange(at, ns.Name, "grant:ada"), admin, source, sourceGrant.ID)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	checkDelayedRefusal(t, st, r, n)
}

func checkDelayedRefusal(t *testing.T, st audit.Store, r notify.Reader, n notify.Notification) {
	t.Helper()
	ctx := t.Context()
	before, err := st.List(ctx, n.Scope.Name(), audit.Page{Size: 10, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	recipients, err := notify.Readers(ctx, n, []string{readerStoreID}, r)
	if err != nil || len(recipients) != 0 {
		t.Fatalf("recipients after refusal = %v, %v", recipients, err)
	}
	log, err := st.List(ctx, n.Scope.Name(), audit.Page{Size: 10, Before: 0})
	if err != nil || len(log.Entries) != len(before.Entries)+1 {
		t.Fatalf("audit = %+v, %v", log, err)
	}
	checkDelayedEntry(t, log.Entries[0])
}

func checkDelayedEntry(t *testing.T, e audit.Entry) {
	t.Helper()
	if e.Namespace != "acme" || e.Subject != "ada" || e.Action != string(identity.ActionUnitRead) ||
		e.Object != "acme" ||
		e.Outcome != audit.OutcomeDenied || e.Reason != reasonNoGrant ||
		strings.Contains(fmt.Sprintf("%+v", e), "canary") {
		t.Fatalf("denial = %+v", e)
	}
}
