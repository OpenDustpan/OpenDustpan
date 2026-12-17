package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Subjects of the hostile tests. The authorizer of each test refuses them.
const (
	deniedSubject  = "user:mallory"
	failingSubject = "user:broken"
)

// errAuthorizerDown is the error of the authorizer for failingSubject. Its
// text names a host, which no answer and no entry may carry.
var errAuthorizerDown = errors.New("authorizer store at db.internal is down")

// hostileAuthz denies deniedSubject, fails for failingSubject and allows every
// other principal.
type hostileAuthz struct{}

func (hostileAuthz) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	switch p.Subject {
	case deniedSubject:
		return testAuthz{deny: map[string]bool{deniedSubject: true}}.Authorize(ctx, p, action, obj)
	case failingSubject:
		return errAuthorizerDown
	}

	return nil
}

// hostileProvider returns a download test environment whose authorizer is
// hostileAuthz, and one seeded provider release in acme.
func hostileProvider(t *testing.T) (*dlEnv, registry.Release) {
	t.Helper()

	e := dlNewAuthz(t, nil, hostileAuthz{})

	return e, dlSeed(t, e, registry.KindProvider, []byte("provider"))
}

// onlyServerEntry returns the one installation-scope entry of e, or fails.
func onlyServerEntry(t *testing.T, e *dlEnv) audit.Entry {
	t.Helper()

	got := e.aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("installation entries = %d (%+v), want 1", len(got), got)
	}

	return got[0]
}

// checkEntry checks the action, the outcome and the reason of e.
func checkEntry(t *testing.T, e audit.Entry, action identity.Action, outcome audit.Outcome, reason string) {
	t.Helper()

	if e.Action != string(action) || e.Outcome != outcome || e.Reason != reason {
		t.Fatalf("entry = %s %s %q, want %s %s %q", e.Action, e.Outcome, e.Reason, action, outcome, reason)
	}
}

// TestRegistryChangeStateHostile sends hostile requests straight to
// ChangeState, as if the route did no check. Each case is refused, leaves the
// state as it was, and writes one entry in the installation scope and none in
// the namespace. A case fails when the guard of the service that refuses it
// is removed: the route is not in the test.
func TestRegistryChangeStateHostile(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("r", audit.MaxReasonLen+1)

	cases := []struct {
		name    string
		caller  *service.Caller
		move    func(registry.Release) registry.Move
		reason  string
		want    error
		outcome audit.Outcome
		class   string
	}{
		{"no caller", nil, revokeOf, "unsafe", identity.ErrUnauthenticated, audit.OutcomeDenied, "unauthenticated"},
		{
			"caller with no subject", callerOf(""), revokeOf, "unsafe", identity.ErrUnauthenticated,
			audit.OutcomeDenied, "unauthenticated",
		},
		{
			"no manage grant", callerOf(deniedSubject), revokeOf, "unsafe", identity.ErrDenied,
			audit.OutcomeDenied, "manage-denied",
		},
		{
			"authorizer fails", callerOf(failingSubject), revokeOf, "unsafe", nil,
			audit.OutcomeFailure, "authorize-failed",
		},
		{
			"empty reason", callerOf(subject), revokeOf, "", registry.ErrInvalid,
			audit.OutcomeDenied, "invalid-request",
		},
		{
			"blank reason", callerOf(subject), revokeOf, " \t ", registry.ErrInvalid,
			audit.OutcomeDenied, "invalid-request",
		},
		{
			"reason over the limit", callerOf(subject), revokeOf, long, registry.ErrInvalid,
			audit.OutcomeDenied, "invalid-request",
		},
		{"unknown kind", callerOf(subject), func(r registry.Release) registry.Move {
			m := revokeOf(r)
			m.Address.Kind = "chart"

			return m
		}, "unsafe", registry.ErrInvalid, audit.OutcomeDenied, "invalid-request"},
		{"bad version", callerOf(subject), func(r registry.Release) registry.Move {
			m := revokeOf(r)
			m.Version = "../1.0.0"

			return m
		}, "unsafe", registry.ErrInvalid, audit.OutcomeDenied, "invalid-request"},
		{"target published", callerOf(subject), func(r registry.Release) registry.Move {
			m := revokeOf(r)
			m.Target = registry.Published

			return m
		}, "unsafe", registry.ErrInvalid, audit.OutcomeDenied, "invalid-request"},
		{"unknown namespace", callerOf(subject), func(r registry.Release) registry.Move {
			m := revokeOf(r)
			m.Address.Namespace = "gamma"

			return m
		}, "unsafe", registry.ErrNotFound, audit.OutcomeDenied, "not-found"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e, rel := hostileProvider(t)

			err := e.svc.ChangeState(t.Context(), tc.caller, tc.move(rel), tc.reason)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("ChangeState = %v, want %v", err, tc.want)
			}

			got, getErr := e.store.Get(t.Context(), rel.Address, rel.Version)
			if getErr != nil || got.State != registry.Published {
				t.Fatalf("state after refusal = %v, %v", got.State, getErr)
			}

			checkEntry(t, onlyServerEntry(t, e), identity.ActionRegistryManage, tc.outcome, tc.class)

			if n := len(dlEntries(e)); n != 0 {
				t.Fatalf("namespace entries = %d, want 0", n)
			}
		})
	}
}

// revokeOf returns the move that revokes r.
func revokeOf(r registry.Release) registry.Move {
	return registry.Move{Address: r.Address, Version: r.Version, Target: registry.Revoked}
}

// TestRegistryChangeStateUnknownVersion checks that a move of a version that
// is not present answers registry.ErrNotFound and writes one denied entry in
// the namespace, with the requested state.
func TestRegistryChangeStateUnknownVersion(t *testing.T) {
	t.Parallel()

	e, rel := hostileProvider(t)
	move := revokeOf(rel)
	move.Version = "9.9.9"

	if err := e.svc.ChangeState(t.Context(), e.caller, move, "unsafe"); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("unknown version: %v", err)
	}

	got := dlOnlyEntry(t, e)
	checkEntry(t, got, identity.ActionRegistryManage, audit.OutcomeDenied, "not-found")

	if got.Subject != subject || got.Version != "9.9.9" || len(got.Changes) != 1 ||
		got.Changes[0].New != registry.Revoked.String() {
		t.Fatalf("entry = %+v", got)
	}
}

// TestRegistryRefusedMoveAudit checks, for each kind, that a repeat of the
// current state writes no entry, and that a reverse move and a move out of
// revoked each write one denied entry in the namespace. The store writes the
// entry of a move that it applies, so the audit log of the service holds the
// refusals only.
func TestRegistryRefusedMoveAudit(t *testing.T) {
	t.Parallel()

	for _, kind := range []registry.Kind{registry.KindProvider, registry.KindModule, registry.KindPlugin} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			e, rel := refusedMoveRelease(t, kind)
			move := func(to registry.State) error {
				m := registry.Move{Address: rel.Address, Version: rel.Version, Target: to}

				return e.svc.ChangeState(t.Context(), e.caller, m, "bad release")
			}

			// A provider and a module have no yank, so their first move is a
			// deprecation and they have no earlier state to move back to.
			first, refused := registry.Retracted, 0
			if kind != registry.KindPlugin {
				first = registry.Deprecated
			}

			mustMoveTwice(t, move, first)
			checkEntryCount(t, e.aud, 0)

			if kind == registry.KindPlugin {
				refused = checkReverseRefused(t, e.aud, move)
			}

			mustMoveTwice(t, move, registry.Revoked)
			checkEntryCount(t, e.aud, refused)

			if err := move(registry.Deprecated); !errors.Is(err, registry.ErrRevoked) {
				t.Fatalf("move out of revoked: %v", err)
			}

			checkRefusedMove(t, e.aud, refused+1, registry.Deprecated, "version revoked")

			if n := len(e.aud.serverEntries()); n != 0 {
				t.Fatalf("installation entries = %d, want 0", n)
			}
		})
	}
}

// mustMoveTwice moves to the state to and repeats the move. Both succeed.
func mustMoveTwice(t *testing.T, move func(registry.State) error, to registry.State) {
	t.Helper()

	for range 2 {
		if err := move(to); err != nil {
			t.Fatalf("move to %s: %v", to, err)
		}
	}
}

// checkEntryCount checks that the namespace audit log holds n entries.
func checkEntryCount(t *testing.T, aud *memAudit, n int) {
	t.Helper()

	if got := len(namespaceEntries(aud)); got != n {
		t.Fatalf("namespace entries = %d, want %d", got, n)
	}
}

// refusedMoveRelease returns an environment and one published release of kind
// in acme.
func refusedMoveRelease(t *testing.T, kind registry.Kind) (*env, registry.Release) {
	t.Helper()

	if kind == registry.KindModule {
		e := newEnv(t, false)

		rel, err := e.publishModule("1.0.0", plainZip(t))
		if err != nil {
			t.Fatal(err)
		}

		return e, rel
	}

	e := dlNew(t, nil)

	return e.env, dlSeed(t, e, kind, []byte(string(kind)))
}

// checkRefusedMove checks that the audit log holds n entries and that the last
// one is the denied move of subject to the state to, with the reason class.
func checkRefusedMove(t *testing.T, aud *memAudit, n int, to registry.State, class string) {
	t.Helper()

	got := namespaceEntries(aud)
	if len(got) != n {
		t.Fatalf("namespace entries = %d (%+v), want %d", len(got), got, n)
	}

	last := got[n-1]
	checkEntry(t, last, identity.ActionRegistryManage, audit.OutcomeDenied, class)

	if last.Subject != subject || len(last.Changes) != 1 || last.Changes[0].New != to.String() {
		t.Fatalf("refused move entry = %+v", last)
	}
}

// TestRegistryReadHostile sends hostile requests straight to ShowRelease,
// ListReleases and ListKeys, as if the route did no check. Each case is
// refused with no record in the answer and writes one entry in the
// installation scope and none in the namespace. A case fails when the guard
// of the service that refuses it is removed.
func TestRegistryReadHostile(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		read    hostileRead
		caller  *service.Caller
		want    error
		outcome audit.Outcome
		class   string
	}{
		{
			"show with no caller",
			showRead(nil),
			nil,
			identity.ErrUnauthenticated,
			audit.OutcomeDenied,
			"unauthenticated",
		},
		{
			"show with no grant",
			showRead(nil),
			callerOf(deniedSubject),
			identity.ErrDenied,
			audit.OutcomeDenied,
			"read-denied",
		},
		{
			"show with a failing authorizer", showRead(nil), callerOf(failingSubject), nil,
			audit.OutcomeFailure, "authorize-failed",
		},
		{
			"show of an unknown kind", showRead(func(a *registry.Address, _ *string) { a.Kind = "chart" }),
			callerOf(subject), registry.ErrInvalid, audit.OutcomeDenied, "invalid-request",
		},
		{
			"show of a bad version", showRead(func(_ *registry.Address, v *string) { *v = "1.0.0/../../x" }),
			callerOf(subject), registry.ErrInvalid, audit.OutcomeDenied, "invalid-request",
		},
		{
			"list with no caller",
			listRead(acme),
			nil,
			identity.ErrUnauthenticated,
			audit.OutcomeDenied,
			"unauthenticated",
		},
		{
			"list with no grant", listRead(acme), callerOf(deniedSubject), identity.ErrDenied,
			audit.OutcomeDenied, "read-denied",
		},
		{
			"list with a failing authorizer", listRead(acme), callerOf(failingSubject), nil,
			audit.OutcomeFailure, "authorize-failed",
		},
		{
			"list of an unknown namespace", listRead("gamma"), callerOf(subject), registry.ErrNotFound,
			audit.OutcomeDenied, "not-found",
		},
		{"keys with no caller", keysRead, nil, identity.ErrUnauthenticated, audit.OutcomeDenied, "unauthenticated"},
		{
			"keys with no grant",
			keysRead,
			callerOf(deniedSubject),
			identity.ErrDenied,
			audit.OutcomeDenied,
			"read-denied",
		},
		{
			"keys with a failing authorizer", keysRead, callerOf(failingSubject), nil,
			audit.OutcomeFailure, "authorize-failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e, rel := hostileProvider(t)

			err := tc.read(t, e, rel, tc.caller)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("read = %v, want %v", err, tc.want)
			}

			checkEntry(t, onlyServerEntry(t, e), identity.ActionRegistryRead, tc.outcome, tc.class)

			if n := len(dlEntries(e)); n != 0 {
				t.Fatalf("namespace entries = %d, want 0", n)
			}
		})
	}
}

// hostileRead sends one read of the release rel for c, checks that the
// answer holds no record, and returns the error.
type hostileRead func(t *testing.T, e *dlEnv, rel registry.Release, c *service.Caller) error

// showRead shows rel, after mutate changes its address or version.
func showRead(mutate func(*registry.Address, *string)) hostileRead {
	return func(t *testing.T, e *dlEnv, rel registry.Release, c *service.Caller) error {
		t.Helper()

		addr, version := rel.Address, rel.Version
		if mutate != nil {
			mutate(&addr, &version)
		}

		got, err := e.svc.ShowRelease(t.Context(), c, addr, version)
		if got.Version != "" {
			t.Fatalf("show = %+v", got)
		}

		return err
	}
}

// listRead lists every release of ns.
func listRead(ns namespace.Name) hostileRead {
	return func(t *testing.T, e *dlEnv, _ registry.Release, c *service.Caller) error {
		t.Helper()

		got, err := e.svc.ListReleases(t.Context(), c, ns, service.ListOptions{Include: true})
		if len(got) != 0 {
			t.Fatalf("list = %d releases", len(got))
		}

		return err
	}
}

// keysRead lists the keys of acme.
func keysRead(t *testing.T, e *dlEnv, _ registry.Release, c *service.Caller) error {
	t.Helper()

	got, err := e.svc.ListKeys(t.Context(), c, acme)
	if len(got) != 0 {
		t.Fatalf("keys = %d", len(got))
	}

	return err
}

// TestRegistryRevokedFileAudit checks that a refused download of a file of a
// revoked provider or module writes one denied entry in the namespace, with
// the fixed subject of a signed file URL, and that a repeat in the same window
// writes no second entry. It fails when the entry of openAt is removed.
func TestRegistryRevokedFileAudit(t *testing.T) {
	t.Parallel()

	for _, kind := range []registry.Kind{registry.KindProvider, registry.KindModule} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			e, rel := refusedMoveRelease(t, kind)

			move := registry.Move{Address: rel.Address, Version: rel.Version, Target: registry.Revoked}
			if err := e.svc.ChangeState(t.Context(), e.caller, move, "unsafe"); err != nil {
				t.Fatal(err)
			}

			for range 2 {
				if err := openArchive(t, e, rel); !errors.Is(err, registry.ErrRevoked) {
					t.Fatalf("open revoked file: %v", err)
				}
			}

			checkRevokedFileEntry(t, e.aud, rel)
		})
	}
}

// checkRevokedFileEntry checks that the namespace audit log holds one denied
// read of rel by the fixed subject of a signed file URL.
func checkRevokedFileEntry(t *testing.T, aud *memAudit, rel registry.Release) {
	t.Helper()

	got := namespaceEntries(aud)
	if len(got) != 1 {
		t.Fatalf("namespace entries = %d (%+v), want 1", len(got), got)
	}

	checkEntry(t, got[0], identity.ActionRegistryRead, audit.OutcomeDenied, "version revoked")

	if got[0].Subject != "registry-file-url" || got[0].Namespace != acme ||
		got[0].Object != rel.Address.Label()+"@"+rel.Version || got[0].Version != rel.Version {
		t.Fatalf("revoked file entry = %+v", got[0])
	}
}

// openArchive opens the archive of rel through the file path of its kind,
// closes it when it opens, and returns the error.
func openArchive(t *testing.T, e *env, rel registry.Release) error {
	t.Helper()

	ctx, sum := t.Context(), rel.Archives[0].SHA256

	if rel.Address.Kind == registry.KindModule {
		_, body, err := e.svc.OpenModuleFile(ctx, rel.Address, rel.Version, sum)
		if body != nil {
			closeQuietly(body)
		}

		return err
	}

	_, body, err := e.svc.OpenFile(ctx, rel.Address.Namespace, rel.Address.Name, rel.Version, sum)
	if body != nil {
		closeQuietly(body)
	}

	return err
}

// checkReverseRefused moves a retracted release back to deprecated, requires
// registry.ErrReverseMove and one denied entry, and returns the count of
// refused entries.
func checkReverseRefused(t *testing.T, aud *memAudit, move func(registry.State) error) int {
	t.Helper()

	if err := move(registry.Deprecated); !errors.Is(err, registry.ErrReverseMove) {
		t.Fatalf("reverse move: %v", err)
	}

	checkRefusedMove(t, aud, 1, registry.Deprecated, "reverse move")

	return 1
}
