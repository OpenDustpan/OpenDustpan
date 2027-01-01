package mfasvc_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/principal"
)

// glass is the break-glass account of the rotation tests.
const glass = "prn-glass"

// notBreakGlassCause is the cause of the refusal of a person that is not a
// break-glass account.
const notBreakGlassCause = "the person is not a break-glass account"

// newBreakGlassFixture returns a fixture with the break-glass account glass.
func newBreakGlassFixture(t *testing.T) *fixture {
	t.Helper()

	f := newFixture(t)
	now := f.clock.now()
	p := principal.Principal{
		CreatedAt: now, UpdatedAt: now, DisabledAt: time.Time{}, ID: glass, Subject: glass,
		DisplayName: glass, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: true,
	}

	if err := f.store.CreatePrincipal(t.Context(), p, base(now, principal.Ref(glass))); err != nil {
		t.Fatalf("create principal %s: %v", glass, err)
	}

	return f
}

// newPasskey returns a new passkey for a rotation, with the credential ID
// credential-<suffix>.
func newPasskey(suffix string) mfa.Passkey {
	next := zeroPasskey()
	next.Name = "new-key"
	next.CredentialID = []byte("credential-" + suffix)
	next.PublicKey = mfatest.ValidPublicKey()

	return next
}

// badKeyCause is the cause of the refusal of a public key that is not a COSE
// key of an accepted algorithm.
const badKeyCause = "the public key is not a COSE key of an accepted algorithm"

// countingStore is the store of a fixture that counts each call of the add of
// a break-glass person and of the rotation of a passkey. It passes each call
// to the store.
type countingStore struct {
	*sqlite.Store

	calls *atomic.Int32
}

func (s countingStore) AddBreakGlassPerson(
	ctx context.Context, p principal.Principal, first mfa.Passkey, e audit.Entry,
) error {
	s.calls.Add(1)

	return s.Store.AddBreakGlassPerson(ctx, p, first, e)
}

func (s countingStore) RotatePasskey(
	ctx context.Context, personID, oldID string, next mfa.Passkey, e audit.Entry,
) error {
	s.calls.Add(1)

	return s.Store.RotatePasskey(ctx, personID, oldID, next, e)
}

// countingService returns a service like the one of f, over a countingStore
// of the store of f that counts its calls in calls.
func countingService(t *testing.T, f *fixture, calls *atomic.Int32) *mfasvc.Service {
	t.Helper()

	rp, err := gowebauthn.New(externalURL)
	if err != nil {
		t.Fatalf("relying party: %v", err)
	}

	svc, err := mfasvc.New(mfasvc.Config{
		Store: countingStore{
			Store: f.store,
			calls: calls,
		},
		Used:       f.store,
		Principals: f.store,
		Lanes:      nil,
		RP:         rp,
		Audit:      f.store,
		Now:        f.clock.now,
		Log:        nil,
		Authorizer: nil,
		Reach: &access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store, Collections: nil, Units: nil,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		FreshWindow: testFreshWindow,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// badKeyCall is one call of the service with a passkey: the add of a
// break-glass person or the rotation of the passkey of glass.
type badKeyCall struct {
	name    string
	refused string
	success string
	call    func(t *testing.T, svc *mfasvc.Service, oldID string, next mfa.Passkey) error
}

// badKeyCalls returns the add and the rotation of the service.
func badKeyCalls() []badKeyCall {
	return []badKeyCall{
		{
			name: "add", refused: mfasvc.ActionAddRefused, success: mfasvc.ActionPasskeyAdded,
			call: func(t *testing.T, svc *mfasvc.Service, _ string, next mfa.Passkey) error {
				t.Helper()

				_, _, err := svc.AddBreakGlassPerson(t.Context(), adminActor(glass, "ses-glass"),
					newPersonInput("break-glass-two"), next)

				return err
			},
		},
		{
			name: "rotation", refused: mfasvc.ActionRotateRefused, success: mfasvc.ActionPasskeyRotated,
			call: func(t *testing.T, svc *mfasvc.Service, oldID string, next mfa.Passkey) error {
				t.Helper()

				return svc.RotatePasskey(t.Context(), adminActor(glass, "ses-glass"), glass, oldID, next)
			},
		},
	}
}

// TestBreakGlassServiceRefusesBadKey sends each bad public key to the add and
// to the rotation of the service, as if the HTTP adapter passed it. The
// service refuses it with mfa.ErrInvalid and the cause of its own key check,
// before it calls the store: the store takes no call, the old passkey stays,
// and no success entry exists.
func TestBreakGlassServiceRefusesBadKey(t *testing.T) {
	t.Parallel()

	for _, c := range mfatest.BadPublicKeys() {
		for _, call := range badKeyCalls() {
			t.Run(call.name+" with "+c.Name, func(t *testing.T) {
				t.Parallel()

				f := newBreakGlassFixture(t)
				old := storedPasskey(t, f, storedPasskeyInput{
					personID: glass, id: "pky-old", body: "old-material", name: "old-key",
				})
				persons := len(listPersons(t, f))
				calls := new(atomic.Int32)
				svc := countingService(t, f, calls)

				next := newPasskey("new")
				next.PublicKey = c.Key

				err := call.call(t, svc, old.ID, next)
				f.wantRefusal(t, call.name+" with "+c.Name, err, mfa.ErrInvalid, call.refused)
				wantCauses(t, f, call.refused, badKeyCause)

				if got := calls.Load(); got != 0 {
					t.Fatalf("store calls = %d, want 0: the service refuses the key", got)
				}

				wantNoBreakGlassChange(t, f, old.ID, persons, call.success)
			})
		}
	}
}

// TestBreakGlassKeyRefusalEntry proves that each refusal of a bad public key
// by the service writes exactly one entry with the outcome denied, the refused
// action and the cause of the key check.
func TestBreakGlassKeyRefusalEntry(t *testing.T) {
	t.Parallel()

	for _, call := range badKeyCalls() {
		t.Run(call.name, func(t *testing.T) {
			t.Parallel()
			checkKeyRefusalEntries(t, call)
		})
	}
}

// checkKeyRefusalEntries sends each bad public key to call on one fixture. It
// proves that each refusal adds exactly one entry of the refused action, and
// that each entry is a denial with the cause of the key check.
func checkKeyRefusalEntries(t *testing.T, call badKeyCall) {
	t.Helper()

	f := newBreakGlassFixture(t)
	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})

	for i, c := range mfatest.BadPublicKeys() {
		next := newPasskey("new")
		next.PublicKey = c.Key

		if err := call.call(t, f.svc, old.ID, next); !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("%s with %s = %v, want mfa.ErrInvalid", call.name, c.Name, err)
		}

		if got := len(f.entries(t, call.refused)); got != i+1 {
			t.Fatalf("%s with %s: %s entries = %d, want %d", call.name, c.Name, call.refused, got, i+1)
		}
	}

	entries := f.entries(t, call.refused)
	for i := range entries {
		e := &entries[i]
		if e.Outcome != audit.OutcomeDenied || len(e.Changes) != 1 || e.Changes[0].New != badKeyCause {
			t.Fatalf("%s entry %d = outcome %s, changes %+v; want %s with the cause %q", call.refused, i,
				e.Outcome, e.Changes, audit.OutcomeDenied, badKeyCause)
		}
	}

	wantGlassUnchanged(t, f, old, call.success)
}

// storedPasskeyInput names the passkey of storedPasskey.
type storedPasskeyInput struct {
	personID string
	id       string
	body     string
	name     string
}

// zeroPasskey returns a passkey with every field set to its zero value.
func zeroPasskey() mfa.Passkey {
	return mfa.Passkey{
		CreatedAt: time.Time{}, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "", PersonID: "", Name: "", CredentialID: nil, PublicKey: nil,
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
}

// storedPasskey stores a passkey of the person and returns it.
func storedPasskey(t *testing.T, f *fixture, in storedPasskeyInput) mfa.Passkey {
	t.Helper()

	p := zeroPasskey()
	p.CreatedAt = f.clock.now()
	p.ID = in.id
	p.PersonID = in.personID
	p.Name = in.name
	p.CredentialID = []byte(in.body)
	p.PublicKey = mfatest.ValidPublicKey()

	if _, err := f.store.AddPasskey(t.Context(), p, 0, base(f.clock.now(), "passkey:"+in.id)); err != nil {
		t.Fatalf("add passkey %q: %v", in.id, err)
	}

	return p
}

// TestBreakGlassRotate proves that the service rotates a credential in one
// call, refuses an unknown passkey or one of another person, and writes the
// audit entry of each change.
func TestBreakGlassRotate(t *testing.T) {
	t.Parallel()

	t.Run("rotation by the service", func(t *testing.T) {
		t.Parallel()
		checkRotateByService(t)
	})

	t.Run("unknown id", func(t *testing.T) {
		t.Parallel()
		checkRotateUnknown(t)
	})

	t.Run("audit entry", func(t *testing.T) {
		t.Parallel()
		checkRotateAudit(t)
	})

	t.Run("person that is not a break-glass account", func(t *testing.T) {
		t.Parallel()
		checkRotateNotBreakGlass(t)
	})

	t.Run("ID not valid", func(t *testing.T) {
		t.Parallel()
		checkRotateInvalidID(t)
	})
}

// TestBreakGlassRotateStaleSignInRefused checks the service's own fresh
// sign-in check: a rotation with a stale sign-in, or with a new sign-in whose
// factor gives no fresh step, returns the fresh-step refusal and changes
// nothing. The service reads no fresh-step setting.
// TestBreakGlassRouteFreshStep in the HTTP adapter checks the step with the
// installation setting off.
func TestBreakGlassRotateStaleSignInRefused(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(a *mfasvc.Actor){
		"stale sign-in": func(a *mfasvc.Actor) { a.SignedInAt = a.SignedInAt.Add(-16 * time.Minute) },
		"no fresh step": func(a *mfasvc.Actor) { a.Fresh = false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkRotateNeedsFreshSignIn(t, change)
		})
	}
}

// checkRotateNeedsFreshSignIn rotates with the actor that change makes from a
// good one, and fails unless the service refuses it.
func checkRotateNeedsFreshSignIn(t *testing.T, change func(a *mfasvc.Actor)) {
	t.Helper()

	f := newBreakGlassFixture(t)
	authz, _ := accessPortsOf(t, f)
	svc := windowedService(t, f, authz, testFreshWindow)
	grantInstallationTo(t, f, glass, access.RoleSiteAdministrator, "grt-glass")
	seedCaller(t, f, "prn-site", "corp:site")
	grantInstallationTo(t, f, "prn-site", access.RoleSiteAdministrator, "grt-site")

	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})

	a := reachCaller(f, "prn-site", "corp:site")
	change(a)

	err := svc.RotatePasskey(t.Context(), a, glass, old.ID, newPasskey("new"))
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("rotate = %v, want an error that matches identity.ErrDenied", err)
	}

	refusal := oneRefusal(t, f)
	if changes := refusal.Changes; len(changes) != 1 || changes[0].New != "no fresh sign-in" {
		t.Fatalf("refusal changes = %+v, want the cause of the fresh check", changes)
	}

	wantGlassUnchanged(t, f, old, mfasvc.ActionPasskeyRotated)
}

// TestBreakGlassNilActorRefused proves that the rotation and the add refuse a
// nil Actor with ErrMissingActor and leave the store unchanged: the old
// passkey stays, the new credential and the new person are not stored, and no
// success entry is written. The HTTP adapter always passes an Actor, so this
// check is a defense-in-depth layer: a new caller that passes nil must still
// stop before any store write.
func TestBreakGlassNilActorRefused(t *testing.T) {
	t.Parallel()

	calls := []struct {
		name    string
		success string
		call    func(f *fixture, oldID string) error
	}{
		{name: "rotation", success: mfasvc.ActionPasskeyRotated, call: func(f *fixture, oldID string) error {
			return f.svc.RotatePasskey(t.Context(), nil, glass, oldID, newPasskey("new"))
		}},
		{name: "add", success: mfasvc.ActionPasskeyAdded, call: func(f *fixture, _ string) error {
			_, _, err := f.svc.AddBreakGlassPerson(t.Context(), nil, newPersonInput("break-glass-two"),
				newPasskey("new"))
			return err
		}},
	}

	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newBreakGlassFixture(t)
			old := storedPasskey(t, f, storedPasskeyInput{
				personID: glass, id: "pky-old", body: "old-material", name: "old-key",
			})
			persons := listPersons(t, f)

			if err := tc.call(f, old.ID); !errors.Is(err, mfasvc.ErrMissingActor) {
				t.Fatalf("%s with a nil actor = %v, want ErrMissingActor", tc.name, err)
			}

			wantNoBreakGlassChange(t, f, old.ID, len(persons), tc.success)
		})
	}
}

// wantNoBreakGlassChange proves that the store of f still holds only the old
// passkey of glass, no passkey of the new credential, the same number of
// persons, and no entry of the success action.
func wantNoBreakGlassChange(t *testing.T, f *fixture, oldID string, persons int, success string) {
	t.Helper()

	keys, err := f.store.Passkeys(t.Context(), glass)
	if err != nil || len(keys) != 1 || keys[0].ID != oldID {
		t.Fatalf("passkeys of %q = %+v, %v; want the old one", glass, keys, err)
	}

	_, keyErr := f.store.PasskeyByCredentialID(t.Context(), []byte("credential-new"))
	if !errors.Is(keyErr, mfa.ErrNotFound) {
		t.Fatalf("new passkey err = %v, want ErrNotFound", keyErr)
	}

	if after := listPersons(t, f); len(after) != persons {
		t.Fatalf("persons = %d, want %d", len(after), persons)
	}

	if got := f.entries(t, success); len(got) != 0 {
		t.Fatalf("%s entries = %d, want 0", success, len(got))
	}
}

// checkRotateNotBreakGlass proves that the service refuses the rotation of a
// passkey of a person that is not a break-glass account, before the store,
// and that the old passkey stays.
func checkRotateNotBreakGlass(t *testing.T) {
	t.Helper()

	f := newBreakGlassFixture(t)
	old := storedPasskey(t, f, storedPasskeyInput{
		personID: alice, id: "pky-old", body: "old-material", name: "old-key",
	})

	err := f.svc.RotatePasskey(t.Context(), adminActor(glass, "ses-glass"), alice, old.ID, newPasskey("new"))
	f.wantRefusal(t, "rotate a passkey of a person that is not a break-glass account", err, mfa.ErrNotFound,
		mfasvc.ActionRotateRefused)

	refusals := f.entries(t, mfasvc.ActionRotateRefused)
	if cause := refusals[0].Changes; len(cause) != 1 || cause[0].New != notBreakGlassCause {
		t.Fatalf("refusal changes = %+v, want the cause %q from the service", cause, notBreakGlassCause)
	}

	keys, err := f.store.Passkeys(t.Context(), alice)
	if err != nil || len(keys) != 1 || keys[0].ID != old.ID {
		t.Fatalf("passkeys of %q = %+v, %v; want the old one", alice, keys, err)
	}

	if got := f.entries(t, mfasvc.ActionPasskeyRotated); len(got) != 0 {
		t.Fatalf("rotation entries = %d, want 0", len(got))
	}
}

// checkRotateInvalidID proves that the service refuses a person ID or a
// passkey ID that is not valid, and that the old passkey stays.
func checkRotateInvalidID(t *testing.T) {
	t.Helper()

	f := newBreakGlassFixture(t)
	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})

	cases := []struct {
		name     string
		personID string
		oldID    string
	}{
		{name: "empty person", personID: "", oldID: old.ID},
		{name: "person with a space", personID: "prn glass", oldID: old.ID},
		{name: "person with a line feed", personID: glass + "\n", oldID: old.ID},
		{name: "person too long", personID: "prn-" + strings.Repeat("a", mfa.MaxIDLength), oldID: old.ID},
		{name: "empty passkey", personID: glass, oldID: ""},
		{name: "passkey with a slash", personID: glass, oldID: "pky/old"},
		{name: "passkey with a carriage return", personID: glass, oldID: old.ID + "\r"},
		{name: "passkey too long", personID: glass, oldID: "pky-" + strings.Repeat("a", mfa.MaxIDLength)},
	}

	for i, tc := range cases {
		err := f.svc.RotatePasskey(
			t.Context(), adminActor(glass, "ses-glass"), tc.personID, tc.oldID, newPasskey("new"),
		)
		f.wantRefusal(t, "rotate with "+tc.name, err, mfa.ErrNotFound, mfasvc.ActionRotateRefused)

		// One entry for each case so far: the newest one must be this case.
		refusals := f.entries(t, mfasvc.ActionRotateRefused)
		if len(refusals) != i+1 {
			t.Fatalf("rotate with %s: refusal entries = %d, want %d", tc.name, len(refusals), i+1)
		}

		newest := refusals[len(refusals)-1]
		if cause := newest.Changes; len(cause) != 1 || cause[0].New != "ID not valid" {
			t.Fatalf("rotate with %s: refusal changes = %+v, want the cause of the ID check", tc.name, cause)
		}
	}

	keys, err := f.store.Passkeys(t.Context(), glass)
	if err != nil || len(keys) != 1 || keys[0].ID != old.ID {
		t.Fatalf("passkeys of %q = %+v, %v; want the old one", glass, keys, err)
	}
}

// checkRotateByService rotates the only passkey and proves the stored result.
func checkRotateByService(t *testing.T) {
	t.Helper()

	f := newBreakGlassFixture(t)
	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})

	next := zeroPasskey()
	next.Name = "new-key"
	next.CredentialID = []byte("credential-new")
	next.PublicKey = mfatest.ValidPublicKey()
	next.Transports = []string{mfa.TransportUSB}
	next.BackupEligible = true

	if err := f.svc.RotatePasskey(t.Context(), adminActor(glass, "ses-glass"), glass, old.ID, next); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	keys, err := f.store.Passkeys(t.Context(), glass)
	if err != nil {
		t.Fatalf("list passkeys: %v", err)
	}

	if len(keys) != 1 || keys[0].Name != "new-key" || keys[0].PersonID != glass {
		t.Fatalf("passkeys = %+v, want the new one of %q", keys, glass)
	}

	oldKey, err := f.store.PasskeyByCredentialID(t.Context(), []byte("credential-old"))
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("old passkey = %+v, %v; want ErrNotFound", oldKey, err)
	}
}

// checkRotateUnknown proves that an unknown passkey and one of another person
// leave both people unchanged. Each refusal writes one ActionRotateRefused
// entry with the cause "store refused the rotation", because the store
// refuses the unknown or foreign passkey after the service checks pass.
func checkRotateUnknown(t *testing.T) {
	t.Helper()

	f := newBreakGlassFixture(t)
	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})
	other := storedPasskey(t, f, storedPasskeyInput{
		personID: bob, id: "pky-bob", body: "bob-material", name: "bob-key",
	})

	for _, id := range []string{"pky-missing", other.ID} {
		err := f.svc.RotatePasskey(t.Context(), adminActor(glass, "ses-glass"), glass, id, newPasskey(id))
		if !errors.Is(err, mfa.ErrNotFound) {
			t.Fatalf("rotate %q = %v, want ErrNotFound", id, err)
		}

		f.wantRefusal(t, "rotate "+id, err, mfa.ErrNotFound, mfasvc.ActionRotateRefused)
	}

	refusals := f.entries(t, mfasvc.ActionRotateRefused)
	if len(refusals) != 2 {
		t.Fatalf("rotation refusal entries = %d, want 2", len(refusals))
	}

	for i := range refusals {
		if changes := refusals[i].Changes; len(changes) != 1 || changes[0].New != "store refused the rotation" {
			t.Fatalf("refusal %d changes = %+v, want the cause %q", i, changes, "store refused the rotation")
		}
	}

	keys, err := f.store.Passkeys(t.Context(), glass)
	if err != nil || len(keys) != 1 || keys[0].ID != old.ID {
		t.Fatalf("passkeys of %q = %+v, %v; want the old one", glass, keys, err)
	}

	if keys, err = f.store.Passkeys(t.Context(), bob); err != nil || len(keys) != 1 {
		t.Fatalf("passkeys of %q = %+v, %v; want the passkey of another person", bob, keys, err)
	}
}

// checkRotateAudit proves the success entry of a rotation.
func checkRotateAudit(t *testing.T) {
	t.Helper()

	f := newBreakGlassFixture(t)
	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})

	err := f.svc.RotatePasskey(t.Context(), adminActor(glass, "ses-glass"), glass, old.ID, newPasskey("new"))
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}

	rotated := f.entries(t, mfasvc.ActionPasskeyRotated)
	if len(rotated) != 1 {
		t.Fatalf("rotation entries = %d, want 1", len(rotated))
	}

	keys, err := f.store.Passkeys(t.Context(), glass)
	if err != nil || len(keys) != 1 {
		t.Fatalf("passkeys = %+v, %v; want one", keys, err)
	}

	if rotated[0].Object != mfasvc.Object(keys[0].ID) || rotated[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("rotation entry = %+v, want a success for %q", rotated[0], mfasvc.Object(keys[0].ID))
	}

	checkRotateChanges(t, rotated[0], old.ID, keys[0].ID)
}

// checkRotateChanges proves the old and the new passkey of the entry.
func checkRotateChanges(t *testing.T, entry audit.Entry, oldID, newID string) {
	t.Helper()

	changes := map[string]audit.Change{}
	for _, change := range entry.Changes {
		changes[change.Key] = change
	}

	if got, ok := changes["oldPasskey"]; !ok || got.Old == nil || *got.Old != oldID {
		t.Fatalf("old passkey change = %+v, want %q", got, oldID)
	}

	if got, ok := changes["newPasskey"]; !ok || got.New != newID {
		t.Fatalf("new passkey change = %+v, want %q", got, newID)
	}
}
