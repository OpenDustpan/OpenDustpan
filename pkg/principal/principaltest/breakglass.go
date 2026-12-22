package principaltest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// breakGlassPerson stores an enabled break-glass person.
func breakGlassPerson(t *testing.T, s principal.Store, id, subject string) {
	t.Helper()

	p := newPrincipal(id, subject, principal.KindPerson)
	p.BreakGlass = true

	mustCreatePrincipal(t, s, p)
}

// testUpdateKeepsBreakGlassFlag proves the premise of the break-glass
// password rule in the ports: an update neither sets nor clears the
// break-glass flag. Only the create of a principal sets it, and a new person
// has no password. So only a restore can put the flag on a person with a
// password, and the restore refuses it with principal.ErrBreakGlassPassword.
func testUpdateKeepsBreakGlassFlag(t *testing.T, s principal.Store) {
	t.Helper()

	ctx := t.Context()

	mustCreatePrincipal(t, s, newPrincipal("prn-1", "alice", principal.KindPerson))
	breakGlassPerson(t, s, "prn-2", "glass")

	for _, tc := range []struct {
		id   string
		flag bool
	}{{"prn-1", true}, {"prn-2", false}} {
		p, err := s.GetPrincipal(ctx, tc.id)
		if err != nil {
			t.Fatalf("get principal %q: %v", tc.id, err)
		}

		p.BreakGlass = tc.flag
		p.DisplayName = "renamed"

		if updateErr := s.UpdatePrincipal(ctx, p, entry()); updateErr != nil {
			t.Fatalf("update principal %q: %v", tc.id, updateErr)
		}

		got, err := s.GetPrincipal(ctx, tc.id)
		if err != nil {
			t.Fatalf("get principal %q after the update: %v", tc.id, err)
		}

		if got.BreakGlass == tc.flag || got.DisplayName != "renamed" {
			t.Fatalf("principal %q after the update = %+v, want the new name and the flag %t",
				tc.id, got, !tc.flag)
		}
	}
}

// wantEnabled fails the test unless the principal id exists and is enabled.
func wantEnabled(t *testing.T, s principal.Store, id string) {
	t.Helper()

	got, err := s.GetPrincipal(t.Context(), id)
	if err != nil || !got.DisabledAt.IsZero() {
		t.Fatalf("principal %q = %+v, %v; want present and enabled", id, got, err)
	}
}

// countEnabled returns how many of the principals ids exist and are enabled.
func countEnabled(t *testing.T, s principal.Store, ids ...string) int {
	t.Helper()

	n := 0

	for _, id := range ids {
		got, err := s.GetPrincipal(t.Context(), id)

		switch {
		case errors.Is(err, principal.ErrNotFound):
		case err != nil:
			t.Fatalf("get principal %q: %v", id, err)
		case got.DisabledAt.IsZero():
			n++
		default:
		}
	}

	return n
}

// testNoWorkingBreakGlassRefused proves that a disable and a delete of the last
// enabled break-glass account are refused and change nothing, and that the
// same writes work while a second enabled one remains.
func testNoWorkingBreakGlassRefused(t *testing.T, s principal.Store) {
	t.Helper()

	ctx := t.Context()

	breakGlassPerson(t, s, "prn-1", "first")
	breakGlassPerson(t, s, "prn-2", "second")

	if err := disableWithNotice(ctx, s, "prn-1"); err != nil {
		t.Fatalf("disable of one of two break-glass accounts: %v", err)
	}

	wantErr(t, "disable of the last break-glass account", disableWithNotice(ctx, s, "prn-2"),
		principal.ErrNoWorkingBreakGlass)
	wantErr(t, "delete of the last break-glass account", deleteWithNotice(ctx, s, "prn-2"),
		principal.ErrNoWorkingBreakGlass)

	// Each refused write left the account as it was.
	wantEnabled(t, s, "prn-2")

	// A disabled account does not count, so the account that it left can
	// go once the disabled one is enabled again.
	if err := s.EnablePrincipal(ctx, "prn-1", entry()); err != nil {
		t.Fatalf("enable: %v", err)
	}

	if err := deleteWithNotice(ctx, s, "prn-2"); err != nil {
		t.Fatalf("delete of one of two break-glass accounts: %v", err)
	}

	wantErr(t, "disable of the one break-glass account that is left", disableWithNotice(ctx, s, "prn-1"),
		principal.ErrNoWorkingBreakGlass)
}

// testBreakGlassDisabledOrEndedDoNotCount proves that only an enabled
// break-glass account counts as a second one, and that the delete of a
// disabled break-glass account is not the delete of the last enabled one.
func testBreakGlassDisabledOrEndedDoNotCount(t *testing.T, s principal.Store) {
	t.Helper()

	ctx := t.Context()

	breakGlassPerson(t, s, "prn-1", "enabled")
	breakGlassPerson(t, s, "prn-2", "disabled")
	breakGlassPerson(t, s, "prn-3", "ended")

	if err := deleteWithNotice(ctx, s, "prn-3"); err != nil {
		t.Fatalf("delete of one of three break-glass accounts: %v", err)
	}

	if err := disableWithNotice(ctx, s, "prn-2"); err != nil {
		t.Fatalf("disable of one of two break-glass accounts: %v", err)
	}

	wantErr(t, "disable with a disabled and an ended account left", disableWithNotice(ctx, s, "prn-1"),
		principal.ErrNoWorkingBreakGlass)
	wantErr(t, "delete with a disabled and an ended account left", deleteWithNotice(ctx, s, "prn-1"),
		principal.ErrNoWorkingBreakGlass)

	// The delete of a disabled account takes no enabled one.
	if err := deleteWithNotice(ctx, s, "prn-2"); err != nil {
		t.Fatalf("delete of a disabled break-glass account: %v", err)
	}

	wantEnabled(t, s, "prn-1")
}

// testBreakGlassRuleIsForBreakGlassOnly proves that the rule does not touch
// a principal that is not a break-glass account, with no break-glass
// account in the installation and with one.
func testBreakGlassRuleIsForBreakGlassOnly(t *testing.T, s principal.Store) {
	t.Helper()

	ctx := t.Context()

	mustCreatePrincipal(t, s, newPrincipal("prn-1", "alice", principal.KindPerson))
	mustCreatePrincipal(t, s, newPrincipal("prn-2", "bob", principal.KindPerson))
	breakGlassPerson(t, s, "prn-3", "only")

	if err := s.DisablePrincipal(ctx, "prn-1", entry()); err != nil {
		t.Fatalf("disable of a person that is not a break-glass account: %v", err)
	}

	if err := s.DeletePrincipal(ctx, "prn-2", entry()); err != nil {
		t.Fatalf("delete of a person that is not a break-glass account: %v", err)
	}

	wantEnabled(t, s, "prn-3")
}

// WriteHolder is an optional capability of a store for the parallel cases of
// the break-glass rule. A store that runs one write at a time does not
// implement it. storetest.AuditWriteHolder has the same methods.
type WriteHolder interface {
	// HoldAuditWrites makes each audit append of the store wait until release
	// runs. Reads of the store do not wait. release can run more than once.
	HoldAuditWrites(t *testing.T) (release func())
	// WaitForLockWaiters returns when n transactions of the store wait for a
	// lock.
	WaitForLockWaiters(t *testing.T, n int)
}

// RunParallelWrites is the barrier of the parallel cases of the break-glass
// rule. Another conformance case can use it for its own pair of writes. It
// runs the two writes at the same time and returns their errors in order.
//
// When s is a WriteHolder, the barrier holds the audit appends until both
// writes wait for a lock. A write appends its audit entry after its statement.
// So when the store does not serialize the two writes, both statements see the
// other account as enabled before either one commits, and both succeed: the
// case fails on each run, not only on a lucky interleaving. When the store
// serializes them, one write waits for the lock of the other and the case
// passes. One run is enough: a case does not repeat it in a loop.
//
// The barrier counts the lock waiters of the whole store. Run one pair at a
// time on a store, and do not share the store with another case that writes.
func RunParallelWrites(t *testing.T, s principal.Store, writes [2]func() error) []error {
	t.Helper()

	var (
		wg      sync.WaitGroup
		results [2]error
		start   = make(chan struct{})
	)

	release := func() {}

	holder, holds := s.(WriteHolder)
	if holds {
		release = holder.HoldAuditWrites(t)
	}

	for i := range writes {
		wg.Go(func() {
			<-start

			results[i] = writes[i]()
		})
	}

	close(start)

	if holds {
		holder.WaitForLockWaiters(t, len(writes))
	}

	release()
	wg.Wait()

	return results[:]
}

// testBreakGlassParallel proves that two writes at the same time that each
// take one of the last two enabled break-glass accounts leave one enabled:
// exactly one write is refused.
func testBreakGlassParallel(t *testing.T, s principal.Store) {
	t.Helper()

	breakGlassPerson(t, s, "prn-1", "first")
	breakGlassPerson(t, s, "prn-2", "second")

	results := RunParallelWrites(t, s, [2]func() error{
		func() error { return disableWithNotice(t.Context(), s, "prn-1") },
		func() error { return disableWithNotice(t.Context(), s, "prn-2") },
	})

	assertOneRefused(t, "parallel disables of the last two break-glass accounts", results)

	if got := countEnabled(t, s, "prn-1", "prn-2"); got != 1 {
		t.Fatalf("enabled break-glass accounts after the parallel disables = %d, want 1", got)
	}
}

// testBreakGlassParallelDelete is testBreakGlassParallel for a disable of one
// account at the same time as a delete of the other.
func testBreakGlassParallelDelete(t *testing.T, s principal.Store) {
	t.Helper()

	breakGlassPerson(t, s, "prn-1", "first")
	breakGlassPerson(t, s, "prn-2", "second")

	results := RunParallelWrites(t, s, [2]func() error{
		func() error { return disableWithNotice(t.Context(), s, "prn-1") },
		func() error { return deleteWithNotice(t.Context(), s, "prn-2") },
	})

	assertOneRefused(t, "a disable and a delete of the last two break-glass accounts", results)

	if got := countEnabled(t, s, "prn-1", "prn-2"); got != 1 {
		t.Fatalf("enabled break-glass accounts after the parallel writes = %d, want 1", got)
	}
}

// testBreakGlassParallelNamespaceDelete is testBreakGlassParallelDelete for
// the last two enabled break-glass persons of a namespace. Each row makes two
// namespaces, a and b, with two enabled break-glass persons each, and runs two
// writes at the same time: a disable through the installation port and a
// delete through the namespace port. When both writes end a person of a, the
// store must serialize them, so exactly one write is refused and one person of
// a stays enabled. When the writes end persons of different namespaces, the
// rule of one namespace does not refuse a write in the other, so both writes
// work and each namespace keeps one enabled person.
func testBreakGlassParallelNamespaceDelete(t *testing.T, s principal.Store) {
	t.Helper()

	store, ok := s.(workingBreakGlassStore)
	if !ok {
		t.Skip("the store keeps no namespaces")
	}

	ctx := t.Context()

	disable := func(id string) func() error {
		return func() error { return disableWithNotice(ctx, s, id) }
	}

	remove := func(ns namespace.Name, id string) func() error {
		return func() error { return deleteNamespaceWithNotice(ctx, s, ns, id) }
	}

	person := func(ns namespace.Name, n int) string { return fmt.Sprintf("prn-%s-%d", ns, n) }

	cases := []struct {
		writes  func(a, b namespace.Name) [2]func() error
		name    string
		enabled [2]int
		refused int
	}{
		{
			name: "disable of one and namespace delete of the other",
			writes: func(a, _ namespace.Name) [2]func() error {
				return [2]func() error{disable(person(a, 1)), remove(a, person(a, 2))}
			},
			enabled: [2]int{1, 2},
			refused: 1,
		},
		{
			name: "namespace delete of one and disable of the other",
			writes: func(a, _ namespace.Name) [2]func() error {
				return [2]func() error{remove(a, person(a, 1)), disable(person(a, 2))}
			},
			enabled: [2]int{1, 2},
			refused: 1,
		},
		{
			name: "disable in one namespace and namespace delete in another",
			writes: func(a, b namespace.Name) [2]func() error {
				return [2]func() error{disable(person(a, 1)), remove(b, person(b, 2))}
			},
			enabled: [2]int{1, 1},
			refused: 0,
		},
	}

	// The rows run one after the other: RunParallelWrites counts the lock waiters
	// of the whole store, so a second pair at the same time would confuse it.
	for i, tc := range cases {
		spaces := [2]namespace.Name{
			namespace.Name(fmt.Sprintf("parallel-bg-%d-a", i)),
			namespace.Name(fmt.Sprintf("parallel-bg-%d-b", i)),
		}

		for _, ns := range spaces {
			countCreateNamespace(t, store, ns)
			countNamespaceBreakGlass(t, store, ns, person(ns, 1))
			countNamespaceBreakGlass(t, store, ns, person(ns, 2))
		}

		results := RunParallelWrites(t, s, tc.writes(spaces[0], spaces[1]))

		assertRefused(t, tc.name, results, tc.refused)

		for j, ns := range spaces {
			if got := countEnabled(t, s, person(ns, 1), person(ns, 2)); got != tc.enabled[j] {
				t.Fatalf("%s: enabled break-glass persons of %q = %d, want %d", tc.name, ns, got, tc.enabled[j])
			}
		}
	}
}

// assertOneRefused fails the test unless exactly one of results is
// principal.ErrNoWorkingBreakGlass and the others are nil.
func assertOneRefused(t *testing.T, what string, results []error) {
	t.Helper()

	assertRefused(t, what, results, 1)
}

// assertRefused fails the test unless exactly want of results are
// principal.ErrNoWorkingBreakGlass and the others are nil.
func assertRefused(t *testing.T, what string, results []error, want int) {
	t.Helper()

	refused := 0

	for _, err := range results {
		switch {
		case err == nil:
		case errors.Is(err, principal.ErrNoWorkingBreakGlass):
			refused++
		default:
			t.Fatalf("%s = %v, want nil or ErrNoWorkingBreakGlass", what, err)
		}
	}

	if refused != want {
		t.Fatalf("%s: %d refused (%v), want %d", what, refused, results, want)
	}
}

func testGenericDisableRefused(t *testing.T, s principal.Store) {
	t.Helper()
	breakGlassPerson(t, s, "prn-a", "account-a")
	breakGlassPerson(t, s, "prn-b", "account-b")
	before := len(auditEntries(t, s))
	e := entry()
	e.Object = principal.Ref("prn-a")
	err := s.DisablePrincipal(t.Context(), "prn-a", e)
	wantErr(t, "generic disable", err, principal.ErrBreakGlassNeedsNotice)
	got, err := s.GetPrincipal(t.Context(), "prn-a")
	if err != nil || !got.DisabledAt.IsZero() || len(auditEntries(t, s)) != before {
		t.Fatal("generic disable changed the account or audit")
	}
}

func disableWithNotice(ctx context.Context, s principal.Store, id string) error {
	st, ok := s.(principal.BreakGlassNoticeStore)
	if !ok {
		return principal.ErrBreakGlassNoticeUnavailable
	}
	e := entry()
	e.Object = principal.Ref(id)
	const actor = principal.NoticeActorBootstrap
	n, err := principal.BreakGlassDisableNotice(id, actor, actor, e.At)
	if err != nil {
		return err
	}
	return st.DisableBreakGlassWithNotice(ctx, id, e, n)
}

// deleteWithNotice deletes the break-glass account id of the installation
// with its notice, as the bootstrap actor.
func deleteWithNotice(ctx context.Context, s principal.Store, id string) error {
	st, ok := s.(principal.BreakGlassNoticeStore)
	if !ok {
		return principal.ErrBreakGlassNoticeUnavailable
	}
	e := entry()
	e.Object = principal.Ref(id)
	const actor = principal.NoticeActorBootstrap
	n, err := principal.BreakGlassDeleteNotice(id, actor, actor, e.At)
	if err != nil {
		return err
	}
	return st.DeleteBreakGlassWithNotice(ctx, id, e, n)
}

// deleteNamespaceWithNotice deletes the break-glass account id of the
// namespace ns with its notice and the fence of ns, as the bootstrap actor.
func deleteNamespaceWithNotice(ctx context.Context, s principal.Store, ns namespace.Name, id string) error {
	st, ok := s.(principal.BreakGlassNoticeStore)
	if !ok {
		return principal.ErrBreakGlassNoticeUnavailable
	}
	e := nsEntry(ns)
	e.Object = principal.Ref(id)
	const actor = principal.NoticeActorBootstrap
	n, err := principal.BreakGlassDeleteNotice(id, actor, actor, e.At)
	if err != nil {
		return err
	}
	return st.DeleteNamespaceBreakGlassWithNotice(ctx, id, fenceOf(ns), e, n)
}
