package profiletest_test

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
)

// purgeFixture is a service over the memory store with a clock that a case
// moves, the authorizer authz and the notifier notes.
type purgeFixture struct {
	fixture

	clock *time.Time
	notes *tagNotes
}

func newPurgeFixture(t *testing.T, authz identity.Authorizer, opts ...profile.Option) purgeFixture {
	t.Helper()

	f := newFixture(t)
	ns := f.m.namespaces[f.ns]
	ns.ID = namespace.NewID()
	f.m.namespaces[f.ns] = ns
	clock := lifecycleNow()
	notes := &tagNotes{Outbox: nil, mu: sync.Mutex{}, notes: nil}

	svc, err := profile.NewService(profile.Config{
		Store: f.m, Namespaces: memNamespaces{m: f.m}, Sealer: scopedSealer{}, Audit: memAudit{m: f.m},
		Authorizer: authz, Sessions: memSessions{m: f.m}, Evaluator: stubEvaluator{},
		Now: func() time.Time { return clock }, Retention: time.Hour, Notifier: notes, Logger: nil,
	}, opts...)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	f.svc = svc

	return purgeFixture{fixture: f, clock: &clock, notes: notes}
}

// purgeSubject is the subject of the principal of the purge.
const purgeSubject = "housekeeping:profile-purge"

// purgeActor is the principal of the housekeeping purpose profile-purge.
func purgeActor(t *testing.T) *profile.Actor {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("profile-purge")
	if !ok {
		t.Fatal("no housekeeping purpose profile-purge")
	}

	return &profile.Actor{Principal: principal.Housekeeping(purpose), By: auditTemplate()}
}

// purgeGrants are the grants of the fixture with the grant of the purge.
func purgeGrants() grants {
	g := noPurgeGrants()
	g[purgeSubject] = []identity.Action{identity.ActionProfilePurge}

	return g
}

// noPurgeGrants are the grants of the fixture with no grant of the purge.
func noPurgeGrants() grants {
	return grants{"writer": {read, write}, "manager": {read, manage}, "reader": {read}}
}

// deleteAt creates a profile, deletes it at the clock of f and returns it.
func (f purgeFixture) deleteOne(t *testing.T) profile.Profile {
	t.Helper()

	p := f.create(t)

	err := f.svc.Delete(t.Context(), actor("manager"), f.target(profile.RefByID(p.ID)),
		profile.Removal{IfLatest: 0, Reason: ""})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}

	return p
}

func TestPurgeRemovesExpiredProfiles(t *testing.T) {
	t.Parallel()

	f := newPurgeFixture(t, purgeGrants())
	p := f.deleteOne(t)

	purged, err := f.svc.Purge(t.Context(), purgeActor(t))
	if err != nil || len(purged) != 0 {
		t.Fatalf("Purge in the window = %v, %v, want nothing purged", purged, err)
	}

	*f.clock = f.clock.Add(time.Hour)

	purged, err = f.svc.Purge(t.Context(), purgeActor(t))
	if err != nil || len(purged) != 1 || purged[0].ID != p.ID {
		t.Fatalf("Purge after the window = %v, %v, want %s purged", purged, err, p.ID)
	}

	wantPurgeEntry(t, f, p.ID, audit.OutcomeSuccess)

	_, err = f.svc.Restore(t.Context(), actor("manager"), f.ns, p.ID, "")
	if !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("Restore after the purge: error = %v, want ErrNotFound", err)
	}
}

// TestPurgeNeedsTheGrant is the removal test and the denial entry test of the
// check of profile:purge in the purge: with no grant the purge keeps the
// profile and writes an entry with the outcome denied.
func TestPurgeNeedsTheGrant(t *testing.T) {
	t.Parallel()

	f := newPurgeFixture(t, noPurgeGrants())
	p := f.deleteOne(t)
	*f.clock = f.clock.Add(2 * time.Hour)

	purged, err := f.svc.Purge(t.Context(), purgeActor(t))
	if err != nil || len(purged) != 0 {
		t.Fatalf("Purge with no grant = %v, %v, want nothing purged", purged, err)
	}

	wantPurgeEntry(t, f, p.ID, audit.OutcomeDenied)

	page, err := f.svc.ListDeleted(t.Context(), actor("reader"), profile.DeletedFilter{
		Namespace: f.ns, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 10,
	})
	if err != nil || len(page.Profiles) != 1 {
		t.Errorf("deleted profiles after a denied purge = %+v, %v, want the profile", page, err)
	}
}

// TestDeniedPurgeCountsItsLostEntry denies a purge while the audit store is down.
// The pass fails, the profile stays, and the server counts the lost entry.
func TestDeniedPurgeCountsItsLostEntry(t *testing.T) {
	t.Parallel()

	var lost atomic.Int64

	f := newPurgeFixture(t, noPurgeGrants(), profile.WithLostRefusalCount(func() { lost.Add(1) }))
	f.deleteOne(t)
	*f.clock = f.clock.Add(2 * time.Hour)
	f.m.failAppend = true

	purged, err := f.svc.Purge(t.Context(), purgeActor(t))
	if !errors.Is(err, errAppend) || len(purged) != 0 {
		t.Errorf("Purge = %v, %v, want the fault of the entry and nothing purged", purged, err)
	}

	if n := lost.Load(); n != 1 {
		t.Errorf("lost entries = %d, want 1", n)
	}
}

// wantPurgeEntry checks that the newest audit entry is a profile:purge of id
// by the principal of the purge, with outcome.
func wantPurgeEntry(t *testing.T, f purgeFixture, id profile.ID, outcome audit.Outcome) {
	t.Helper()

	e := lastEntryOf(t, f.fixture)
	if e.Action != string(identity.ActionProfilePurge) || e.Subject != purgeSubject || e.ObjectID != string(id) ||
		e.Outcome != outcome {
		t.Errorf(
			"purge entry = %+v, want a profile:purge of %s by %s with the outcome %s",
			e,
			id,
			purgeSubject,
			outcome,
		)
	}
}

func TestDeleteAndRestoreNotify(t *testing.T) {
	t.Parallel()

	f := newPurgeFixture(t, purgeGrants())
	p := f.deleteOne(t)

	if _, err := f.svc.Restore(t.Context(), actor("manager"), f.ns, p.ID, ""); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	notes := f.notes.all()

	if len(notes) != 2 {
		t.Fatalf("notifications = %d, want 2", len(notes))
	}

	for i, want := range []notify.Type{notify.ProfileDeleted, notify.ProfileRestored} {
		n := notes[i]
		if n.Type != want || n.ObjectID != string(p.ID) || n.Subject != "manager" ||
			len(n.Recipients) != 1 || !n.Recipients[0].Admins || n.Validate() != nil {
			t.Errorf("notification %d = %+v, want a valid %s of %s for the administrators", i, n, want, p.ID)
		}
	}

	if notes[0].Attributes["purge-after"] != lifecycleNow().Add(time.Hour).Format(time.RFC3339) {
		t.Errorf("purgeAfter = %q, want the end of the window", notes[0].Attributes["purge-after"])
	}
}

// TestPurgeSkipsADeniedNamespace holds more expired profiles than one page
// in acme, whose purge grant is gone, and one later expired profile in beta,
// whose grant stays. One pass purges the profile of beta: the denied
// namespace does not stop the purge of the other namespaces. The pass writes
// one denied entry for acme and keeps each profile of acme.
func TestPurgeSkipsADeniedNamespace(t *testing.T) {
	t.Parallel()

	g := noPurgeGrants()
	g[purgeSubject+" "+identity.NamespaceObject("beta").String()] = []identity.Action{identity.ActionProfilePurge}

	f := newPurgeFixture(t, g)
	beta := f.m.namespaces[f.ns]
	beta.Name, beta.ID = "beta", namespace.NewID()
	f.m.namespaces["beta"] = beta

	for i := range profile.MaxPurgePage + 5 {
		p, _, err := f.svc.Create(t.Context(), actor("writer"), f.ns,
			newProfileInput(fmt.Sprintf("app-%03d", i), secretDoc, ""))
		if err != nil {
			t.Fatalf("Create in acme: %v", err)
		}

		err = f.svc.Delete(t.Context(), actor("manager"), f.target(profile.RefByID(p.ID)),
			profile.Removal{IfLatest: 0, Reason: ""})
		if err != nil {
			t.Fatalf("Delete in acme: %v", err)
		}
	}

	*f.clock = f.clock.Add(30 * time.Minute)

	late, _, err := f.svc.Create(t.Context(), actor("writer"), "beta", newProfileInput("late", secretDoc, ""))
	if err != nil {
		t.Fatalf("Create in beta: %v", err)
	}

	err = f.svc.Delete(t.Context(), actor("manager"), profile.Target{Namespace: "beta", Ref: profile.RefByID(late.ID)},
		profile.Removal{IfLatest: 0, Reason: ""})
	if err != nil {
		t.Fatalf("Delete in beta: %v", err)
	}

	*f.clock = f.clock.Add(2 * time.Hour)
	denied := purgeEntriesWith(f, audit.OutcomeDenied)

	purged, err := f.svc.Purge(t.Context(), purgeActor(t))
	if err != nil || len(purged) != 1 || purged[0].ID != late.ID {
		t.Fatalf("Purge = %v, %v, want late of beta", purged, err)
	}

	if got := purgeEntriesWith(f, audit.OutcomeDenied); got != denied+1 {
		t.Errorf("denied purge entries = %d, want %d", got, denied+1)
	}
}

// purgeEntriesWith counts the profile:purge entries of acme with outcome.
func purgeEntriesWith(f purgeFixture, outcome audit.Outcome) int {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()

	n := 0

	entries := f.m.entries[f.ns]
	for i := range entries {
		if entries[i].Action == string(identity.ActionProfilePurge) && entries[i].Outcome == outcome {
			n++
		}
	}

	return n
}
