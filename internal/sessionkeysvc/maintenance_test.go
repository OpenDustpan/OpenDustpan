package sessionkeysvc_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// Parts of the log lines of the ring.
const (
	logNoKey         = "has no session key"
	logKeyAgain      = "has a session key again"
	logRotationWaits = "due rotation of the session key waits"
	logRetireWaits   = "retirement of superseded session keys waits"
)

// wantLogs fails t when the log of h does not hold text n times.
func wantLogs(t *testing.T, h sessionkeytest.RingHarness, text string, n int) {
	t.Helper()

	if got := strings.Count(h.Logs.String(), text); got != n {
		t.Fatalf("the log holds %q %d times, want %d:\n%s", text, got, n, h.Logs.String())
	}
}

// modeRig is an installation in maintenance mode with no version.
type modeRig struct {
	h sessionkeytest.RingHarness
	// ring is a replica that started in the mode.
	ring *sessionkeysvc.Ring
	// cookie and mac are values from before the restore.
	cookie string
	mac    macOf
}

// emptyInMode returns a harness of an installation in maintenance mode whose
// store holds no version, as after a restore, a cookie and a MAC from before
// it, and a replica that started in the mode.
func emptyInMode(t *testing.T) modeRig {
	t.Helper()

	h := sessionkeytest.NewRingHarness(t)
	cookie, mac := seal(t, h.Ring, h.Clock), pluginMAC(t, h.Ring)

	h.Store.Empty()
	h.Store.SetMaintenance(true)

	return modeRig{h: h, ring: h.NewReplica(t, h.Clock, 0), cookie: cookie, mac: mac}
}

// TestARingWithNoVersionRefuses sends each seal, open, signing key and
// verifying key to a ring that started in maintenance mode with no version.
// Each one is refused, the store stays empty, and the log has one line.
func TestARingWithNoVersionRefuses(t *testing.T) {
	t.Parallel()

	rig := emptyInMode(t)
	h, r := rig.h, rig.ring
	now := h.Clock.Now()
	in := session.RequestClaims{
		Request: session.Request{
			CreatedAt: now, ExpiresAt: now.Add(time.Minute), Provider: "corp", Nonce: "", Verifier: "", ReturnPath: "/",
			MaxAge: 0, HasMaxAge: false,
		},
		StateDigest: session.Digest{}, RefreshKey: [32]byte{},
	}

	for name, c := range map[string]struct {
		run  func(ctx context.Context) error
		want error
	}{
		"seal an access cookie": {want: session.ErrNoSealingKey, run: func(ctx context.Context) error {
			_, err := r.Sealer().SealAccess(ctx, access(now))

			return err
		}},
		"seal a refresh cookie": {want: session.ErrNoSealingKey, run: func(ctx context.Context) error {
			_, err := r.Sealer().SealRefresh(ctx, session.RefreshClaims{Claims: access(now).Claims, KeyID: ""})

			return err
		}},
		"seal a Git host token": {want: session.ErrNoSealingKey, run: func(ctx context.Context) error {
			_, err := r.Sealer().SealForge(ctx, session.ForgeClaims{
				ExpiresAt: now.Add(time.Minute), ConnectionID: "con-1", ForgeUserID: "", SignInID: "", KeyID: "",
				Generation: 0, Token: session.NewForgeToken("t"),
			})

			return err
		}},
		"seal a sign-in request": {want: session.ErrNoSealingKey, run: func(ctx context.Context) error {
			_, err := r.StateSealer().SealRequest(ctx, in)

			return err
		}},
		"seal a pending sign-in": {want: session.ErrNoSealingKey, run: func(ctx context.Context) error {
			_, err := r.StateSealer().SealPending(ctx, session.PendingClaims{
				CreatedAt: now, ExpiresAt: now.Add(time.Minute), AuthTime: time.Time{}, PrincipalID: "", Provider: "",
				DirectoryURL: "", DirectorySubject: "", DirectoryVersion: 0, Restriction: "", Generation: 0, RefreshKey: [32]byte{}, Counts: nil,
			})

			return err
		}},
		"seal a nonce": {want: session.ErrNoSealingKey, run: func(ctx context.Context) error {
			_, err := r.StateSealer().SealNonce(ctx, now)

			return err
		}},
		"sign a URL": {want: session.ErrNoSealingKey, run: func(ctx context.Context) error {
			_, err := r.PurposeKeys().SigningKey(ctx, sessionkeysvc.PurposePluginDownloadURL())

			return err
		}},
		"open a cookie of before": {want: session.ErrCookieKeyUnknown, run: func(ctx context.Context) error {
			_, err := r.Sealer().OpenAccess(ctx, rig.cookie, now)

			return err
		}},
		"verify a URL of before": {want: session.ErrPurposeKeyUnknown, run: func(ctx context.Context) error {
			_, err := r.PurposeKeys().VerifyingKey(ctx, sessionkeysvc.PurposePluginDownloadURL(), rig.mac.id)

			return err
		}},
		"rotate": {want: maintenance.ErrInMaintenance, run: func(ctx context.Context) error {
			_, err := r.Rotate(ctx, sessionkeysvc.RotateRequest{Reason: "test", RetireAll: true},
				sessionkeytest.AdminEntry(now))

			return err
		}},
	} {
		if err := c.run(t.Context()); !errors.Is(err, c.want) {
			t.Errorf("%s = %v, want %v", name, err, c.want)
		}
	}

	if got := len(status(t, r).Keys); got != 0 || len(h.Store.Raw()) != 0 {
		t.Fatalf("the ring holds %d versions and the store %d, want none", got, len(h.Store.Raw()))
	}

	wantLogs(t, h, logNoKey, 1)
	wantLogs(t, h, logKeyAgain, 0)
}

// TestARunningRingDropsItsVersionsInTheMode proves that an instance that runs
// through a restore keeps no version of before it, also while maintenance mode
// refuses a new one.
func TestARunningRingDropsItsVersionsInTheMode(t *testing.T) {
	t.Parallel()

	rig := emptyInMode(t)
	h, cookie := rig.h, rig.cookie
	h.Advance(t, session.KeyReloadInterval)

	_, err := h.Ring.Sealer().OpenAccess(t.Context(), cookie, h.Clock.Now())
	is(t, err, session.ErrCookieKeyUnknown)

	_, err = h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
	is(t, err, session.ErrNoSealingKey)
}

// TestTheFirstVersionAfterTheMode proves that a reload after the mode makes
// one version with its entry, that each replica uses it, and that each one
// logs it once.
func TestTheFirstVersionAfterTheMode(t *testing.T) {
	t.Parallel()

	rig := emptyInMode(t)
	h, a := rig.h, rig.ring
	b := h.NewReplica(t, h.Clock, 0)
	before := len(h.Store.Entries())

	h.Store.SetMaintenance(false)

	var wg sync.WaitGroup

	errs := make(chan error, 2)

	for _, r := range []*sessionkeysvc.Ring{a, b} {
		wg.Go(func() { errs <- r.Reload(t.Context()) })
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		ok(t, err)
	}

	// A third instance starts at the end of the mode.
	third := h.NewReplica(t, h.Clock, 0)

	if got := len(h.Store.Raw()); got != 1 || len(h.Store.Entries()) != before+1 {
		t.Fatalf("the store holds %d versions and %d new entries, want 1 and 1", got, len(h.Store.Entries())-before)
	}

	if !hasCause(h.Store, sessionkeysvc.ActionKeyAdded, sessionkeysvc.KeyCauseRestore) {
		t.Fatalf("entries = %v", causes(h.Store))
	}

	value := seal(t, a, h.Clock)

	for _, r := range []*sessionkeysvc.Ring{a, b, third} {
		_, err := r.Sealer().OpenAccess(t.Context(), value, h.Clock.Now())
		ok(t, err)
	}

	ok(t, a.Reload(t.Context()))
	wantLogs(t, h, logNoKey, 2)
	wantLogs(t, h, logKeyAgain, 2)
}

// TestTheFirstSealAfterTheModeReloads proves that a seal after the mode makes
// the version without a wait for the reload interval, and that the seals in
// the mode try at most once each KeyOnDemandReloadEvery.
func TestTheFirstSealAfterTheModeReloads(t *testing.T) {
	t.Parallel()

	rig := emptyInMode(t)
	h, r := rig.h, rig.ring
	before := h.Store.Lists()

	for range 5 {
		_, err := r.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
		is(t, err, session.ErrNoSealingKey)
	}

	if got := h.Store.Lists() - before; got != 1 {
		t.Fatalf("5 seals in the mode read the store %d times, want 1", got)
	}

	h.Store.SetMaintenance(false)
	h.Clock.Advance(session.KeyOnDemandReloadEvery)
	seal(t, r, h.Clock)
}

// TestARotationOfAnEmptyRingSealsAtOnce proves that a rotation before the
// first reload after the mode leaves no time in which no version seals.
func TestARotationOfAnEmptyRingSealsAtOnce(t *testing.T) {
	t.Parallel()

	rig := emptyInMode(t)
	h, r := rig.h, rig.ring
	h.Store.SetMaintenance(false)

	st, err := r.Rotate(t.Context(), sessionkeysvc.RotateRequest{Reason: "test", RetireAll: false},
		sessionkeytest.AdminEntry(h.Clock.Now()))
	ok(t, err)

	if len(st.Keys) != 1 || st.Keys[0].State != sessionkeysvc.KeySealing {
		t.Fatalf("keys = %+v, want one version that seals", st.Keys)
	}
}

// TestADueRotationWaitsForTheEndOfTheMode proves that a rotation that is due
// does not stop a start in maintenance mode: the ring keeps the version that
// it has, logs once, and rotates after the mode.
func TestADueRotationWaitsForTheEndOfTheMode(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	id := h.NewestID(t)

	h.Store.SetMaintenance(true)
	h.Clock.Advance(31 * 24 * time.Hour)

	r := h.NewReplica(t, h.Clock, 0)
	ok(t, r.Reload(t.Context()))

	if got := status(t, r).Keys; len(got) != 1 || got[0].ID != id || keyIDOf(seal(t, r, h.Clock)) != id {
		t.Fatalf("keys = %+v, want only %s, which seals", got, id)
	}

	wantLogs(t, h, logRotationWaits, 1)
	h.Store.SetMaintenance(false)

	if got := status(t, r).Keys; len(got) != 2 || got[1].ID != id {
		t.Fatalf("keys after the mode = %+v, want a new version before %s", got, id)
	}

	if !hasCause(h.Store, sessionkeysvc.ActionKeyAdded, sessionkeysvc.KeyCausePeriod) {
		t.Fatalf("entries = %v", causes(h.Store))
	}
}

// stayInMode turns maintenance mode on, reloads r some times and turns the
// mode off.
func stayInMode(t *testing.T, h sessionkeytest.RingHarness, r *sessionkeysvc.Ring) {
	t.Helper()

	h.Store.SetMaintenance(true)

	for range 5 {
		h.Clock.Advance(time.Minute)
		ok(t, r.Reload(t.Context()))
	}

	h.Store.SetMaintenance(false)
}

// TestADueRetirementWaitsForTheEndOfTheMode proves that the retirement of a
// superseded version gives one warning and no error for each stay in
// maintenance mode, that the ring gives no key of that version in the mode, and
// that the next reload after the mode retires it.
func TestADueRetirementWaitsForTheEndOfTheMode(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	old := h.NewestID(t)

	h.Clock.Advance(31 * 24 * time.Hour)
	ok(t, h.Ring.Reload(t.Context()))
	h.Clock.Advance(session.KeySealDelay + sessionkeysvc.KeyRetireAfter)

	stayInMode(t, h, h.Ring)
	wantLogs(t, h, logRetireWaits, 1)
	wantLogs(t, h, `"level":"ERROR"`, 0)

	_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), old)
	is(t, err, session.ErrPurposeKeyUnknown)

	if hasCause(h.Store, sessionkeysvc.ActionKeyRetired, sessionkeysvc.KeyCauseSuperseded) {
		t.Fatalf("entries in the mode = %v, want no retirement", causes(h.Store))
	}

	ok(t, h.Ring.Reload(t.Context()))

	if !hasCause(h.Store, sessionkeysvc.ActionKeyRetired, sessionkeysvc.KeyCauseSuperseded) {
		t.Fatalf("entries after the mode = %v, want a retirement", causes(h.Store))
	}
}

// TestEachStayLogsTheWaitOfARotation proves that a second stay in maintenance
// mode logs the wait of a rotation again, also when another replica made the
// rotation after the first stay.
func TestEachStayLogsTheWaitOfARotation(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Clock.Advance(31 * 24 * time.Hour)

	stayInMode(t, h, h.Ring)
	wantLogs(t, h, logRotationWaits, 1)

	h.NewReplica(t, h.Clock, 0)
	ok(t, h.Ring.Reload(t.Context()))
	h.Clock.Advance(31 * 24 * time.Hour)

	stayInMode(t, h, h.Ring)
	wantLogs(t, h, logRotationWaits, 2)
}

// TestEachStayLogsTheWaitOfARetirement proves that a second stay in maintenance
// mode logs the wait of a retirement again, also when another replica stored
// the retirement after the first stay.
func TestEachStayLogsTheWaitOfARetirement(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	for stay := 1; stay <= 2; stay++ {
		h.Clock.Advance(31 * 24 * time.Hour)
		ok(t, h.Ring.Reload(t.Context()))
		h.Clock.Advance(session.KeySealDelay + sessionkeysvc.KeyRetireAfter)

		stayInMode(t, h, h.Ring)
		wantLogs(t, h, logRetireWaits, stay)

		h.NewReplica(t, h.Clock, 0)
		ok(t, h.Ring.Reload(t.Context()))
	}
}

// unavailableStore is a key store that cannot read the installation state.
type unavailableStore struct {
	*sessionkeytest.MemKeyStore
}

func (unavailableStore) AddFirstKey(context.Context, session.WrappedKey, audit.Entry) (bool, error) {
	return false, maintenance.ErrUnavailable
}

// TestAnotherErrorOfTheFirstVersionStopsTheStart proves that only the refusal
// of maintenance mode gives a ring with no version.
func TestAnotherErrorOfTheFirstVersionStopsTheStart(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Store.Empty()

	_, err := sessionkeysvc.NewRing(t.Context(), config(unavailableStore{MemKeyStore: h.Store}, h.Wrapper, h.Clock))
	is(t, err, maintenance.ErrUnavailable)
}
