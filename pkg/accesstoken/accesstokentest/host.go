package accesstokentest

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// hostToken returns the first host token tok of principalID made at
// created, that expires an hour later.
func hostToken(id, principalID string, created time.Time) accesstoken.Token {
	return accesstoken.Token{
		CreatedAt:   created,
		ExpiresAt:   created.Add(time.Hour),
		LastUsedAt:  time.Time{},
		RevokedAt:   time.Time{},
		DisabledAt:  time.Time{},
		ID:          id,
		PrincipalID: principalID,
		Name:        tempadmin.HostTokenName,
		Kind:        accesstoken.KindPersonal,
		ReplacedBy:  "",
		CreatedBy:   tempadmin.HostSubject,
		MakerID:     "",
	}
}

// recovery returns a host recovery of the person id, named by subject, at
// the time when.
func recovery(id, subject string, when time.Time) accesstoken.HostRecovery {
	p := principal.Principal{
		CreatedAt: when, UpdatedAt: when, DisabledAt: time.Time{},
		ID: id, Subject: subject, DisplayName: subject,
		Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	g := access.Grant{
		ExpiresAt: nil,
		CreatedAt: when, Condition: nil, Object: identity.ServerObject(), ID: "grt-" + id,
		Role: access.RoleSiteAdministrator, CreatedBy: tempadmin.HostSubject,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}

	rec := tempadmin.TempAdmin{
		CreatedAt:      when,
		ExpiresAt:      when.Add(time.Hour),
		EndedAt:        time.Time{},
		ReviewOpenedAt: time.Time{},
		PrincipalID:    id,
		Subject:        subject,
		CreatedBy:      "operator",
		Reason:         "every administrator lost access",
	}

	tok := hostToken("tok-"+id, id, when)

	return accesstoken.HostRecovery{
		Person: p, PersonEntry: hostEntry(when, principal.Ref(id)),
		Grant: g, GrantEntry: hostEntry(when, access.GrantRef(g)),
		Record: rec, RecordEntry: hostEntry(when, tempadmin.Ref(id)),
		Token: tok, Digest: digest(1), TokenEntry: hostEntry(when, accesstoken.Ref(tok.ID)),
	}
}

// hostEntry returns a valid entry of the host for the object at when.
func hostEntry(when time.Time, object string) audit.Entry {
	e := entryAt("tok-x", when)
	e.Subject = tempadmin.HostSubject
	e.Object = object

	return e
}

func testHostRecovery(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()
	r := recovery("prn-temp", "alice", at(10))

	if err := s.CreateHostRecovery(ctx, &r); err != nil {
		t.Fatalf("host recovery: %v", err)
	}

	if p, err := s.GetPrincipal(ctx, "prn-temp"); err != nil || p.Subject != "alice" {
		t.Fatalf("person = %+v, %v; want alice", p, err)
	}

	rec, err := s.GetTempAdmin(ctx, "prn-temp")
	if err != nil || rec.Reason != r.Record.Reason || !rec.ExpiresAt.Equal(r.Record.ExpiresAt) {
		t.Fatalf("record = %+v, %v; want %+v", rec, err, r.Record)
	}

	equalToken(t, mustGet(t, s, r.Token.ID), r.Token)

	again := recovery("prn-other", "alice", at(11))
	again.Digest = digest(2)
	wantErr(t, "recovery of a taken subject", s.CreateHostRecovery(ctx, &again), principal.ErrAlreadyExists)
}

// testHostRecoveryInMaintenance makes a temporary administrator in maintenance
// mode. A restore that failed after its swap keeps the mode, and the restored
// grants can hold no usable administrator. Then the recovery is the way to the
// person who ends the mode.
func testHostRecoveryInMaintenance(t *testing.T, s Store) {
	t.Helper()

	states, ok := s.(maintenance.Store)
	if !ok {
		t.Skip("the store holds no installation state")
	}

	if err := states.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	r := recovery("prn-maint", "frank", at(10))
	if err := s.CreateHostRecovery(t.Context(), &r); err != nil {
		t.Fatalf("host recovery in maintenance mode: %v", err)
	}

	if _, err := s.GetTempAdmin(t.Context(), "prn-maint"); err != nil {
		t.Fatalf("temporary administrator after the recovery: %v", err)
	}
}

// testHostRecoveryDuringRestore covers the refusal of a host recovery while a
// restore is in the state running: checking or applying. A restore can
// replace the access tables, so the new person could be lost. The store lists
// the running restore, refuses the recovery with ErrRestoreRunning and writes
// nothing. An ended restore does not count.
func testHostRecoveryDuringRestore(running string) func(t *testing.T, s Store) {
	return func(t *testing.T, s Store) {
		t.Helper()

		ctx := t.Context()

		recoverAfterEndedRestores(t, s)

		if err := s.InsertRawRestore(ctx, "rst-running", running); err != nil {
			t.Fatalf("insert restore rst-running: %v", err)
		}

		ids, err := s.RunningRestores(ctx)
		if err != nil || !slices.Equal(ids, []string{"rst-running"}) {
			t.Fatalf("running restores = %v, %v; want rst-running", ids, err)
		}

		r := recovery("prn-during", "dave", at(10))

		err = s.CreateHostRecovery(ctx, &r)
		wantErr(t, "host recovery during a restore", err, accesstoken.ErrRestoreRunning)

		if !strings.Contains(err.Error(), "rst-running") {
			t.Fatalf("host recovery during a restore: err = %q, want the ID of the restore", err)
		}

		requireNoRecovery(t, s, "prn-during")
	}
}

// hostRecoveryWait is how long a host recovery runs before the start of a
// restore that it races commits. A store that orders the recovery after the
// start waits the whole time; a store that reads the restores without that
// order ends before it.
const hostRecoveryWait = 300 * time.Millisecond

// testHostRecoveryDuringRestoreStart covers a host recovery that runs while
// the start of a restore has written its checking row and has not committed.
// The store must order the recovery after the start and then refuse it with
// ErrRestoreRunning. A store that reads the restores at the wrong time sees
// no running restore, makes the person, and the restore then replaces it.
func testHostRecoveryDuringRestoreStart(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	commit, err := s.HoldRestoreStart(ctx, "rst-starting")
	if err != nil {
		t.Fatalf("hold the start of restore rst-starting: %v", err)
	}

	committed := false

	t.Cleanup(func() {
		if committed {
			return
		}

		if cleanupErr := commit(); cleanupErr != nil {
			t.Errorf("end the start of restore rst-starting: %v", cleanupErr)
		}
	})

	r := recovery("prn-racing", "frank", at(10))
	done := make(chan error, 1)

	go func() { done <- s.CreateHostRecovery(ctx, &r) }()

	timer := time.NewTimer(hostRecoveryWait)
	defer timer.Stop()

	select {
	case early := <-done:
		t.Fatalf("host recovery ended before the start of the restore committed: err = %v", early)
	case <-timer.C:
	}

	committed = true

	if err = commit(); err != nil {
		t.Fatalf("commit the start of restore rst-starting: %v", err)
	}

	err = <-done
	wantErr(t, "host recovery that races the start of a restore", err, accesstoken.ErrRestoreRunning)

	requireNoRecovery(t, s, "prn-racing")
}

// testHostRecoveryRestoresUnreadable covers a host recovery whose read of
// the running restores fails. The store fails closed: the recovery returns
// an error and writes nothing.
func testHostRecoveryRestoresUnreadable(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	if err := s.BreakRestores(ctx); err != nil {
		t.Fatalf("break the restores table: %v", err)
	}

	r := recovery("prn-unread", "grace", at(10))

	if err := s.CreateHostRecovery(ctx, &r); err == nil {
		t.Fatal("host recovery with an unreadable restores table: err = nil, want an error")
	}

	requireNoRecovery(t, s, "prn-unread")
}

// recoverAfterEndedRestores stores a succeeded and a failed restore and
// proves that they do not count: the store lists no running restore and
// makes a host recovery.
func recoverAfterEndedRestores(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	for _, row := range []struct{ id, state string }{
		{"rst-ended", "succeeded"},
		{"rst-failed", "failed"},
	} {
		if err := s.InsertRawRestore(ctx, row.id, row.state); err != nil {
			t.Fatalf("insert restore %s: %v", row.id, err)
		}
	}

	if ids, err := s.RunningRestores(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("running restores after two ended restores = %v, %v; want none", ids, err)
	}

	ended := recovery("prn-after", "erin", at(10))
	if err := s.CreateHostRecovery(ctx, &ended); err != nil {
		t.Fatalf("host recovery after the restores ended: %v", err)
	}
}

// requireNoRecovery fails t when the store holds the person or the record of
// the principal id.
func requireNoRecovery(t *testing.T, s Store, id string) {
	t.Helper()

	ctx := t.Context()

	if _, err := s.GetPrincipal(ctx, id); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("person after a refused recovery: err = %v, want principal.ErrNotFound", err)
	}

	if _, err := s.GetTempAdmin(ctx, id); !errors.Is(err, tempadmin.ErrNotFound) {
		t.Fatalf("record after a refused recovery: err = %v, want tempadmin.ErrNotFound", err)
	}
}

func testHostRecoveryRollsBack(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	long := recovery("prn-long", "bob", at(10))
	long.Token.ExpiresAt = long.Record.ExpiresAt.Add(time.Millisecond)

	bad := recovery("prn-bad", "carol", at(10))
	bad.TokenEntry.Subject = ""

	late := recovery("prn-late", "dave", at(10))
	late.Token.CreatedAt = late.Person.CreatedAt.Add(accesstoken.HostFirstTokenWindow + time.Millisecond)

	early := recovery("prn-early", "erin", at(10))
	early.Token.CreatedAt = early.Person.CreatedAt.Add(-time.Millisecond)

	cases := []struct {
		want error
		name string
		r    accesstoken.HostRecovery
	}{
		{name: "token past the record", r: long, want: accesstoken.ErrNotOwnToken},
		{name: "refused entry", r: bad, want: audit.ErrInvalidEntry},
		{name: "token after the window", r: late, want: accesstoken.ErrNotOwnToken},
		{name: "token before the person", r: early, want: accesstoken.ErrNotOwnToken},
	}

	for i := range cases {
		c := &cases[i]
		wantErr(t, c.name, s.CreateHostRecovery(ctx, &c.r), c.want)

		if _, err := s.GetPrincipal(ctx, c.r.Person.ID); !errors.Is(err, principal.ErrNotFound) {
			t.Fatalf("%s: person read = %v, want ErrNotFound", c.name, err)
		}

		if _, err := s.GetTempAdmin(ctx, c.r.Person.ID); !errors.Is(err, tempadmin.ErrNotFound) {
			t.Fatalf("%s: record read = %v, want ErrNotFound", c.name, err)
		}

		if _, err := s.GetToken(ctx, c.r.Token.ID); !errors.Is(err, accesstoken.ErrNotFound) {
			t.Fatalf("%s: token read = %v, want ErrNotFound", c.name, err)
		}
	}
}

func testConcurrentHostRecoveries(t *testing.T, s Store) {
	t.Helper()

	const writers = 2

	errs := make([]error, writers)

	var wg sync.WaitGroup

	for i := range writers {
		wg.Go(func() {
			r := recovery("prn-temp-"+strconv.Itoa(i), "alice", at(10))
			r.Digest = digest(i)
			errs[i] = s.CreateHostRecovery(t.Context(), &r)
		})
	}

	wg.Wait()

	won := 0

	for i, err := range errs {
		id := "prn-temp-" + strconv.Itoa(i)

		switch {
		case err == nil:
			won++

			equalToken(t, mustGet(t, s, "tok-"+id), recovery(id, "alice", at(10)).Token)
		case errors.Is(err, principal.ErrAlreadyExists):
			if _, getErr := s.GetToken(t.Context(), "tok-"+id); !errors.Is(getErr, accesstoken.ErrNotFound) {
				t.Fatalf("token of the refused recovery %d: %v, want ErrNotFound", i, getErr)
			}
		default:
			t.Fatalf("recovery %d: %v, want nil or principal.ErrAlreadyExists", i, err)
		}
	}

	if won != 1 {
		t.Fatalf("%d recoveries won, want 1", won)
	}
}
