package postgres_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/objectcontext"
	"opendustpan.org/opendustpan/pkg/objectcontext/objectcontexttest"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// contextNamespace makes the namespace name in s and returns its fence.
func contextNamespace(t *testing.T, s *postgres.Store, name string) namespace.Fence {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                namespace.Name(name),
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}

	return ns.Fence()
}

// contextUnit makes the OpenTofu workspace with the ID u.ID, named like its
// ID, in the namespace of u: the unit is live in the inventory.
func contextUnit(t *testing.T, s *postgres.Store, u graph.Unit) {
	t.Helper()

	if err := createContextUnit(t, s, u); err != nil {
		t.Fatalf("create workspace %s: %v", u.ID, err)
	}
}

// ensureContextUnit is contextUnit for a unit that may be live already.
func ensureContextUnit(t *testing.T, s *postgres.Store, u graph.Unit) {
	t.Helper()

	if err := createContextUnit(t, s, u); err != nil && !errors.Is(err, workspace.ErrAlreadyExists) {
		t.Fatalf("create workspace %s: %v", u.ID, err)
	}
}

// createContextUnit makes the workspace of contextUnit and returns the error
// of its creation.
func createContextUnit(t *testing.T, s *postgres.Store, u graph.Unit) error {
	t.Helper()

	n, err := s.GetNamespace(t.Context(), u.Namespace)
	if err != nil {
		t.Fatalf("get namespace %s: %v", u.Namespace, err)
	}

	name, err := workspace.ParseName(u.ID)
	if err != nil {
		t.Fatalf("parse workspace name %q: %v", u.ID, err)
	}

	w := workspace.Workspace{
		NamespaceID: "",
		CreatedAt:   n.CreatedAt, UpdatedAt: n.CreatedAt,
		Lock:        workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
		LastRelease: workspace.NoRelease(),
		ID:          workspace.ID(u.ID),
		Ref:         workspace.Ref{Namespace: n.Name, Name: name},
		Overrides:   namespace.Overrides{Forced: false, Unlocked: false},
		Revision:    1, Origin: identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}

	return s.CreateWorkspace(t.Context(), w, n.Fence())
}

// contextPurge deletes the workspace with the ID u.ID and purges it at once,
// so the inventory holds the unit neither live nor deleted.
func contextPurge(t *testing.T, s *postgres.Store, u graph.Unit) {
	t.Helper()

	n, err := s.GetNamespace(t.Context(), u.Namespace)
	if err != nil {
		t.Fatalf("get namespace %s: %v", u.Namespace, err)
	}

	name, err := workspace.ParseName(u.ID)
	if err != nil {
		t.Fatalf("parse workspace name %q: %v", u.ID, err)
	}

	e := audit.Entry{
		At: n.CreatedAt, Namespace: n.Name, Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "workspace:delete", Object: u.Namespace.String() + "/" + u.ID, Version: "", ValuePath: "",
		ValueCount: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", PrevHash: "", Hash: "", Sequence: 0, Changes: nil,
		ObjectID: "", FenceVersion: 0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
	d := inventory.Deletion{Entry: e, PurgeAfter: e.At}
	ref := workspace.Ref{Namespace: n.Name, Name: name}

	if err = workspacetest.ForceDelete(t.Context(), s, ref, n.Fence(), d); err != nil {
		t.Fatalf("delete workspace %s: %v", u.ID, err)
	}

	if err = s.PurgeWorkspace(t.Context(), workspace.ID(u.ID), n.Fence(), time.Time{}, e); err != nil {
		t.Fatalf("purge workspace %s: %v", u.ID, err)
	}
}

// contextHarness returns the conformance harness over s.
func contextHarness(s *postgres.Store) objectcontexttest.Harness {
	return objectcontexttest.Harness{
		Store: s,
		Namespace: func(t *testing.T, name string) namespace.Fence {
			t.Helper()

			return contextNamespace(t, s, name)
		},
		Collection: func(t *testing.T, ns, name string) {
			t.Helper()

			n, err := s.GetNamespace(t.Context(), namespace.Name(ns))
			if err != nil {
				t.Fatalf("get namespace %s: %v", ns, err)
			}

			c := collection.Collection{
				CreatedAt: n.CreatedAt,
				ID:        ident.NewID("col-"),
				Ref:       collection.Ref{Namespace: n.Name, Name: collection.Name(name)},
			}
			e := audit.Entry{
				At: n.CreatedAt, Namespace: n.Name, Subject: "admin", IDPSubject: "", TokenID: "",
				Action: "collection:create", Object: ns + "/" + name, Version: "", ValuePath: "", ValueCount: nil,
				SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
				Outcome: audit.OutcomeSuccess, RequestID: "", PrevHash: "", Hash: "", Sequence: 0,
				Changes: nil, ObjectID: "", FenceVersion: 0,
				Reason:        "",
				PrincipalKind: "",
				JobID:         "",
				Origin:        nil,
			}

			if err := s.CreateCollection(t.Context(), c, n.Fence(), e); err != nil {
				t.Fatalf("create collection %s: %v", name, err)
			}
		},
		Unit: func(t *testing.T, u graph.Unit) {
			t.Helper()

			contextUnit(t, s, u)
		},
		Purge: func(t *testing.T, u graph.Unit) {
			t.Helper()

			contextPurge(t, s, u)
		},
		Audited: func(t *testing.T, ns string) []audit.Entry {
			t.Helper()

			listing, err := s.List(t.Context(), namespace.Name(ns), audit.Page{Size: audit.MaxPageSize, Before: 0})
			if err != nil {
				t.Fatalf("list audit: %v", err)
			}

			var out []audit.Entry

			for i := range listing.Entries {
				if listing.Entries[i].Action == "unit:set-context" {
					out = append(out, listing.Entries[i])
				}
			}

			slices.SortFunc(out, func(a, b audit.Entry) int { return int(a.Sequence - b.Sequence) })

			return out
		},
	}
}

func TestObjectContextConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	objectcontexttest.Run(t, func(t *testing.T) objectcontexttest.Harness {
		t.Helper()

		return contextHarness(open(t, base))
	})
}

// TestObjectContextOwnerRows checks that the owner rows equal the owners of
// the stored entries after each write.
func TestObjectContextOwnerRows(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	h := contextHarness(s)
	fence := h.Namespace(t, "acme")
	ref := objectcontext.UnitRef(graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-1"})

	contextUnit(t, s, ref.Unit)

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if err := conn.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("close: %v", err)
		}
	})

	for _, owners := range [][]string{{"group:a", "group:b"}, {"group:b"}, {"group:c", "group:c"}, nil} {
		p := objectcontext.Patch{Owners: &owners, Summary: nil, Runbook: nil, OnCall: nil, Links: nil}

		e := audit.Entry{
			At: time.UnixMilli(1_800_000_000_000).UTC(), Namespace: "acme", Subject: "user:ada", IDPSubject: "",
			TokenID: "", Action: "unit:set-context", Object: "unit:ws-1", Version: "", ValuePath: "",
			ValueCount: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
			Outcome: audit.OutcomeSuccess, RequestID: "", PrevHash: "", Hash: "", Sequence: 0, Changes: nil,
			ObjectID: "", FenceVersion: 0,
			Reason:        "",
			PrincipalKind: "",
			JobID:         "",
			Origin:        nil,
		}

		got, err := s.SetAPI(t.Context(), ref, p, "user:ada", fence, e)
		if err != nil {
			t.Fatalf("SetAPI %v: %v", owners, err)
		}

		want := objectcontext.OwnerSet(got.Fields)
		if rows := ownerRows(t, conn); !slices.Equal(rows, want) {
			t.Errorf("owner rows after %v = %v, want %v", owners, rows, want)
		}
	}
}

// ownerRows returns the owners in the owner index, sorted.
func ownerRows(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()

	rows, err := conn.Query(t.Context(), "SELECT owner FROM object_context_owners ORDER BY owner")
	if err != nil {
		t.Fatalf("select owner rows: %v", err)
	}

	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read owner rows: %v", err)
	}

	return owners
}

func TestObjectContextQueries(t *testing.T) {
	t.Parallel()
	var statements []string
	s, err := postgres.Open(t.Context(), isolatedURL(t, baseURL(t)), postgres.WithQueryTracer(pageTrace{}))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)
	ctx := context.WithValue(t.Context(), pageStatements{}, &statements)
	storetest.CheckContextQueries(ctx, t, contextHarness(s), &statements)
}

func TestObjectContextLookupScope(t *testing.T) {
	t.Parallel()
	s, err := postgres.Open(t.Context(), isolatedURL(t, baseURL(t)))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)
	storetest.CheckContextLookupScope(t.Context(), t, contextHarness(s))
}

func TestGraphOwners(t *testing.T) {
	t.Parallel()
	storetest.CheckGraphOwners(t, contextHarness(open(t, baseURL(t))))
}
