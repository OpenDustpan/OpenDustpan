package profiletest_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
)

// recordingNotifier keeps each notification that the service appends.
type recordingNotifier struct {
	mu    sync.Mutex
	notes []notify.Notification
}

func (r *recordingNotifier) Append(_ context.Context, _ namespace.Fence, ns []notify.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.notes = append(r.notes, ns...)

	return nil
}

// purgeFixture is a service over the memory store with a clock that a case
// moves, the authorizer authz and the notifier notes.
type purgeFixture struct {
	fixture

	clock *time.Time
	notes *recordingNotifier
}

func newPurgeFixture(t *testing.T, authz identity.Authorizer) purgeFixture {
	t.Helper()

	f := newFixture(t)
	ns := f.m.namespaces[f.ns]
	ns.ID = namespace.NewID()
	f.m.namespaces[f.ns] = ns
	clock := lifecycleNow()
	notes := &recordingNotifier{mu: sync.Mutex{}, notes: nil}

	svc, err := profile.NewService(profile.Config{
		Store: f.m, Namespaces: memNamespaces{m: f.m}, Sealer: scopedSealer{}, Audit: memAudit{m: f.m},
		Authorizer: authz, Sessions: memSessions{m: f.m}, Evaluator: stubEvaluator{},
		Now: func() time.Time { return clock }, Retention: time.Hour, Notifier: notes, Logger: nil,
	})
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

func purgeGrants(withPurge bool) grants {
	g := grants{"writer": {read, write}, "manager": {read, manage}, "reader": {read}}
	if withPurge {
		g[purgeSubject] = []identity.Action{identity.ActionProfilePurge}
	}

	return g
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

	f := newPurgeFixture(t, purgeGrants(true))
	p := f.deleteOne(t)

	purged, denied, err := f.svc.Purge(t.Context(), purgeActor(t))
	if err != nil || len(purged) != 0 || len(denied) != 0 {
		t.Fatalf("Purge in the window = %v, %v, %v, want nothing purged", purged, denied, err)
	}

	*f.clock = f.clock.Add(time.Hour)

	purged, denied, err = f.svc.Purge(t.Context(), purgeActor(t))
	if err != nil || len(purged) != 1 || purged[0].ID != p.ID || len(denied) != 0 {
		t.Fatalf("Purge after the window = %v, %v, %v, want %s purged", purged, denied, err, p.ID)
	}

	e := lastEntryOf(t, f.fixture)
	if e.Action != string(identity.ActionProfilePurge) || e.Subject != purgeSubject || e.ObjectID != string(p.ID) ||
		e.Outcome != audit.OutcomeSuccess {
		t.Errorf("purge entry = %+v, want profile:purge of %s by %s", e, p.ID, purgeSubject)
	}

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

	f := newPurgeFixture(t, purgeGrants(false))
	p := f.deleteOne(t)
	*f.clock = f.clock.Add(2 * time.Hour)

	purged, denied, err := f.svc.Purge(t.Context(), purgeActor(t))
	if err != nil || len(purged) != 0 || len(denied) != 1 || denied[0].ID != p.ID {
		t.Fatalf("Purge with no grant = %v, %v, %v, want %s denied", purged, denied, err, p.ID)
	}

	e := lastEntryOf(t, f.fixture)
	if e.Action != string(identity.ActionProfilePurge) || e.Outcome != audit.OutcomeDenied ||
		e.ObjectID != string(p.ID) || e.Subject != purgeSubject {
		t.Errorf("denied entry = %+v, want a denied profile:purge of %s", e, p.ID)
	}

	page, err := f.svc.ListDeleted(t.Context(), actor("reader"), profile.DeletedFilter{
		Namespace: f.ns, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 10,
	})
	if err != nil || len(page.Profiles) != 1 {
		t.Errorf("deleted profiles after a denied purge = %+v, %v, want the profile", page, err)
	}
}

func TestDeleteAndRestoreNotify(t *testing.T) {
	t.Parallel()

	f := newPurgeFixture(t, purgeGrants(true))
	p := f.deleteOne(t)

	if _, err := f.svc.Restore(t.Context(), actor("manager"), f.ns, p.ID, ""); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	f.notes.mu.Lock()
	defer f.notes.mu.Unlock()

	if len(f.notes.notes) != 2 {
		t.Fatalf("notifications = %d, want 2", len(f.notes.notes))
	}

	for i, want := range []notify.Type{notify.ProfileDeleted, notify.ProfileRestored} {
		n := f.notes.notes[i]
		if n.Type != want || n.ObjectID != string(p.ID) || n.Subject != "manager" ||
			len(n.Recipients) != 1 || !n.Recipients[0].Admins || n.Validate() != nil {
			t.Errorf("notification %d = %+v, want a valid %s of %s for the administrators", i, n, want, p.ID)
		}
	}

	if f.notes.notes[0].Attributes["purge-after"] != lifecycleNow().Add(time.Hour).Format(time.RFC3339) {
		t.Errorf("purgeAfter = %q, want the end of the window", f.notes.notes[0].Attributes["purge-after"])
	}
}
