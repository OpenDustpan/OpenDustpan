package postgres_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/unitsettings/unitsettingstest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// unitSettingsHarness returns a harness over a fresh store. The namespaces it
// makes have failover version 1.
func unitSettingsHarness(base string) unitsettingstest.Factory {
	return func(t *testing.T) unitsettingstest.Harness {
		t.Helper()

		return newUnitSettingsHarness(t, openURL(t, isolatedURL(t, base)))
	}
}

func newUnitSettingsHarness(t *testing.T, s *postgres.Store) unitsettingstest.Harness {
	t.Helper()

	return unitsettingstest.Harness{
		Store:   s.UnitSettings(),
		Records: s.Idempotency(idempotencytest.TestWrapper(t, 1)),
		Namespace: func(t *testing.T, name string) namespace.Fence {
			t.Helper()

			return ensureNamespace(t, s, namespace.Name(name))
		},
		Unit: func(t *testing.T, ns, tool, name string) identity.Object {
			t.Helper()

			return makeUnit(t, s, ns, tool, name)
		},
		Audit: func(t *testing.T, ns string) []audit.Entry {
			t.Helper()

			return allAuditEntries(t, s, namespace.Name(ns))
		},
		Attach: func(t *testing.T, fence namespace.Fence, obj identity.Object, name string) string {
			t.Helper()

			var stores profiletest.Store

			stores.Profiles, stores.Attachments = s.Profiles(), s.ProfileAttachments()

			return profiletest.AttachNew(t, stores, fence, obj, name)
		},
		Collection: func(t *testing.T, ns, name string) identity.Object {
			t.Helper()

			return makeSettingsCollection(t, s, ns, name)
		},
		Move: func(t *testing.T, unit, c identity.Object) {
			t.Helper()

			moveSettingsUnit(t, s, unit, c)
		},
		DeleteCollection: func(t *testing.T, c identity.Object) {
			t.Helper()

			ref := collection.Ref{Namespace: c.Namespace(), Name: collection.Name(c.CollectionName())}
			fence := ensureNamespace(t, s, c.Namespace())

			if err := s.DeleteCollection(t.Context(), ref, fence, settingsEntry(c.Namespace())); err != nil {
				t.Fatalf("delete collection: %v", err)
			}
		},
	}
}

// settingsEntry is the audit entry of a write of a collection by the harness.
func settingsEntry(ns namespace.Name) audit.Entry {
	return audit.Entry{
		At: time.UnixMilli(1_700_000_050_000).UTC(), Namespace: ns, Subject: "user:ada", IDPSubject: "",
		TokenID: "", Action: "collection:update", Object: ns.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 1, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// makeSettingsCollection creates the collection name and returns its reference with the
// stable ID set.
func makeSettingsCollection(t *testing.T, s *postgres.Store, ns, name string) identity.Object {
	t.Helper()

	fence := ensureNamespace(t, s, namespace.Name(ns))
	c := collection.Collection{
		CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), ID: ident.NewID("col-"),
		Ref: collection.Ref{Namespace: namespace.Name(ns), Name: collection.Name(name)},
	}

	if err := s.CreateCollection(t.Context(), c, fence, settingsEntry(namespace.Name(ns))); err != nil {
		t.Fatalf("create collection: %v", err)
	}

	return identity.CollectionObject(namespace.Name(ns), name).WithCollectionID(c.ID)
}

// moveSettingsUnit puts unit into c, over the collection that it is in.
func moveSettingsUnit(t *testing.T, s *postgres.Store, unit, c identity.Object) {
	t.Helper()

	name := unit.UnitName()
	ref := collection.UnitRef{Namespace: unit.Namespace(), Tool: unit.Tool(), Name: name}

	from, err := s.UnitCollection(t.Context(), ref, "")
	if err != nil && !errors.Is(err, collection.ErrNoCollection) {
		t.Fatalf("collection of %s: %v", unit, err)
	}

	m := collection.Move{
		Unit: ref, From: from.Name, ToID: c.CollectionID(), EndsLock: true,
		To: collection.Ref{Namespace: c.Namespace(), Name: collection.Name(c.CollectionName())},
	}
	fence := ensureNamespace(t, s, unit.Namespace())

	if err := s.SetUnitCollection(t.Context(), m, fence, settingsEntry(unit.Namespace())); err != nil {
		t.Fatalf("move %s: %v", unit, err)
	}
}

// makeUnit creates the unit of the tool in the namespace ns, with its stable ID,
// and returns its reference with the ID set. A Pulumi name is project/stack.
func makeUnit(t *testing.T, s *postgres.Store, ns, tool, name string) identity.Object {
	t.Helper()

	fence := ensureNamespace(t, s, namespace.Name(ns))
	now := time.UnixMilli(1_700_000_000_000).UTC()

	switch tool {
	case "pulumi":
		project, stackName, ok := strings.Cut(name, "/")
		if !ok {
			t.Fatalf("stack name %q has no project", name)
		}

		ref, err := stack.ParseRef(ns, project, stackName)
		if err != nil {
			t.Fatalf("parse stack reference: %v", err)
		}

		st := stack.Stack{
			NamespaceID: "", CreatedAt: now, UpdatedAt: now, Tags: map[string]string{}, Ref: ref,
			ID: stack.ID(ident.NewID("stk-")), Version: 0,
		}
		if err := s.CreateStack(t.Context(), st, fence); err != nil {
			t.Fatalf("create stack: %v", err)
		}
	case "opentofu":
		w := workspace.Workspace{
			NamespaceID: "",
			CreatedAt:   now,
			UpdatedAt:   now,
			Lock:        workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
			LastRelease: workspace.NoRelease(),
			ID:          workspace.ID(ident.NewID("ws-")),
			Revision:    1,
			Ref:         workspace.Ref{Namespace: namespace.Name(ns), Name: workspace.Name(name)},
			Overrides: namespace.Overrides{
				Forced:   false,
				Unlocked: false,
			},
			Origin:       identity.StateOrigin{Job: "", Commit: ""},
			InCollection: false,
		}
		if err := s.CreateWorkspace(t.Context(), w, fence); err != nil {
			t.Fatalf("create workspace: %v", err)
		}
	default:
		t.Fatalf("unknown tool %q", tool)
	}

	ref, err := identity.UnitObject(tool, namespace.Name(ns), name)
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	id, found, err := s.UnitID(t.Context(), ref)
	if err != nil || !found {
		t.Fatalf("unit ID of %s = %q, %v, %v", ref, id, found, err)
	}

	return ref.WithUnitID(id)
}

func TestUnitSettingsConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	unitsettingstest.Run(t, unitSettingsHarness(base))
}
