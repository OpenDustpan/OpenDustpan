package sessionkeysvc_test

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// access returns access claims issued at now.
func access(now time.Time) session.AccessClaims {
	now = time.UnixMilli(now.UnixMilli()).UTC()

	return session.AccessClaims{
		SignInAt: now, AuthTime: now, MFAAt: time.Time{}, FreshAt: now, IdleDeadline: now.Add(time.Hour),
		AbsoluteDeadline: now.Add(2 * time.Hour), PrincipalID: "prn-alice", SignInID: "sin-abc",
		Provider: "local", FreshKind: session.FreshPasskey, Restriction: session.RestrictionNone, Generation: 1,
		RefreshKey: session.Thumbprint{}, CSRF: session.CSRF{},
		IssuedAt: now, ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	}
}

// seal returns an access value of the ring r at the time of clock.
func seal(t *testing.T, r *sessionkeysvc.Ring, clock *sessionkeytest.Clock) string {
	t.Helper()

	v, err := r.Sealer().SealAccess(t.Context(), access(clock.Now()))
	if err != nil {
		t.Fatalf("SealAccess: %v", err)
	}

	return v
}

// keyIDOf returns the key ID of a sealed value.
func keyIDOf(v string) string {
	return strings.Split(v, ".")[1]
}

// is fails t when err is not target.
func is(t *testing.T, err, target error) {
	t.Helper()

	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}

// ok fails t on err.
func ok(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("error = %v", err)
	}
}

// causes returns the action and the cause of each entry of s, as
// "action cause".
func causes(s *sessionkeytest.MemKeyStore) []string {
	entries := s.Entries()
	out := make([]string, 0, len(entries))

	for i := range entries {
		e := &entries[i]
		cause := ""

		for _, c := range e.Changes {
			if c.Key == "cause" {
				cause = c.New
			}
		}

		out = append(out, strings.TrimSpace(e.Action+" "+cause))
	}

	return out
}

// hasCause reports whether s holds an entry "action cause".
func hasCause(s *sessionkeytest.MemKeyStore, action string, cause sessionkeysvc.KeyCause) bool {
	for _, c := range causes(s) {
		if c == strings.TrimSpace(action+" "+string(cause)) {
			return true
		}
	}

	return false
}

// status returns the status of r.
func status(t *testing.T, r *sessionkeysvc.Ring) sessionkeysvc.RingStatus {
	t.Helper()

	st, err := r.Status(t.Context())
	ok(t, err)

	return st
}

func TestRotation(t *testing.T) {
	t.Parallel()

	t.Run("AVersionAfterThePeriod", rotationAVersionAfterThePeriod)

	t.Run("AVersionAtTheSealCount", rotationAVersionAtTheSealCount)

	t.Run("RetireAllRetiresEachEarlierVersion", rotationRetireAllRetiresEachEarlierVersion)

	t.Run("TwoReplicasOpenEachOthersCookies", rotationTwoReplicasOpenEachOthersCookies)

	t.Run("TwoReplicasThatAddAtOnceAgreeOnOneNewest", rotationTwoReplicasThatAddAtOnceAgreeOnOneNewest)

	t.Run("TheFirstVersionSealsAtOnce", rotationTheFirstVersionSealsAtOnce)
}

func TestRingAudit(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	*h.Days = 1

	h.Advance(t, 24*time.Hour)
	h.Advance(t, session.KeySealDelay)
	h.Advance(t, sessionkeysvc.KeyRetireAfter)
	h.Rotate(t, true)
	h.Store.Empty()
	h.Advance(t, session.KeyReloadInterval)

	want := []string{
		"session:key-added first-start",
		"session:key-added period",
		"session:key-retired superseded",
		"session:keys-rotated administrator",
		"session:key-retired retire-all",
		"session:key-added restore",
	}

	got := causes(h.Store)
	for _, w := range want {
		if !strings.Contains(strings.Join(got, "|"), w) {
			t.Fatalf("entries = %v, want %q", got, w)
		}
	}

	for _, e := range h.Store.Entries() {
		if e.Namespace != audit.ServerScope {
			t.Fatalf("entry %s in scope %s", e.Action, e.Namespace)
		}

		if err := e.Validate(); err != nil {
			t.Fatalf("entry %s: %v", e.Action, err)
		}
	}

	var rotated audit.Entry

	for _, e := range h.Store.Entries() {
		if e.Action == sessionkeysvc.ActionKeysRotated {
			rotated = e
		}
	}

	if rotated.Subject != "user:admin" || rotated.Reason != "a test rotation" {
		t.Fatalf("the rotation entry = %+v, want the actor and the reason", rotated)
	}
}

func TestRetireSuperseded(t *testing.T) {
	t.Parallel()

	t.Run("AtTheBoundAndNotBefore", retireSupersededAtTheBoundAndNotBefore)

	t.Run("TheNewestNeverRetires", retireSupersededTheNewestNeverRetires)

	t.Run("AFailedWriteStillRefusesAndIsRetried", retireSupersededAFailedWriteStillRefusesAndIsRetried)
}

// macOf is a MAC of the plugin purpose and its key ID.
type macOf struct {
	id  string
	mac []byte
}

// pluginMAC returns a MAC of the plugin purpose with the signing key of r.
func pluginMAC(t *testing.T, r *sessionkeysvc.Ring) macOf {
	t.Helper()

	k, err := r.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	ok(t, err)

	return macOf{id: k.KeyID(), mac: k.MAC([]byte("payload"))}
}

func TestRingStart(t *testing.T) {
	t.Parallel()

	t.Run("AVersionThatDoesNotUnwrapStopsTheStart", ringStartAVersionThatDoesNotUnwrapStopsTheStart)

	t.Run("ACiphertextMovedToAnotherIDDoesNotUnwrap", ringStartACiphertextMovedToAnotherIDDoesNotUnwrap)
	t.Run("RefusesVersionOfAnotherWrapper", ringStartRefusesVersionOfAnotherWrapper)

	t.Run("UnknownKeyIDsMakeOneReloadEach10Seconds", ringStartUnknownKeyIDsMakeOneReloadEach10Seconds)

	t.Run("AKeyIDOutsideTheFormMakesNoReload", ringStartAKeyIDOutsideTheFormMakesNoReload)

	t.Run("AVersionBeforeItsSealsFromDoesNotSealOrSign", ringStartAVersionBeforeItsSealsFromDoesNotSealOrSign)

	t.Run("EachNilFieldIsInvalid", ringStartEachNilFieldIsInvalid)
}

// config returns a ring config over store with wrapper and clock.
func config(store session.KeyStore, wrapper interface {
	ID() string
	Wrap(ctx context.Context, key, aad []byte) ([]byte, error)
	Unwrap(ctx context.Context, ciphertext, aad []byte) ([]byte, error)
}, clock *sessionkeytest.Clock,
) sessionkeysvc.RingConfig {
	return sessionkeysvc.RingConfig{
		Store: store, Wrapper: wrapper, Clock: clock.Now,
		Setting: func(context.Context) (sessionkeysvc.RotationSetting, error) {
			return sessionkeysvc.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	}
}

func TestRestoreEndsTheRing(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	v := seal(t, h.Ring, h.Clock)
	mac := pluginMAC(t, h.Ring)

	h.Store.Empty()
	h.Advance(t, session.KeyReloadInterval)

	_, err := h.Ring.Sealer().OpenAccess(t.Context(), v, h.Clock.Now())
	is(t, err, session.ErrCookieKeyUnknown)

	_, err = h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), mac.id)
	is(t, err, session.ErrPurposeKeyUnknown)

	if got := pluginMAC(t, h.Ring).id; got == mac.id {
		t.Fatal("SigningKey names the version of before the restore")
	}

	if !hasCause(h.Store, sessionkeysvc.ActionKeyAdded, sessionkeysvc.KeyCauseRestore) {
		t.Fatalf("entries = %v", causes(h.Store))
	}
}

func TestStaleRingFailsClosed(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	v, err := h.Ring.Sealer().
		SealRefresh(t.Context(), session.RefreshClaims{Claims: access(h.Clock.Now()).Claims, KeyID: ""})
	ok(t, err)

	mac := pluginMAC(t, h.Ring)

	h.Store.SetFailList(true)

	for range 5 {
		h.Clock.Advance(time.Minute)

		if reloadErr := h.Ring.Reload(t.Context()); reloadErr == nil {
			t.Fatal("Reload with the store down = nil")
		}
	}

	_, err = h.Ring.Sealer().OpenRefresh(t.Context(), v)
	ok(t, err)

	h.Clock.Advance(time.Second)

	_, err = h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
	is(t, err, session.ErrRingStale)

	_, err = h.Ring.Sealer().OpenRefresh(t.Context(), v)
	is(t, err, session.ErrRingStale)

	_, err = h.Ring.StateSealer().SealNonce(t.Context(), h.Clock.Now())
	is(t, err, session.ErrRingStale)

	_, err = h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	is(t, err, session.ErrRingStale)

	_, err = h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), mac.id)
	is(t, err, session.ErrRingStale)

	h.Store.SetFailList(false)
	ok(t, h.Ring.Reload(t.Context()))

	_, err = h.Ring.Sealer().OpenRefresh(t.Context(), v)
	ok(t, err)

	if !strings.Contains(h.Logs.String(), "did not reload within its bound") {
		t.Fatalf("no log of the stale ring: %s", h.Logs.String())
	}

	noKeyMaterial(t, h, h.Logs.String())
}

// material returns the texts of each key of the store of h: each version,
// its wrapped form, and the key of each purpose of it, raw, in hex and in
// base64.
func material(t *testing.T, h sessionkeytest.RingHarness) []string {
	t.Helper()

	var out []string

	add := func(b []byte) {
		out = append(out, string(b), hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b)[:20],
			base64.RawURLEncoding.EncodeToString(b)[:20])
	}

	raw := h.Store.Raw()
	for i := range raw {
		w := &raw[i]
		add(w.Ciphertext)

		key, err := h.Wrapper.Unwrap(t.Context(), w.Ciphertext, []byte("session-key\x00"+w.ID))
		ok(t, err)
		add(key)

		for _, p := range append(sessionkeysvc.Purposes(), sessionkeysvc.PurposeTestOnly()) {
			pk, err := hkdf.Key(sha256.New, key, nil, p.String(), 32)
			ok(t, err)
			add(pk)
		}
	}

	return out
}

// noKeyMaterial fails t when text holds a key of the store of h.
func noKeyMaterial(t *testing.T, h sessionkeytest.RingHarness, text string) {
	t.Helper()

	for _, m := range material(t, h) {
		if strings.Contains(text, m) {
			t.Fatalf("the text holds key material: %q", text)
		}
	}
}

func TestNoKeyMaterialInOutput(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	*h.Days = 1

	k, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	ok(t, err)

	h.Advance(t, 24*time.Hour)
	h.Advance(t, session.KeySealDelay+sessionkeysvc.KeyRetireAfter)
	h.Rotate(t, true)

	bad := sessionkeytest.NewMemKeyStore()
	for _, w := range h.Store.Raw() {
		bad.Put(w)
	}

	other := sessionkeytest.NewRingHarness(t)
	_, unwrapErr := sessionkeysvc.NewRing(t.Context(), config(bad, other.Wrapper, h.Clock))
	is(t, unwrapErr, sessionkeysvc.ErrKeyUnwrap)

	_, verifyErr := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), k.KeyID())

	texts := []string{
		h.Logs.String(), unwrapErr.Error(), verifyErr.Error(), fmt.Sprintf("%+v", status(t, h.Ring)),
		fmt.Sprintf("%v %+v %#v %x", k, k, k, k), fmt.Sprintf("%v %+v %x", h.Ring, h.Ring, h.Ring),
		fmt.Sprintf("%+v", h.Store.Entries()),
	}

	for _, text := range texts {
		noKeyMaterial(t, h, text)
	}
}

func rotationAVersionAfterThePeriod(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	*h.Days = 1
	first := h.NewestID(t)

	h.Advance(t, 24*time.Hour-time.Millisecond)

	if h.NewestID(t) != first {
		t.Fatal("a version before the end of the period")
	}

	h.Advance(t, time.Millisecond)

	st := status(t, h.Ring)
	if st.Keys[0].ID == first || st.Keys[0].State != sessionkeysvc.KeyOpening {
		t.Fatalf("keys = %+v, want a new version that waits to seal", st.Keys)
	}

	if !st.Keys[0].SealsFrom.Equal(h.Clock.Now().Add(session.KeySealDelay)) {
		t.Fatalf("SealsFrom = %v, want 5 minutes after now", st.Keys[0].SealsFrom)
	}

	if !hasCause(h.Store, sessionkeysvc.ActionKeyAdded, sessionkeysvc.KeyCausePeriod) {
		t.Fatalf("entries = %v, want an add with the cause period", causes(h.Store))
	}

	// A version that waits to seal stops a second add.
	h.Advance(t, time.Minute)

	if got := len(status(t, h.Ring).Keys); got != 2 {
		t.Fatalf("keys = %d, want 2", got)
	}
}

func rotationAVersionAtTheSealCount(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	r := h.NewReplica(t, h.Clock, 2)

	for range 3 {
		seal(t, r, h.Clock)
	}

	ok(t, r.Reload(t.Context()))

	if !hasCause(h.Store, sessionkeysvc.ActionKeyAdded, sessionkeysvc.KeyCauseSealCount) {
		t.Fatalf("entries = %v, want an add with the cause seal-count", causes(h.Store))
	}
}

func rotationRetireAllRetiresEachEarlierVersion(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Rotate(t, false)
	h.Rotate(t, false)
	id := h.Rotate(t, true)

	st := status(t, h.Ring)
	if len(st.Keys) != 1 || st.Keys[0].ID != id || st.Keys[0].State != sessionkeysvc.KeySealing {
		t.Fatalf("keys = %+v, want only %s, sealing", st.Keys, id)
	}

	if got := len(h.Store.Raw()); got != 4 {
		t.Fatalf("stored versions = %d, want 4", got)
	}
}

func rotationTwoReplicasOpenEachOthersCookies(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	other := h.NewReplica(t, h.Clock, 0)

	_, err := other.Sealer().OpenAccess(t.Context(), seal(t, h.Ring, h.Clock), h.Clock.Now())
	ok(t, err)

	_, err = h.Ring.Sealer().OpenAccess(t.Context(), seal(t, other, h.Clock), h.Clock.Now())
	ok(t, err)
}

func rotationTwoReplicasThatAddAtOnceAgreeOnOneNewest(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	other := h.NewReplica(t, h.Clock, 0)
	h.Clock.Advance(time.Millisecond)

	for _, r := range []*sessionkeysvc.Ring{h.Ring, other} {
		_, err := r.Rotate(
			t.Context(),
			sessionkeysvc.RotateRequest{Reason: "replica", RetireAll: false},
			sessionkeytest.AdminEntry(h.Clock.Now()),
		)
		ok(t, err)
	}

	h.Advance(t, session.KeySealDelay+time.Millisecond)
	ok(t, other.Reload(t.Context()))

	a, b := status(t, h.Ring), status(t, other)
	if a.Keys[0].ID != b.Keys[0].ID || keyIDOf(seal(t, h.Ring, h.Clock)) != keyIDOf(seal(t, other, h.Clock)) {
		t.Fatalf("replicas disagree: %s and %s", a.Keys[0].ID, b.Keys[0].ID)
	}

	if a.Keys[1].State != sessionkeysvc.KeySuperseded {
		t.Fatalf("the other new version is %s, want superseded", a.Keys[1].State)
	}
}

func rotationTheFirstVersionSealsAtOnce(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	st := status(t, h.Ring)
	if len(st.Keys) != 1 || st.Keys[0].State != sessionkeysvc.KeySealing || !st.Keys[0].SealsFrom.Equal(h.Clock.Now()) {
		t.Fatalf("keys = %+v, want one version that seals now", st.Keys)
	}

	if got := causes(h.Store); len(got) != 1 || got[0] != "session:key-added first-start" {
		t.Fatalf("entries = %v", got)
	}
}

func retireSupersededAtTheBoundAndNotBefore(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	old := seal(t, h.Ring, h.Clock)
	oldMAC := pluginMAC(t, h.Ring)

	h.Rotate(t, false)
	h.Advance(t, session.KeySealDelay)

	retire := status(t, h.Ring).Keys[1].RetiresAt
	if !retire.Equal(h.Clock.Now().Add(session.MaxLengthBound + session.KeyReloadInterval)) {
		t.Fatalf("RetiresAt = %v", retire)
	}

	for h.Clock.Now().Add(session.KeyReloadInterval).Before(retire) {
		h.Advance(t, 4*time.Minute)
	}

	h.Clock.Advance(retire.Sub(h.Clock.Now()) - time.Millisecond)
	ok(t, h.Ring.Reload(t.Context()))

	_, err := h.Ring.Sealer().OpenAccess(t.Context(), old, h.Clock.Now())
	is(t, err, session.ErrCookieExpired)

	_, err = h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), oldMAC.id)
	ok(t, err)

	h.Advance(t, time.Millisecond)

	_, err = h.Ring.Sealer().OpenAccess(t.Context(), old, h.Clock.Now())
	is(t, err, session.ErrCookieKeyUnknown)

	_, err = h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), oldMAC.id)
	is(t, err, session.ErrPurposeKeyUnknown)

	if !hasCause(h.Store, sessionkeysvc.ActionKeyRetired, sessionkeysvc.KeyCauseSuperseded) {
		t.Fatalf("entries = %v", causes(h.Store))
	}
}

func retireSupersededTheNewestNeverRetires(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	*h.Days = session.MaxKeyRotationDays
	id := h.NewestID(t)

	for range 10 {
		h.Advance(t, 2*24*time.Hour)
	}

	if h.NewestID(t) != id || len(status(t, h.Ring).Keys) != 1 {
		t.Fatal("the only version changed")
	}
}

func retireSupersededAFailedWriteStillRefusesAndIsRetried(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	mac := pluginMAC(t, h.Ring)
	h.Rotate(t, false)
	h.Advance(t, session.KeySealDelay)

	retire := status(t, h.Ring).Keys[1].RetiresAt

	h.Store.SetFailRetire(true)
	h.Clock.Advance(retire.Sub(h.Clock.Now()) - session.KeyReloadInterval)
	ok(t, h.Ring.Reload(t.Context()))
	h.Clock.Advance(session.KeyReloadInterval)
	ok(t, h.Ring.Reload(t.Context()))

	_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), mac.id)
	is(t, err, session.ErrPurposeKeyUnknown)

	if len(h.Store.Raw()) != 2 || !h.Store.Raw()[0].RetiredAt.IsZero() {
		t.Fatal("the failed write retired the version")
	}

	if !strings.Contains(h.Logs.String(), "retire the superseded session keys") {
		t.Fatalf("no log of the failed write: %s", h.Logs.String())
	}

	h.Store.SetFailRetire(false)
	h.Advance(t, session.KeyReloadInterval)

	if h.Store.Raw()[0].RetiredAt.IsZero() {
		t.Fatal("the next reload did not write the retirement")
	}
}

func ringStartAVersionThatDoesNotUnwrapStopsTheStart(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	other := sessionkeytest.NewRingHarness(t)

	_, err := sessionkeysvc.NewRing(t.Context(), config(h.Store, other.Wrapper, h.Clock))
	is(t, err, sessionkeysvc.ErrKeyUnwrap)

	w := h.Store.Raw()[0]
	if !strings.Contains(err.Error(), w.ID) || !strings.Contains(err.Error(), w.WrapperID) {
		t.Fatalf("error %q does not name %s and %s", err, w.ID, w.WrapperID)
	}

	noKeyMaterial(t, h, err.Error())
}

func ringStartACiphertextMovedToAnotherIDDoesNotUnwrap(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Rotate(t, false)

	raw := h.Store.Raw()
	moved := sessionkeytest.NewMemKeyStore()
	a, b := raw[0], raw[1]
	a.Ciphertext, b.Ciphertext = b.Ciphertext, a.Ciphertext
	moved.Put(a)
	moved.Put(b)

	_, err := sessionkeysvc.NewRing(t.Context(), config(moved, h.Wrapper, h.Clock))
	is(t, err, sessionkeysvc.ErrKeyUnwrap)
}

// ringStartRefusesVersionOfAnotherWrapper relabels a version whose ciphertext
// the wrapper of the ring opens. The ring must refuse it by its stored wrapper
// ID, so a row never opens under a key that it does not name.
func ringStartRefusesVersionOfAnotherWrapper(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	relabeled := sessionkeytest.NewMemKeyStore()
	w := h.Store.Raw()[0]
	w.WrapperID = "builtin-other"
	relabeled.Put(w)

	_, err := sessionkeysvc.NewRing(t.Context(), config(relabeled, h.Wrapper, h.Clock))
	is(t, err, sessionkeysvc.ErrKeyUnwrap)
}

func ringStartUnknownKeyIDsMakeOneReloadEach10Seconds(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	before := h.Store.Lists()

	for i := range 100 {
		_, err := h.Ring.Sealer().OpenRefresh(t.Context(), fmt.Sprintf("v1.sk-%020d.%s", i,
			base64.RawURLEncoding.EncodeToString(make([]byte, 40))))
		is(t, err, session.ErrCookieKeyUnknown)
	}

	if got := h.Store.Lists() - before; got != 1 {
		t.Fatalf("lists = %d, want 1", got)
	}
}

func ringStartAKeyIDOutsideTheFormMakesNoReload(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	before := h.Store.Lists()

	for _, id := range []string{"sk-AAAA", "sk-aaaaaaaaaaaaaaaaaaa", "sk-aaaaaaaaaaaaaaaaaaaa'", "xx-aaaaaaaaaaaaaaaaaaaa"} {
		_, err := h.Ring.Sealer().OpenRefresh(t.Context(), "v1."+id+"."+
			base64.RawURLEncoding.EncodeToString(make([]byte, 40)))
		is(t, err, session.ErrCookieMalformed)

		_, err = h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), id)
		is(t, err, session.ErrInvalid)
	}

	if h.Store.Lists() != before {
		t.Fatal("a key ID outside the form reloaded the ring")
	}
}

func ringStartAVersionBeforeItsSealsFromDoesNotSealOrSign(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	id := h.Rotate(t, false)

	if keyIDOf(seal(t, h.Ring, h.Clock)) == id || pluginMAC(t, h.Ring).id == id {
		t.Fatal("a version sealed or signed before its SealsFrom")
	}
}

func ringStartEachNilFieldIsInvalid(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	for name, change := range map[string]func(c *sessionkeysvc.RingConfig){
		"wrapper": func(c *sessionkeysvc.RingConfig) { c.Wrapper = nil },
		"store":   func(c *sessionkeysvc.RingConfig) { c.Store = nil },
		"clock":   func(c *sessionkeysvc.RingConfig) { c.Clock = nil },
		"setting": func(c *sessionkeysvc.RingConfig) { c.Setting = nil },
		"logger":  func(c *sessionkeysvc.RingConfig) { c.Logger = nil },
		"limit":   func(c *sessionkeysvc.RingConfig) { c.SealCountLimit = session.KeySealCountRotate + 1 },
	} {
		store := sessionkeytest.NewMemKeyStore()
		c := config(store, h.Wrapper, h.Clock)
		change(&c)

		if _, err := sessionkeysvc.NewRing(t.Context(), c); !errors.Is(err, session.ErrInvalid) {
			t.Fatalf("%s: NewRing = %v, want %v", name, err, session.ErrInvalid)
		}

		if len(store.Raw()) != 0 {
			t.Fatalf("%s: NewRing made a version", name)
		}
	}
}

// TestRotateReason proves that the ring alone refuses a rotation with no
// reason, a blank reason, a reason over 500 characters or one with a hidden
// character, and adds no version.
func TestRotateReason(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	for _, reason := range []string{"", "   ", strings.Repeat("r", sessionkeysvc.MaxRotationReason+1), "a\u200bb"} {
		_, err := h.Ring.Rotate(t.Context(), sessionkeysvc.RotateRequest{Reason: reason, RetireAll: true},
			sessionkeytest.AdminEntry(h.Clock.Now()))
		is(t, err, session.ErrInvalid)
	}

	if got := len(h.Store.Raw()); got != 1 {
		t.Fatalf("stored versions = %d after refused rotations, want 1", got)
	}
}

// TestTwoReloadsOfAnEmptiedStoreShareOneVersion proves that two instances
// that reload at the same time after a restore both go on, with one new
// version, and that a rotation still adds a version to a store with one.
func TestTwoReloadsOfAnEmptiedStoreShareOneVersion(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	other := h.NewReplica(t, h.Clock, 0)

	h.Store.Empty()

	errs := make(chan error, 2)

	for _, r := range []*sessionkeysvc.Ring{h.Ring, other} {
		go func() { errs <- r.Reload(t.Context()) }()
	}

	ok(t, errors.Join(<-errs, <-errs))

	keys, err := h.Store.ListKeys(t.Context())
	ok(t, err)

	if len(keys) != 1 || keyIDOf(seal(t, h.Ring, h.Clock)) != keyIDOf(seal(t, other, h.Clock)) {
		t.Fatalf("%d session keys after two reloads, want one that both rings seal with", len(keys))
	}

	h.Advance(t, time.Duration(session.DefaultKeyRotationDays+1)*24*time.Hour)

	if keys, err = h.Store.ListKeys(t.Context()); err != nil || len(keys) != 2 {
		t.Fatalf("%d session keys after the period, %v, want two", len(keys), err)
	}
}
