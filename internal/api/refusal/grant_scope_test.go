package refusal_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errGrantsDown = errors.New("the grant store is down")

// fakeHolders says that the subject holder holds a grant in the namespace team.
type fakeHolders struct{ err error }

func (f fakeHolders) HoldsGrantIn(_ context.Context, p identity.Principal, ns namespace.Name) (bool, error) {
	// A caller of a holder that ignores the error must not get true.
	return p.Subject == "holder" && ns == "team", f.err
}

// TestGrantScopeSelectsTheLog checks the log of a refusal about a namespace for
// a Recorder with the grant scope: the log of the namespace for a caller that
// holds a grant, and the installation scope in each other case.
func TestGrantScopeSelectsTheLog(t *testing.T) {
	t.Parallel()

	team := identity.NamespaceObject("team")

	cases := []struct {
		name     string
		holders  refusal.GrantHolders
		subject  string
		obj      identity.Object
		byClient bool
		want     namespace.Name
	}{
		{"a holder of a grant", fakeHolders{err: nil}, "holder", team, false, "team"},
		{"a caller with no grant", fakeHolders{err: nil}, "stranger", team, false, audit.ServerScope},
		{"no holders", nil, "holder", team, false, audit.ServerScope},
		{"a failed read of the grants", fakeHolders{err: errGrantsDown}, "holder", team, false, audit.ServerScope},
		{"a caller that no credential verified", fakeHolders{err: nil}, "holder", team, true, audit.ServerScope},
		{
			"an unknown namespace",
			fakeHolders{err: nil},
			"holder", identity.NamespaceObject("gone"), false,
			audit.ServerScope,
		},
		{"the installation", fakeHolders{err: nil}, "holder", identity.ServerObject(), false, audit.ServerScope},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, failures := newFakeStore(nil), 0
			rec := newRecorder(t, store, nil, &failures).WithGrantScope(tc.holders)

			rec.RecordKeyed(t.Context(), request(t, "/v1/x"), person(tc.subject), refusal.Denial{
				Action: identity.ActionRegistryRead, Object: tc.obj, Reason: "refused", ReasonWithin: nil, Window: 0,
			}, refusal.KeyHint{Code: "code", ByClient: tc.byClient})

			if len(store.entries) != 1 || failures != 0 {
				t.Fatalf("wrote %d entries and counted %d failures, want 1 and 0", len(store.entries), failures)
			}

			if got := store.entries[0]; got.Namespace != tc.want || got.Object != tc.obj.String() {
				t.Fatalf("entry in %q on %q, want in %q on %q", got.Namespace, got.Object, tc.want, tc.obj)
			}
		})
	}
}

// TestGrantScopeChangesNoOtherRecorder checks that the Recorder that
// WithGrantScope copies keeps its own rule: each refusal about a namespace goes
// to the log of that namespace.
func TestGrantScopeChangesNoOtherRecorder(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, nil, &failures)
	_ = rec.WithGrantScope(nil)

	deny(t, rec, request(t, "/x"), person("stranger"), identity.NamespaceObject("team"))

	if len(store.entries) != 1 || store.entries[0].Namespace != "team" {
		t.Fatalf("entries = %+v, want one in team", store.entries)
	}
}

// TestGrantScopeOfTheFlush lets the window of a flood end, and checks that the
// entry with the count goes to the same log as the entry of the refusal.
func TestGrantScopeOfTheFlush(t *testing.T) {
	t.Parallel()

	for subject, want := range map[string]namespace.Name{"holder": "team", "stranger": audit.ServerScope} {
		t.Run(subject, func(t *testing.T) {
			t.Parallel()

			clock := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
			lim := denylimit.New(denylimit.Config{
				Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
				Now: func() time.Time { return clock },
			})

			store, failures := newFakeStore(nil), 0
			rec := newRecorder(t, store, lim, &failures).WithGrantScope(fakeHolders{err: nil})
			team := identity.NamespaceObject("team")

			for range 3 {
				deny(t, rec, request(t, "/x"), person(subject), team)
			}

			clock = clock.Add(2 * time.Minute)

			// A refusal of another caller flushes the window.
			deny(t, rec, request(t, "/x"), person("other"), identity.ServerObject())

			var flushed []audit.Entry

			for i := range store.entries {
				if store.entries[i].Subject == subject {
					flushed = append(flushed, store.entries[i])
				}
			}

			if len(flushed) != 2 || flushed[0].Namespace != want || flushed[1].Namespace != want {
				t.Fatalf("entries of %s = %+v, want the refusal and the count in %q", subject, flushed, want)
			}
		})
	}
}

// TestGrantScopeKeepsNamespacesApart checks that a caller with no grant cannot
// hide a refusal in one namespace behind a refusal in another one, and that the
// entry with the count names its namespace.
func TestGrantScopeKeepsNamespacesApart(t *testing.T) {
	t.Parallel()

	clock := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	lim := denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
		Now: func() time.Time { return clock },
	})

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, lim, &failures).WithGrantScope(nil)

	for _, ns := range []namespace.Name{"team", "beta", "beta"} {
		deny(t, rec, request(t, "/x"), person("stranger"), identity.NamespaceObject(ns))
	}

	clock = clock.Add(2 * time.Minute)

	rec.Flush(t.Context())

	if len(store.entries) != 3 || store.entries[0].Object != "team" || store.entries[1].Object != "beta" ||
		!strings.HasSuffix(store.entries[2].Object, " in beta") {
		t.Fatalf("entries = %+v, want one on team, one on beta and the count in beta", store.entries)
	}
}

// slowHolders is a grant store that answers only when its context ends.
type slowHolders struct{}

func (slowHolders) HoldsGrantIn(ctx context.Context, _ identity.Principal, _ namespace.Name) (bool, error) {
	<-ctx.Done()

	return true, errGrantsDown
}

// TestSlowGrantsLeaveTimeForTheEntry checks that a grant store that hangs does
// not use up the time of the append.
func TestSlowGrantsLeaveTimeForTheEntry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store, failures := newFakeStore(nil), 0
		rec := newRecorder(t, store, nil, &failures).WithGrantScope(slowHolders{})
		start := time.Now()

		deny(t, rec, request(t, "/x"), person("holder"), identity.NamespaceObject("team"))

		if len(store.entries) != 1 || store.entries[0].Namespace != audit.ServerScope ||
			time.Since(start) > 3*time.Second {
			t.Fatalf("entries after %s = %+v, want one in the installation log", time.Since(start), store.entries)
		}
	})
}
