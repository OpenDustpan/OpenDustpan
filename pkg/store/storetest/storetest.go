// Package storetest is the conformance suite for persistence adapters. Every
// built-in store runs it, and a custom store passed to dustpan.NewServer should
// too:
//
//	func TestConformance(t *testing.T) {
//		t.Parallel()
//		storetest.Run(t, func(t *testing.T) storetest.Store { return newMyStore(t) })
//	}
//
// RunUpdates covers the update-cycle ports (stack.UpdateStore,
// stack.CheckpointStore, stack.EventStore) the same way. RunWorkspace in
// workspaces.go covers the workspace ports (workspace.Store,
// workspace.StateStore) the same way.
package storetest

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// Store is every persistence port the suite exercises.
type Store interface {
	namespace.Store
	stack.Store
	inventory.Reader
	inventory.DeletedReader
	maintenance.Store
}

// Factory returns a fresh, empty store for one subtest.
type Factory func(t *testing.T) Store

// Run executes the conformance suite against stores produced by newStore.
func Run(t *testing.T, newStore Factory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s Store)
		name string
	}{
		{name: "declared followers", test: testDeclaredFollowers},
		{name: "namespace round trip", test: testNamespaceRoundTrip},
		{
			name: "namespace recording create commits namespace and conditional entry",
			test: testCreateNamespaceRecordingCommits,
		},
		{
			name: "namespace recording create rolls back on append failure",
			test: testCreateNamespaceRecordingRollbackOnAppendFailure,
		},
		{
			name: "namespace recording create skips append when Differs is false",
			test: testCreateNamespaceRecordingDiffersFalse,
		},
		{name: "namespace recording create name taken appends nothing", test: testCreateNamespaceRecordingNameTaken},
		{
			name: "namespace recording create entry of another namespace is refused",
			test: testCreateNamespaceRecordingEntryOfAnotherNamespace,
		},
		{
			name: "namespace recording create concurrent same name creates one",
			test: testCreateNamespaceRecordingConcurrentSameName,
		},
		{name: "duplicate namespace is ErrAlreadyExists", test: testDuplicateNamespace},
		{name: "missing namespace is ErrNotFound", test: testMissingNamespace},
		{name: "list namespaces orders by name", test: testListNamespaces},
		{name: "namespace ID is kept", test: testNamespaceByID},
		{name: "namespace with an invalid ID is ErrInvalidID", test: testInvalidNamespaceID},
		{name: "a taken namespace ID or name is ErrAlreadyExists", test: testNamespaceIDTaken},
		{name: "ping answers on an open store and fails after close", test: testPing},
		{name: "stack round trip", test: testStackRoundTrip},
		{name: "a stack has no last released lock in the inventory", test: testStackInventoryHasNoLastRelease},
		{name: "duplicate stack is ErrAlreadyExists", test: testDuplicateStack},
		{name: "stale fence is ErrFenced", test: testStaleFence},
		{name: "stack in missing namespace is namespace.ErrNotFound", test: testStackMissingNamespace},
		{name: "missing stack is ErrNotFound", test: testMissingStack},
		{name: "list filters and orders", test: testList},
		{name: "stack ID is set and returned", test: testStackID},
		{name: "stack IDs are unique", test: testStackIDsUnique},
		{name: "delete then create gives a new ID", test: testStackIDAfterDelete},
		{name: "delete of a missing stack is ErrNotFound", test: testDeleteMissingStack},
		{name: "delete with a stale fence is ErrFenced", test: testDeleteStaleFence},
		{name: "a new stack with the name of a deleted stack has its own tags", test: testDeleteRemovesTags},
		{name: "a deleted stack leaves the lists", test: testDeletedStackLeavesLists},
		{name: "a second delete of a stack is ErrNotFound", test: testDeleteTwice},
		{name: "a delete moves the inventory entry to the deleted units", test: testDeleteMovesInventoryEntry},
		{name: "deleted units filter and page as inventory.PageDeleted", test: testQueryDeletedUnits},
		{name: "expired deleted units page as inventory.PageExpired", test: testListExpiredDeleted},
		{name: "the sweep lock lets one holder in at a time", test: testSweepLock},
		{name: "blob purge records page as inventory.PageBlobPurges", test: testBlobPurgePages},
		{name: "blob purge records hold the namespace ID, also after the name returns", test: testBlobPurgeNamespaceID},
		{name: "the blob purge backlog counts the records and the oldest purge time", test: testBlobPurgeBacklog},
		{name: "update tags replaces all tags", test: testUpdateTags},
		{name: "update tags clears all tags", test: testUpdateTagsClear},
		{name: "update tags on missing stack is ErrNotFound", test: testUpdateTagsMissing},
		{name: "update tags with stale fence is ErrFenced", test: testUpdateTagsStaleFence},
		{name: "rename keeps the ID", test: testRenameKeepsID},
		{name: "rename to a taken name is ErrAlreadyExists", test: testRenameTaken},
		{name: "rename of a missing stack is ErrNotFound", test: testRenameMissing},
		{name: "rename with a stale fence is ErrFenced", test: testRenameStaleFence},
		{name: "rename keeps tags", test: testRenameKeepsTags},
		{name: "rename writes the audit entry", test: testRenameWritesAuditEntry},
		{name: "rename to the same name checks the entry", test: testRenameSameName},
		{name: "inventory lists the created stack", test: testInventoryAfterCreate},
		{name: "inventory lists the labels of a stack", test: testInventoryLabels},
		{name: "inventory labels appear after a create", test: testInventoryLabelsAfterCreate},
		{name: "inventory labels follow a tag update", test: testInventoryLabelsFollowTagUpdate},
		{name: "inventory labels follow a rename", test: testInventoryLabelsFollowRename},
		{
			name: "inventory labels leave with a delete and return with a restore",
			test: testInventoryLabelsDeleteRestore,
		},
		{name: "inventory labels go with a purge", test: testInventoryLabelsPurge},
		{name: "inventory lists a tag outside the label grammar", test: testInventoryLabelsOutsideGrammar},
		{name: "inventory follows a rename", test: testInventoryAfterRename},
		{name: "get unit returns a live unit by its ID", test: testGetUnitFound},
		{name: "get unit reads an empty label map", test: testGetUnitNoLabels},
		{name: "get unit of an unknown ID is ErrUnitNotFound", test: testGetUnitUnknown},
		{name: "get unit of a deleted unit is ErrUnitNotFound", test: testGetUnitDeleted},
		{name: "get unit follows a rename", test: testGetUnitFollowsRename},
		{name: "inventory drops a deleted stack", test: testInventoryAfterDelete},
		{name: "inventory follows a tag change", test: testInventoryAfterTagChange},
		{name: "inventory orders by tool then name", test: testInventoryOrders},
		{name: "failed stack write leaves inventory unchanged", test: testInventoryFailedWrite},
		{name: "installation state reads normal and stores maintenance", test: testMaintenanceState},
		{name: "installation state conditional write stores only on match", test: testMaintenanceStateIf},
		{name: "installation state conditional write moves back to normal", test: testMaintenanceStateIfRelease},
		{name: "a leave while a chain change waits changes nothing", test: testLeaveWhileAChangeWaits},
		{name: "a leave clears the maintenance note of the chain", test: testLeaveClearsTheChainNote},
		{name: "installation state conditional write rejects other values", test: testMaintenanceStateIfInvalid},
		{name: "installation state on a closed store is ErrUnavailable", test: testMaintenanceStateUnavailable},
		{name: "writes fail in maintenance mode and pass after it", test: testMaintenanceRefusesWrites},
		{name: "a provider binds the same issuer in maintenance mode", test: testBindProviderInMaintenanceMode},
		{
			name: "a provider with another issuer answers the recorded issuer in maintenance mode",
			test: testBindProviderChangedIssuerInMaintenanceMode,
		},
		{name: "a new provider ID is refused in maintenance mode", test: testBindProviderNewIDInMaintenanceMode},
		{name: "concurrent starts bind one issuer for a new provider ID", test: testBindProviderConcurrentStarts},
		{
			name: "enter returns after the writes in flight and stops later writes",
			test: testMaintenanceEnterStopsWrites,
		},
	}

	for _, tc := range slices.Concat(cases, stackPageCases()) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// now is a fixed, millisecond-precision instant: stores keep milliseconds.
func now() time.Time {
	return time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC)
}

// restoreAt is a fixed time of a restore, after every row time that a suite
// writes.
func restoreAt() time.Time {
	return time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
}

func newNamespace(t *testing.T, s namespace.Store, name string) namespace.Namespace {
	t.Helper()

	ns := namespace.Namespace{
		CreatedAt:           now(),
		ID:                  namespace.NewID(),
		Name:                namespace.Name(name),
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %q: %v", name, err)
	}

	return ns
}

// deletedAt returns the time that the suite passes to a stack delete.
func deletedAt() time.Time {
	return now().Add(time.Hour)
}

// purgeAt returns the end of the retention that the suite passes to a
// delete: deletedAt plus the default retention.
func purgeAt() time.Time {
	return deletedAt().Add(inventory.DeletedRetention)
}

// deleteEntry returns the audit entry that the suite passes to a stack
// delete in ns: a change at deletedAt, which the store appends in the delete
// transaction.
func deleteEntry(ns namespace.Name) audit.Entry {
	return audit.Entry{
		At:            deletedAt(),
		Namespace:     ns,
		Subject:       "alice@example.com",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "unit:manage",
		Object:        "pulumi:" + ns.String() + "/web/deleted",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "storetest",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// renameEntry returns the audit entry that the suite passes to a stack rename
// of ref in ns: a change at now, which the store appends in the rename
// transaction.
func renameEntry(ns namespace.Name, ref stack.Ref) audit.Entry {
	return audit.Entry{
		At:            now(),
		Namespace:     ns,
		Subject:       "alice@example.com",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "unit:manage",
		Object:        "pulumi:" + ns.String() + "/" + ref.Project.String() + "/" + ref.Stack.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "storetest",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

func newStack(ns namespace.Name, project, name string) stack.Stack {
	return stack.Stack{
		NamespaceID: "",
		CreatedAt:   now(),
		UpdatedAt:   now(),
		Tags:        map[string]string{"team": "platform"},
		Ref:         stack.Ref{Namespace: ns, Project: stack.ProjectName(project), Stack: stack.Name(name)},
		ID:          stack.ID(ident.NewID("stk-")),
		Version:     0,
	}
}

func testNamespaceRoundTrip(t *testing.T, s Store) {
	t.Helper()

	want := newNamespace(t, s, "acme")

	got, err := s.GetNamespace(t.Context(), want.Name)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	if got != want {
		t.Fatalf("get namespace = %+v, want %+v", got, want)
	}
}

func testDuplicateNamespace(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	if err := s.CreateNamespace(t.Context(), ns); !errors.Is(err, namespace.ErrAlreadyExists) {
		t.Fatalf("create duplicate namespace: err = %v, want ErrAlreadyExists", err)
	}
}

func testMissingNamespace(t *testing.T, s Store) {
	t.Helper()

	if _, err := s.GetNamespace(t.Context(), "nope"); !errors.Is(err, namespace.ErrNotFound) {
		t.Fatalf("get missing namespace: err = %v, want ErrNotFound", err)
	}
}

func testListNamespaces(t *testing.T, s Store) {
	t.Helper()

	empty, err := s.ListNamespaces(t.Context())
	if err != nil {
		t.Fatalf("list namespaces: %v", err)
	}

	if len(empty) != 0 {
		t.Fatalf("list namespaces = %v, want empty", empty)
	}

	for _, name := range []string{"zeta", "acme", "beta"} {
		newNamespace(t, s, name)
	}

	got, err := s.ListNamespaces(t.Context())
	if err != nil {
		t.Fatalf("list namespaces: %v", err)
	}

	want := []namespace.Name{"acme", "beta", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("list namespaces = %v, want %v", names(got), want)
	}

	for i := range want {
		if got[i].Name != want[i] {
			t.Fatalf("list namespaces = %v, want %v", names(got), want)
		}
	}
}

func names(namespaces []namespace.Namespace) []namespace.Name {
	out := make([]namespace.Name, 0, len(namespaces))
	for i := range namespaces {
		out = append(out, namespaces[i].Name)
	}

	return out
}

// testPing checks Ping answers nil on an open store and maps any failure to
// namespace.ErrUnavailable without driver text, here forced by Close.
func testPing(t *testing.T, s Store) {
	t.Helper()

	if err := s.Ping(t.Context()); err != nil {
		t.Fatalf("ping open store: %v", err)
	}

	closeStore(t, s)

	err := s.Ping(t.Context())
	if err == nil || !errors.Is(err, namespace.ErrUnavailable) {
		t.Fatalf("ping closed store: err = %v, want ErrUnavailable", err)
	}

	// The adapters drop the driver error, so none of the texts the drivers
	// report may reach the caller. The adapter names stay: each adapter wraps
	// the sentinel as "ping <adapter> database: database unavailable".
	for _, text := range []string{"sql: database is closed", "closed pool", "SQLITE", "sqlite3", "pgx"} {
		if strings.Contains(err.Error(), text) {
			t.Fatalf("ping closed store error %q holds driver text %q", err, text)
		}
	}
}

// closeStore closes s. The built-in adapters close with different signatures,
// so it accepts both.
func closeStore(t *testing.T, s any) {
	t.Helper()

	var err error

	switch c := s.(type) {
	case interface{ Close() error }:
		err = c.Close()
	case interface{ Close() }:
		c.Close()
	default:
		t.Fatalf("close store of type %T: no Close method", s)
	}

	if err != nil {
		t.Fatalf("close store: %v", err)
	}
}

func testStackRoundTrip(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	want := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), want, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	got, err := s.GetStack(t.Context(), want.Ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	assertStack(t, got, want)
}

func testDuplicateStack(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	if err := s.CreateStack(t.Context(), st, ns.Fence()); !errors.Is(err, stack.ErrAlreadyExists) {
		t.Fatalf("create duplicate stack: err = %v, want ErrAlreadyExists", err)
	}
}

func testStaleFence(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion + 1}
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, stale); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("create stack with stale fence: err = %v, want ErrFenced", err)
	}

	if _, err := s.GetStack(t.Context(), st.Ref); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("fenced stack was written: err = %v, want ErrNotFound", err)
	}
}

func testStackMissingNamespace(t *testing.T, s Store) {
	t.Helper()

	st := newStack("ghost", "web", "prod")
	fence := namespace.Fence{Namespace: "ghost", FailoverVersion: 1}

	if err := s.CreateStack(t.Context(), st, fence); !errors.Is(err, namespace.ErrNotFound) {
		t.Fatalf("create stack in missing namespace: err = %v, want namespace.ErrNotFound", err)
	}
}

func testMissingStack(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	ref := stack.Ref{Namespace: ns.Name, Project: "web", Stack: "prod"}

	if _, err := s.GetStack(t.Context(), ref); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("get missing stack: err = %v, want ErrNotFound", err)
	}
}

func testList(t *testing.T, s Store) {
	t.Helper()

	acme := newNamespace(t, s, "acme")
	other := newNamespace(t, s, "other")

	stacks := []stack.Stack{
		newStack(acme.Name, "web", "prod"),
		newStack(acme.Name, "api", "prod"),
		newStack(acme.Name, "web", "dev"),
		newStack(other.Name, "web", "prod"),
	}
	for i := range stacks {
		fence := namespace.Fence{Namespace: stacks[i].Ref.Namespace, FailoverVersion: 1}
		if err := s.CreateStack(t.Context(), stacks[i], fence); err != nil {
			t.Fatalf("create stack %s: %v", stacks[i].Ref, err)
		}
	}

	all, err := s.ListStacks(t.Context(), stack.Filter{Namespace: acme.Name, Project: ""})
	if err != nil {
		t.Fatalf("list namespace: %v", err)
	}

	assertRefs(t, all, "acme/api/prod", "acme/web/dev", "acme/web/prod")

	web, err := s.ListStacks(t.Context(), stack.Filter{Namespace: acme.Name, Project: "web"})
	if err != nil {
		t.Fatalf("list project: %v", err)
	}

	assertRefs(t, web, "acme/web/dev", "acme/web/prod")
}

func assertStack(t *testing.T, got, want stack.Stack) {
	t.Helper()

	if got.Ref != want.Ref || got.ID != want.ID || got.Version != want.Version ||
		!got.CreatedAt.Equal(want.CreatedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) ||
		!maps.Equal(got.Tags, want.Tags) {
		t.Fatalf("stack = %+v, want %+v", got, want)
	}
}

func testStackID(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	want := newStack(ns.Name, "web", "prod")

	if want.ID == "" || !strings.HasPrefix(want.ID.String(), "stk-") {
		t.Fatalf("new stack ID = %q, want stk- prefix", want.ID)
	}

	if err := s.CreateStack(t.Context(), want, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	got, err := s.GetStack(t.Context(), want.Ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	if got.ID != want.ID {
		t.Fatalf("get stack ID = %q, want %q", got.ID, want.ID)
	}

	list, err := s.ListStacks(t.Context(), stack.Filter{Namespace: ns.Name, Project: ""})
	if err != nil {
		t.Fatalf("list stacks: %v", err)
	}

	if len(list) != 1 || list[0].ID != want.ID {
		t.Fatalf("list stacks IDs = %v, want [%q]", list, want.ID)
	}
}

func testStackIDsUnique(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	first := newStack(ns.Name, "web", "prod")
	second := newStack(ns.Name, "web", "dev")

	if err := s.CreateStack(t.Context(), first, ns.Fence()); err != nil {
		t.Fatalf("create first stack: %v", err)
	}

	if err := s.CreateStack(t.Context(), second, ns.Fence()); err != nil {
		t.Fatalf("create second stack: %v", err)
	}

	if first.ID == second.ID {
		t.Fatalf("stack IDs are not unique: both %q", first.ID)
	}

	wants := []stack.Stack{first, second}
	for i := range wants {
		got, err := s.GetStack(t.Context(), wants[i].Ref)
		if err != nil {
			t.Fatalf("get stack %s: %v", wants[i].Ref, err)
		}

		if got.ID != wants[i].ID {
			t.Fatalf("get stack %s ID = %q, want %q", wants[i].Ref, got.ID, wants[i].ID)
		}
	}
}

func testStackIDAfterDelete(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	first := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), first, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	err := s.DeleteStack(
		t.Context(),
		first.Ref,
		ns.Fence(),
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if err != nil {
		t.Fatalf("delete stack: %v", err)
	}

	if _, err = s.GetStack(t.Context(), first.Ref); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("get deleted stack: err = %v, want ErrNotFound", err)
	}

	second := newStack(ns.Name, "web", "prod")
	if err = s.CreateStack(t.Context(), second, ns.Fence()); err != nil {
		t.Fatalf("create stack again: %v", err)
	}

	if second.ID == first.ID {
		t.Fatalf("stack ID after delete then create = %q, want a new ID", second.ID)
	}

	got, err := s.GetStack(t.Context(), second.Ref)
	if err != nil {
		t.Fatalf("get recreated stack: %v", err)
	}

	if got.ID != second.ID {
		t.Fatalf("recreated stack ID = %q, want %q", got.ID, second.ID)
	}
}

func testDeleteMissingStack(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	ghost := stack.Ref{Namespace: ns.Name, Project: "web", Stack: "ghost"}

	err := s.DeleteStack(
		t.Context(),
		ghost,
		ns.Fence(),
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("delete missing stack: err = %v, want ErrNotFound", err)
	}
}

func testDeleteStaleFence(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion + 1}
	err := s.DeleteStack(
		t.Context(),
		st.Ref,
		stale,
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(stale.Namespace), PurgeAfter: purgeAt()},
	)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("delete stack with stale fence: err = %v, want ErrFenced", err)
	}

	if _, err := s.GetStack(t.Context(), st.Ref); err != nil {
		t.Fatalf("fenced delete removed the stack: %v", err)
	}
}

// testRenameKeepsID renames a stack and checks the ID stayed, the old name is
// gone and the new name lists the same stack.
func testRenameKeepsID(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	newRef := stack.Ref{Namespace: ns.Name, Project: st.Ref.Project, Stack: "renamed"}

	if err := s.RenameStack(t.Context(), st.Ref, "renamed", ns.Fence(), renameEntry(ns.Name, st.Ref)); err != nil {
		t.Fatalf("rename stack: %v", err)
	}

	got, err := s.GetStack(t.Context(), newRef)
	if err != nil {
		t.Fatalf("get renamed stack: %v", err)
	}

	if got.ID != st.ID {
		t.Fatalf("renamed stack ID = %q, want %q", got.ID, st.ID)
	}

	if _, getErr := s.GetStack(t.Context(), st.Ref); !errors.Is(getErr, stack.ErrNotFound) {
		t.Fatalf("get old stack: err = %v, want ErrNotFound", getErr)
	}

	list, err := s.ListStacks(t.Context(), stack.Filter{Namespace: ns.Name, Project: ""})
	if err != nil {
		t.Fatalf("list stacks: %v", err)
	}

	if len(list) != 1 || list[0].Ref != newRef || list[0].ID != st.ID {
		t.Fatalf("list stacks = %+v, want one stack %s with ID %q", list, newRef, st.ID)
	}
}

// testRenameTaken renames onto a taken name and expects ErrAlreadyExists,
// with both stacks unchanged.
func testRenameTaken(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	first := newStack(ns.Name, "web", "prod")
	second := newStack(ns.Name, "web", "dev")

	wants := []stack.Stack{first, second}
	for i := range wants {
		if err := s.CreateStack(t.Context(), wants[i], ns.Fence()); err != nil {
			t.Fatalf("create stack %s: %v", wants[i].Ref, err)
		}
	}

	err := s.RenameStack(
		t.Context(), first.Ref, "dev", ns.Fence(), renameEntry(ns.Name, first.Ref),
	)
	if !errors.Is(err, stack.ErrAlreadyExists) {
		t.Fatalf("rename onto a taken name: err = %v, want ErrAlreadyExists", err)
	}

	for i := range wants {
		got, err := s.GetStack(t.Context(), wants[i].Ref)
		if err != nil {
			t.Fatalf("get stack %s: %v", wants[i].Ref, err)
		}

		assertStack(t, got, wants[i])
	}
}

// testRenameMissing renames a stack that does not exist and expects ErrNotFound.
func testRenameMissing(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	ref := stack.Ref{Namespace: ns.Name, Project: "web", Stack: "prod"}

	err := s.RenameStack(t.Context(), ref, "renamed", ns.Fence(), renameEntry(ns.Name, ref))
	if !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("rename missing stack: err = %v, want ErrNotFound", err)
	}
}

// testRenameStaleFence renames with a stale fence and expects ErrFenced,
// with the stack unchanged.
func testRenameStaleFence(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion + 1}

	err := s.RenameStack(t.Context(), st.Ref, "renamed", stale, renameEntry(ns.Name, st.Ref))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("rename with stale fence: err = %v, want ErrFenced", err)
	}

	got, err := s.GetStack(t.Context(), st.Ref)
	if err != nil {
		t.Fatalf("get stack after fenced rename: %v", err)
	}

	assertStack(t, got, st)
}

// testUpdateTags checks that a tag update replaces every tag, keys the rows
// by the stack ID and stamps the given time.
func testUpdateTags(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	updated := now().Add(time.Hour)
	next := map[string]string{"team": "e2e", "owner": "sre"}

	err := s.UpdateStackTags(
		t.Context(),
		st.Ref,
		stack.TagUpdate{Tags: next, UpdatedAt: updated, Entry: renameEntry(st.Ref.Namespace, st.Ref)},
		ns.Fence(),
	)
	if err != nil {
		t.Fatalf("update tags: %v", err)
	}

	got, err := s.GetStack(t.Context(), st.Ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	if !maps.Equal(got.Tags, next) {
		t.Fatalf("tags = %v, want %v", got.Tags, next)
	}

	if got.ID != st.ID {
		t.Fatalf("stack ID = %q, want %q", got.ID, st.ID)
	}

	if !got.UpdatedAt.Equal(updated) {
		t.Fatalf("updated at = %v, want %v", got.UpdatedAt, updated)
	}

	list, err := s.ListStacks(t.Context(), stack.Filter{Namespace: ns.Name, Project: ""})
	if err != nil {
		t.Fatalf("list stacks: %v", err)
	}

	if len(list) != 1 || !maps.Equal(list[0].Tags, next) {
		t.Fatalf("listed tags = %v, want %v", list, next)
	}
}

// testUpdateTagsClear checks that an empty map removes every tag row.
func testUpdateTagsClear(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	err := s.UpdateStackTags(
		t.Context(),
		st.Ref,
		stack.TagUpdate{Tags: map[string]string{}, UpdatedAt: now(), Entry: renameEntry(st.Ref.Namespace, st.Ref)},
		ns.Fence(),
	)
	if err != nil {
		t.Fatalf("clear tags: %v", err)
	}

	got, err := s.GetStack(t.Context(), st.Ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	if len(got.Tags) != 0 {
		t.Fatalf("tags = %v, want none", got.Tags)
	}
}

func testUpdateTagsMissing(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	ref := stack.Ref{Namespace: ns.Name, Project: "web", Stack: "prod"}

	err := s.UpdateStackTags(
		t.Context(),
		ref,
		stack.TagUpdate{
			Tags:      map[string]string{"team": "e2e"},
			UpdatedAt: now(),
			Entry:     renameEntry(ref.Namespace, ref),
		},
		ns.Fence(),
	)
	if !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("update tags of missing stack: err = %v, want ErrNotFound", err)
	}
}

func testUpdateTagsStaleFence(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion + 1}

	err := s.UpdateStackTags(
		t.Context(),
		st.Ref,
		stack.TagUpdate{
			Tags:      map[string]string{"team": "e2e"},
			UpdatedAt: now(),
			Entry:     renameEntry(st.Ref.Namespace, st.Ref),
		},
		stale,
	)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("update tags with stale fence: err = %v, want ErrFenced", err)
	}

	got, err := s.GetStack(t.Context(), st.Ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	if !maps.Equal(got.Tags, st.Tags) {
		t.Fatalf("tags = %v, want unchanged %v", got.Tags, st.Tags)
	}
}

// testRenameKeepsTags checks that tags follow the stack ID through a rename.
func testRenameKeepsTags(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	next := map[string]string{"team": "e2e"}

	err := s.UpdateStackTags(
		t.Context(),
		st.Ref,
		stack.TagUpdate{Tags: next, UpdatedAt: now(), Entry: renameEntry(st.Ref.Namespace, st.Ref)},
		ns.Fence(),
	)
	if err != nil {
		t.Fatalf("update tags: %v", err)
	}

	if err = s.RenameStack(t.Context(), st.Ref, "renamed", ns.Fence(), renameEntry(ns.Name, st.Ref)); err != nil {
		t.Fatalf("rename stack: %v", err)
	}

	newRef := stack.Ref{Namespace: ns.Name, Project: st.Ref.Project, Stack: "renamed"}

	got, err := s.GetStack(t.Context(), newRef)
	if err != nil {
		t.Fatalf("get renamed stack: %v", err)
	}

	if !maps.Equal(got.Tags, next) {
		t.Fatalf("renamed tags = %v, want %v", got.Tags, next)
	}

	if got.ID != st.ID {
		t.Fatalf("renamed stack ID = %q, want %q", got.ID, st.ID)
	}

	if _, getErr := s.GetStack(t.Context(), st.Ref); !errors.Is(getErr, stack.ErrNotFound) {
		t.Fatalf("get old stack: err = %v, want ErrNotFound", getErr)
	}
}

// testRenameWritesAuditEntry renames a stack with a change entry and expects
// the audit chain of the namespace to hold it, with the stable stack ID and
// the old and the new name.
func testRenameWritesAuditEntry(t *testing.T, s Store) {
	t.Helper()

	lister, ok := s.(auditLister)
	if !ok {
		t.Skip("store does not list audit entries")
	}

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	want := renameEntry(ns.Name, st.Ref)
	if err := s.RenameStack(t.Context(), st.Ref, "renamed", ns.Fence(), want); err != nil {
		t.Fatalf("rename stack: %v", err)
	}

	listing, err := lister.List(t.Context(), ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	if len(listing.Entries) != 1 {
		t.Fatalf("audit entries = %+v, want the entry of the rename", listing.Entries)
	}

	checkRenameAuditEntry(t, listing.Entries[0], want, st.ID)
}

// testRenameSameName checks a rename that keeps the current name: it checks
// the entry, keeps the stack and writes no audit entry.
func testRenameSameName(t *testing.T, s Store) {
	t.Helper()

	lister, ok := s.(auditLister)
	if !ok {
		t.Skip("store does not list audit entries")
	}

	cases := []sameNameRenameCase{
		{
			name:      "a valid entry keeps the stack and writes no entry",
			namespace: "same-name-valid",
			create:    true,
			entry:     renameEntry,
			wantErr:   nil,
			otherName: false,
		},
		{
			name:      "an entry without an action is ErrInvalidEntry",
			namespace: "same-name-action",
			create:    true,
			entry: func(ns namespace.Name, ref stack.Ref) audit.Entry {
				e := renameEntry(ns, ref)
				e.Action = ""

				return e
			},
			wantErr:   audit.ErrInvalidEntry,
			otherName: false,
		},
		{
			name:      "an entry that names another namespace is ErrInvalidEntry",
			namespace: "same-name-other",
			create:    true,
			entry: func(ns namespace.Name, ref stack.Ref) audit.Entry {
				e := renameEntry(ns, ref)
				e.Namespace = namespace.Name(ns.String() + "-other")

				return e
			},
			wantErr:   audit.ErrInvalidEntry,
			otherName: false,
		},
		{
			name:      "a missing stack is ErrNotFound",
			namespace: "same-name-missing",
			create:    false,
			entry:     renameEntry,
			wantErr:   stack.ErrNotFound,
			otherName: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runSameNameRename(t, s, lister, tc)
		})
	}
}

// sameNameRenameCase is one case of testRenameSameName.
type sameNameRenameCase struct {
	name      string
	namespace string
	create    bool
	entry     func(ns namespace.Name, ref stack.Ref) audit.Entry
	wantErr   error
	otherName bool
}

// runSameNameRename runs one case of testRenameSameName.
func runSameNameRename(t *testing.T, s Store, lister auditLister, tc sameNameRenameCase) {
	t.Helper()

	ns := newNamespace(t, s, tc.namespace)
	ref := stack.Ref{Namespace: ns.Name, Project: "web", Stack: "prod"}
	st := newStack(ns.Name, "web", "prod")

	if tc.create {
		if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
			t.Fatalf("create stack: %v", err)
		}
	}

	err := s.RenameStack(t.Context(), ref, ref.Stack, ns.Fence(), tc.entry(ns.Name, ref))
	if !errors.Is(err, tc.wantErr) {
		t.Fatalf("rename to the same name: err = %v, want %v", err, tc.wantErr)
	}

	if tc.wantErr == nil {
		got, getErr := s.GetStack(t.Context(), ref)
		if getErr != nil {
			t.Fatalf("get stack after rename: %v", getErr)
		}

		assertStack(t, got, st)
	}

	listing, listErr := lister.List(t.Context(), ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if listErr != nil {
		t.Fatalf("list audit entries: %v", listErr)
	}

	if len(listing.Entries) != 0 {
		t.Fatalf("audit entries = %+v, want none", listing.Entries)
	}

	if tc.otherName {
		otherErr := s.RenameStack(t.Context(), ref, "renamed", ns.Fence(), tc.entry(ns.Name, ref))
		if !errors.Is(otherErr, tc.wantErr) {
			t.Fatalf("rename to another name: err = %v, want %v", otherErr, tc.wantErr)
		}
	}
}

// checkRenameAuditEntry checks the entry of a rename: its action, object,
// time, sequence and stable stack ID, and its name change.
func checkRenameAuditEntry(t *testing.T, got, want audit.Entry, id stack.ID) {
	t.Helper()

	if got.Kind != audit.KindChange || got.Object != want.Object || got.Action != want.Action ||
		!got.At.Equal(want.At) || got.Sequence != 1 || got.ObjectID != id.String() {
		t.Fatalf("audit entry = %+v, want %+v as sequence 1 with object ID %s", got, want, id)
	}

	checkRenameChange(t, got.Changes)
}

// checkRenameChange checks the one change of a rename: the key name with the
// old and the new name.
func checkRenameChange(t *testing.T, changes []audit.Change) {
	t.Helper()

	if len(changes) != 1 || changes[0].Key != "name" || changes[0].Old == nil ||
		*changes[0].Old != "prod" || changes[0].New != "renamed" {
		t.Fatalf("audit changes = %+v, want the old name %q and the new name %q",
			changes, "prod", "renamed")
	}
}

func assertRefs(t *testing.T, stacks []stack.Stack, want ...string) {
	t.Helper()

	got := make([]string, 0, len(stacks))
	for i := range stacks {
		got = append(got, stacks[i].Ref.String())
	}

	if len(got) != len(want) {
		t.Fatalf("refs = %v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("refs = %v, want %v", got, want)
		}
	}
}

// testDeleteRemovesTags tags a stack, deletes it and creates a stack of the
// same name. The new stack must hold only its own tags, not the old ones.
func testDeleteRemovesTags(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	first := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), first, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	tags := map[string]string{"team": "e2e", "old": "only"}
	err := s.UpdateStackTags(
		t.Context(),
		first.Ref,
		stack.TagUpdate{Tags: tags, UpdatedAt: now(), Entry: renameEntry(first.Ref.Namespace, first.Ref)},
		ns.Fence(),
	)
	if err != nil {
		t.Fatalf("update tags: %v", err)
	}

	err = s.DeleteStack(
		t.Context(),
		first.Ref,
		ns.Fence(),
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if err != nil {
		t.Fatalf("delete stack: %v", err)
	}

	second := newStack(ns.Name, "web", "prod")
	if err = s.CreateStack(t.Context(), second, ns.Fence()); err != nil {
		t.Fatalf("create stack again: %v", err)
	}

	got, err := s.GetStack(t.Context(), second.Ref)
	if err != nil {
		t.Fatalf("get recreated stack: %v", err)
	}

	if !maps.Equal(got.Tags, second.Tags) {
		t.Fatalf("recreated stack tags = %v, want %v", got.Tags, second.Tags)
	}
}

// testDeletedStackLeavesLists deletes one of two stacks and checks that the
// lists of the namespace and of the project hold only the other (ADR 47).
func testDeletedStackLeavesLists(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	gone := newStack(ns.Name, "web", "prod")
	kept := newStack(ns.Name, "web", "dev")

	if err := s.CreateStack(t.Context(), gone, ns.Fence()); err != nil {
		t.Fatalf("create stack %s: %v", gone.Ref, err)
	}

	if err := s.CreateStack(t.Context(), kept, ns.Fence()); err != nil {
		t.Fatalf("create stack %s: %v", kept.Ref, err)
	}

	err := s.DeleteStack(
		t.Context(),
		gone.Ref,
		ns.Fence(),
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if err != nil {
		t.Fatalf("delete stack: %v", err)
	}

	for _, filter := range []stack.Filter{
		{Namespace: ns.Name, Project: ""},
		{Namespace: ns.Name, Project: "web"},
	} {
		list, err := s.ListStacks(t.Context(), filter)
		if err != nil {
			t.Fatalf("list stacks %+v: %v", filter, err)
		}

		if len(list) != 1 || list[0].ID != kept.ID {
			t.Fatalf("list stacks %+v = %v, want only %s", filter, list, kept.Ref)
		}

		if !maps.Equal(list[0].Tags, kept.Tags) {
			t.Fatalf("listed tags = %v, want %v", list[0].Tags, kept.Tags)
		}

		if strings.HasPrefix(list[0].Ref.Stack.String(), "deleted:") {
			t.Fatalf("listed stack name = %q, want a live name", list[0].Ref.Stack)
		}
	}

	assertNoDeletedEntry(t, s, ns.Name, gone.ID)
}

// assertNoDeletedEntry fails when the inventory of ns holds the deleted stack
// with id, or any entry under the stored name of a deleted unit.
func assertNoDeletedEntry(t *testing.T, s Store, ns namespace.Name, id stack.ID) {
	t.Helper()

	entries := listInventory(t, s, ns)
	for i := range entries {
		if entries[i].UnitID == id.String() || strings.HasPrefix(entries[i].Name, "deleted:") {
			t.Fatalf("inventory entry %+v, want no entry of the deleted stack", entries[i])
		}
	}
}

// testDeleteTwice checks that a deleted stack cannot be deleted again by its
// name, with or without force.
func testDeleteTwice(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	err := s.DeleteStack(
		t.Context(),
		st.Ref,
		ns.Fence(),
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if err != nil {
		t.Fatalf("delete stack: %v", err)
	}

	err = s.DeleteStack(
		t.Context(),
		st.Ref,
		ns.Fence(),
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if !errors.Is(
		err,
		stack.ErrNotFound,
	) {
		t.Fatalf("second delete: err = %v, want ErrNotFound", err)
	}

	err = s.ForceDeleteStack(
		t.Context(),
		st.Ref,
		ns.Fence(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if !errors.Is(
		err,
		stack.ErrNotFound,
	) {
		t.Fatalf("second force delete: err = %v, want ErrNotFound", err)
	}
}

// testDeleteMovesInventoryEntry deletes a stack, creates a stack with the same
// name and deletes it too. Each delete moves the inventory entry to the
// deleted units, keyed by the stack ID, with the name, the time of the delete
// and the end of the retention period (ADR 13, ADR 47).
func testDeleteMovesInventoryEntry(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	first := newStack(ns.Name, "web", "prod")
	second := newStack(ns.Name, "web", "prod")

	for _, st := range []*stack.Stack{&first, &second} {
		if err := s.CreateStack(t.Context(), *st, ns.Fence()); err != nil {
			t.Fatalf("create stack: %v", err)
		}

		err := s.DeleteStack(
			t.Context(),
			st.Ref,
			ns.Fence(),
			stack.EmptyGuard(),
			inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
		)
		if err != nil {
			t.Fatalf("delete stack: %v", err)
		}
	}

	if entries := listInventory(t, s, ns.Name); len(entries) != 0 {
		t.Fatalf("live inventory after the deletes = %+v, want none", entries)
	}

	checkDeletedStackEntries(t, s, ns.Name, first.ID.String(), second.ID.String())
}

// checkDeletedStackEntries checks that the deleted units of ns are exactly
// the stacks web/prod with the IDs ids, each deleted at deletedAt with the
// retention end that follows from it.
func checkDeletedStackEntries(t *testing.T, s Store, ns namespace.Name, ids ...string) {
	t.Helper()

	deleted, err := s.ListDeletedUnits(t.Context(), ns)
	if err != nil {
		t.Fatalf("list deleted units: %v", err)
	}

	got := make([]string, 0, len(deleted))

	for i := range deleted {
		e := deleted[i]
		if e.Tool != "pulumi" || e.Name != "web/prod" || e.Namespace != ns ||
			!e.DeletedAt.Equal(deletedAt()) || !e.PurgeAfter.Equal(deletedAt().Add(inventory.DeletedRetention)) {
			t.Fatalf("deleted unit = %+v, want pulumi web/prod deleted at %v", e, deletedAt())
		}

		got = append(got, e.UnitID)
	}

	slices.Sort(got)

	want := slices.Clone(ids)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Fatalf("deleted unit IDs = %v, want %v", got, want)
	}
}

// listInventory returns the inventory entries of ns, failing the test on error.
func listInventory(t *testing.T, s Store, ns namespace.Name) []inventory.Entry {
	t.Helper()

	entries, err := s.ListUnits(t.Context(), ns)
	if err != nil {
		t.Fatalf("list inventory of %q: %v", ns, err)
	}

	return entries
}

// assertInventoryEntry checks one entry against its stack and change time.
func assertInventoryEntry(t *testing.T, got inventory.Entry, st stack.Stack, changed time.Time) {
	t.Helper()

	wantName := st.Ref.Project.String() + "/" + st.Ref.Stack.String()

	if got.Tool != "pulumi" || got.Namespace != st.Ref.Namespace || got.Name != wantName ||
		got.UnitID != st.ID.String() || got.DisplayName != wantName ||
		!got.LastChanged.Equal(changed) || got.Status != "" || got.ResourceCount != nil {
		t.Fatalf("inventory entry = %+v, want tool pulumi name %q unit %q changed %v", got, wantName, st.ID, changed)
	}
}

// testInventoryAfterCreate creates a stack and checks its entry exists.
func testInventoryAfterCreate(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	entries := listInventory(t, s, ns.Name)
	if len(entries) != 1 {
		t.Fatalf("inventory entries = %+v, want one", entries)
	}

	assertInventoryEntry(t, entries[0], st, st.UpdatedAt)
}

// testInventoryLabels checks that the entry of a stack holds its tags as
// labels, follows a tag change and a rename, and that a stack with no tag
// reads an empty map that is not nil.
func testInventoryLabels(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	tagged := newStack(ns.Name, "web", "prod")
	plain := newStack(ns.Name, "web", "dev")
	plain.Tags = nil

	for _, st := range []*stack.Stack{&tagged, &plain} {
		if err := s.CreateStack(t.Context(), *st, ns.Fence()); err != nil {
			t.Fatalf("create stack: %v", err)
		}
	}

	want := map[string]string{"team": "payments", "app": "web"}
	err := s.UpdateStackTags(
		t.Context(),
		tagged.Ref,
		stack.TagUpdate{
			Tags:      want,
			UpdatedAt: now().Add(time.Minute),
			Entry:     renameEntry(tagged.Ref.Namespace, tagged.Ref),
		},
		ns.Fence(),
	)
	if err != nil {
		t.Fatalf("update tags: %v", err)
	}

	if err := s.RenameStack(t.Context(), tagged.Ref, "live", ns.Fence(), renameEntry(ns.Name, tagged.Ref)); err != nil {
		t.Fatalf("rename stack: %v", err)
	}

	got := map[string]map[string]string{}

	entries := listInventory(t, s, ns.Name)
	for i := range entries {
		if entries[i].Labels == nil {
			t.Fatalf("labels of %q = nil, want a map", entries[i].Name)
		}

		got[entries[i].Name] = entries[i].Labels
	}

	if len(got) != 2 || !maps.Equal(got["web/live"], want) || len(got["web/dev"]) != 0 {
		t.Fatalf("labels = %v, want web/live %v and web/dev empty", got, want)
	}
}

// testInventoryAfterRename renames a stack and checks one entry stays, under
// the new name and with the same stack ID.
func testInventoryAfterRename(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	if err := s.RenameStack(t.Context(), st.Ref, "renamed", ns.Fence(), renameEntry(ns.Name, st.Ref)); err != nil {
		t.Fatalf("rename stack: %v", err)
	}

	entries := listInventory(t, s, ns.Name)
	if len(entries) != 1 {
		t.Fatalf("inventory entries = %+v, want one", entries)
	}

	renamed := st
	renamed.Ref.Stack = "renamed"

	assertInventoryEntry(t, entries[0], renamed, st.UpdatedAt)
}

// testInventoryAfterDelete deletes a stack and checks no entry stays.
func testInventoryAfterDelete(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	err := s.DeleteStack(
		t.Context(),
		st.Ref,
		ns.Fence(),
		stack.EmptyGuard(),
		inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if err != nil {
		t.Fatalf("delete stack: %v", err)
	}

	if entries := listInventory(t, s, ns.Name); len(entries) != 0 {
		t.Fatalf("inventory entries = %+v, want none", entries)
	}
}

// testInventoryAfterTagChange changes tags and checks the entry follows the
// new change time.
func testInventoryAfterTagChange(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	updated := now().Add(time.Hour)
	next := map[string]string{"team": "e2e"}

	err := s.UpdateStackTags(
		t.Context(),
		st.Ref,
		stack.TagUpdate{Tags: next, UpdatedAt: updated, Entry: renameEntry(st.Ref.Namespace, st.Ref)},
		ns.Fence(),
	)
	if err != nil {
		t.Fatalf("update tags: %v", err)
	}

	entries := listInventory(t, s, ns.Name)
	if len(entries) != 1 {
		t.Fatalf("inventory entries = %+v, want one", entries)
	}

	assertInventoryEntry(t, entries[0], st, updated)
}

// testInventoryOrders checks entries order by tool, then name.
func testInventoryOrders(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")

	for _, nn := range [][2]string{{"web", "prod"}, {"api", "prod"}, {"web", "dev"}} {
		st := newStack(ns.Name, nn[0], nn[1])
		if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
			t.Fatalf("create stack %s: %v", st.Ref, err)
		}
	}

	entries := listInventory(t, s, ns.Name)
	if len(entries) != 3 {
		t.Fatalf("inventory entries = %+v, want three", entries)
	}

	want := []string{"api/prod", "web/dev", "web/prod"}

	for i := range want {
		if entries[i].Tool != "pulumi" || entries[i].Name != want[i] {
			t.Fatalf("inventory entry %d = %s:%s, want pulumi:%s", i, entries[i].Tool, entries[i].Name, want[i])
		}
	}
}

// testInventoryFailedWrite checks a write that fails leaves the table
// unchanged: a duplicate and a stale fence add or remove nothing.
func testInventoryFailedWrite(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	st := newStack(ns.Name, "web", "prod")

	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	duplicate := newStack(ns.Name, "web", "prod")
	if err := s.CreateStack(t.Context(), duplicate, ns.Fence()); !errors.Is(err, stack.ErrAlreadyExists) {
		t.Fatalf("create duplicate stack: err = %v, want ErrAlreadyExists", err)
	}

	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion + 1}
	ghost := newStack(ns.Name, "web", "dev")

	if err := s.CreateStack(t.Context(), ghost, stale); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("create stack with stale fence: err = %v, want ErrFenced", err)
	}

	err := s.RenameStack(t.Context(), st.Ref, "renamed", stale, renameEntry(ns.Name, st.Ref))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("rename with stale fence: err = %v, want ErrFenced", err)
	}

	entries := listInventory(t, s, ns.Name)
	if len(entries) != 1 {
		t.Fatalf("inventory entries = %+v, want one", entries)
	}

	assertInventoryEntry(t, entries[0], st, st.UpdatedAt)
}
