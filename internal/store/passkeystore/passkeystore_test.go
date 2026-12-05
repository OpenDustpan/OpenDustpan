package passkeystore_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/passkeystore"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/principal"
)

// row returns a row that every check passes.
func row() passkeystore.Row {
	return passkeystore.Row{
		ID: "pky-1", PrincipalID: "prn-1", Name: "laptop", Transports: "usb,internal",
		CredentialID: []byte("credential"), PublicKey: mfatest.ValidPublicKey(), AAGUID: make([]byte, 16),
		SignCount: 7, CreatedAtMs: 1_000, LastUsedAtMs: 0, SuspendedAtMs: 0, BackupEligible: true,
	}
}

// TestPasskeyOfReadsAGoodRow checks the read of a row that a write made.
func TestPasskeyOfReadsAGoodRow(t *testing.T) {
	t.Parallel()

	p, err := passkeystore.PasskeyOf(row())
	if err != nil {
		t.Fatalf("passkey of a good row: %v", err)
	}

	if p.SignCount != 7 || len(p.Transports) != 2 || !p.LastUsedAt.IsZero() || !p.SuspendedAt.IsZero() {
		t.Fatalf("passkey = %+v, want counter 7, two transports and no use", p)
	}
}

// TestPasskeyOfRefusesAChangedRow sends rows that no write makes, as a
// restored backup or another version could hold them. Each fails with
// mfa.ErrInvalid, so no such row reaches a ceremony.
func TestPasskeyOfRefusesAChangedRow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		change func(r *passkeystore.Row)
		name   string
	}{
		{name: "negative counter", change: func(r *passkeystore.Row) { r.SignCount = -1 }},
		{name: "counter above 32 bits", change: func(r *passkeystore.Row) { r.SignCount = math.MaxUint32 + 1 }},
		{name: "no time of the add", change: func(r *passkeystore.Row) { r.CreatedAtMs = 0 }},
		{name: "negative suspension", change: func(r *passkeystore.Row) { r.SuspendedAtMs = -5 }},
		{name: "short AAGUID", change: func(r *passkeystore.Row) { r.AAGUID = []byte{1} }},
		{name: "unknown transport", change: func(r *passkeystore.Row) { r.Transports = "usb,telepathy" }},
		{name: "empty transport", change: func(r *passkeystore.Row) { r.Transports = "usb,,nfc" }},
		{name: "ID with no prefix", change: func(r *passkeystore.Row) { r.ID = "key-1" }},
		{name: "name with a line break", change: func(r *passkeystore.Row) { r.Name = "a\nb" }},
		{name: "long key", change: func(r *passkeystore.Row) {
			r.PublicKey = []byte(strings.Repeat("k", mfa.MaxPublicKeyBytes+1))
		}},
		{name: "no credential ID", change: func(r *passkeystore.Row) { r.CredentialID = nil }},
		{name: "key that is not a COSE key", change: func(r *passkeystore.Row) { r.PublicKey = []byte("key") }},
	}

	for _, c := range cases {
		r := row()
		c.change(&r)

		if _, err := passkeystore.PasskeyOf(r); !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", c.name, err)
		}
	}
}

// TestChallengeOfRefusesAChangedRow sends challenge rows that no write
// makes. Each fails with mfa.ErrInvalid, so no such row starts a ceremony.
func TestChallengeOfRefusesAChangedRow(t *testing.T) {
	t.Parallel()

	good := passkeystore.ChallengeRow{
		Digest: strings.Repeat("a", 64), Kind: "fresh", PrincipalID: "prn-1", PendingID: "", SessionID: "ses-1",
		Source: "", SourceGroup: "", CreatedAtMs: 1_000, ExpiresAtMs: 2_000,
	}

	if _, err := passkeystore.ChallengeOf(good); err != nil {
		t.Fatalf("challenge of a good row: %v", err)
	}

	cases := []struct {
		change func(r *passkeystore.ChallengeRow)
		name   string
	}{
		{name: "unknown kind", change: func(r *passkeystore.ChallengeRow) { r.Kind = "admin" }},
		{name: "long lifetime", change: func(r *passkeystore.ChallengeRow) { r.ExpiresAtMs = 10_000_000 }},
		{name: "sign-in with a person", change: func(r *passkeystore.ChallengeRow) { r.Kind = "sign-in" }},
		{name: "fresh with no session", change: func(r *passkeystore.ChallengeRow) { r.SessionID = "" }},
		{name: "person with a quote", change: func(r *passkeystore.ChallengeRow) { r.PrincipalID = "prn-1'" }},
	}

	for _, c := range cases {
		r := good
		c.change(&r)

		if _, err := passkeystore.ChallengeOf(r); !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", c.name, err)
		}
	}
}

// looseTx is a Tx whose delete ignores the person, as a changed adapter
// could. Each other method answers for one person prn-1 with no local user
// and two live passkeys of prn-2.
type looseTx struct {
	deleted *int
}

func (looseTx) LockPrincipal(context.Context, string) (passkeystore.Principal, error) {
	return passkeystore.Principal{Kind: string(principal.KindPerson), BreakGlass: false}, nil
}

func (looseTx) LocalUserOf(context.Context, string) (passkeystore.LocalUser, error) {
	return passkeystore.LocalUser{PasswordHash: "", Demo: false}, passkeystore.ErrNoRow
}

func (looseTx) CountPasskeys(context.Context, string) (int64, error) { return 2, nil }

func (looseTx) CountLivePasskeys(context.Context, string) (int64, error) { return 2, nil }

func (looseTx) PasskeyByID(context.Context, string) (passkeystore.Row, error) {
	r := row()
	r.PrincipalID = "prn-2"

	return r, nil
}

func (looseTx) PasskeyByCredentialID(context.Context, []byte) (passkeystore.Row, error) {
	return passkeystore.Row{}, passkeystore.ErrNoRow
}

func (looseTx) ListPasskeys(context.Context, string) ([]passkeystore.Row, error) { return nil, nil }

func (looseTx) CreatePasskey(context.Context, passkeystore.Row) (int64, error) { return 0, nil }

func (looseTx) CreatePrincipal(context.Context, principal.Principal) (int64, error) { return 0, nil }

func (t looseTx) DeletePasskey(context.Context, string, string) (int64, error) {
	*t.deleted++

	return 1, nil
}

func (looseTx) RecordUse(context.Context, string, int64, int64) (int64, error) { return 0, nil }

func (looseTx) Suspend(context.Context, string, int64) (int64, error) { return 0, nil }

func (looseTx) CreateChallenge(context.Context, passkeystore.ChallengeRow) (int64, error) {
	return 0, nil
}

func (looseTx) DeleteExpiredChallenges(context.Context, int64) (int64, error) { return 0, nil }

func (looseTx) CountOpenChallenges(context.Context, string, int64) (int64, error) { return 0, nil }

func (looseTx) LockSignInChallenges(context.Context) error { return nil }

func (looseTx) CountOpenChallengesBySourceGroup(context.Context, string, string, int64) (int64, error) {
	return 0, nil
}

func (looseTx) CountOpenChallengesBySource(context.Context, string, string, int64) (int64, error) {
	return 0, nil
}

func (looseTx) TakeChallenge(context.Context, string) (passkeystore.ChallengeRow, error) {
	return passkeystore.ChallengeRow{}, passkeystore.ErrNoRow
}

// TestRemoveChecksTheOwnerItself checks the owner check of a removal alone:
// the delete of the Tx ignores the person, so only the check of the row
// stops a removal of a passkey of another person.
func TestRemoveChecksTheOwnerItself(t *testing.T) {
	t.Parallel()

	deleted := 0

	err := passkeystore.RemovePasskey(t.Context(), looseTx{deleted: &deleted}, "prn-1", "pky-1")
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("remove a passkey of another person: err = %v, want ErrNotFound", err)
	}

	if deleted != 0 {
		t.Fatalf("deletes = %d, want 0", deleted)
	}
}

// racedTx is a Tx of a break-glass person prn-1 who owns the passkey pky-1
// when the rotation reads it, and whose delete then removes no row, as if
// another transaction had removed the passkey in between. It counts the
// inserts.
type racedTx struct {
	*looseTx

	created *int
}

func (racedTx) LockPrincipal(context.Context, string) (passkeystore.Principal, error) {
	return passkeystore.Principal{Kind: string(principal.KindPerson), BreakGlass: true}, nil
}

func (racedTx) PasskeyByID(context.Context, string) (passkeystore.Row, error) {
	return row(), nil
}

func (racedTx) DeletePasskey(context.Context, string, string) (int64, error) { return 0, nil }

func (t racedTx) CreatePasskey(context.Context, passkeystore.Row) (int64, error) {
	*t.created++

	return 1, nil
}

// TestRotateChecksTheDeleteCount checks the count of the delete of a rotation
// alone: the owner check passes and the delete removes no row, so only the
// count check stops the insert of the new passkey.
func TestRotateChecksTheDeleteCount(t *testing.T) {
	t.Parallel()

	deleted, created := 0, 0
	tx := racedTx{looseTx: &looseTx{deleted: &deleted}, created: &created}

	next := mfa.Passkey{
		CreatedAt: time.Time{}, LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-2", PersonID: "prn-1",
		Name: "new", CredentialID: nil, PublicKey: nil, Transports: nil, AAGUID: [16]byte{}, SignCount: 0,
		BackupEligible: false,
	}

	err := passkeystore.RotatePasskey(t.Context(), tx, "prn-1", "pky-1", next)
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("rotate when the delete removes no row: err = %v, want ErrNotFound", err)
	}

	if *tx.created != 0 {
		t.Fatalf("inserts = %d, want 0", *tx.created)
	}
}

// rotateTx is a Tx of a person prn-1 who owns the passkey pky-1. The person
// is a break-glass account unless notBreakGlass is set, and the passkey is
// suspended when suspendedAtMs is not zero. Each delete removes one row and
// each insert stores one row, and the Tx counts both.
type rotateTx struct {
	*looseTx

	created       *int
	suspendedAtMs int64
	notBreakGlass bool
}

func (t rotateTx) LockPrincipal(context.Context, string) (passkeystore.Principal, error) {
	return passkeystore.Principal{Kind: string(principal.KindPerson), BreakGlass: !t.notBreakGlass}, nil
}

func (t rotateTx) PasskeyByID(context.Context, string) (passkeystore.Row, error) {
	r := row()
	r.SuspendedAtMs = t.suspendedAtMs

	return r, nil
}

func (t rotateTx) DeletePasskey(context.Context, string, string) (int64, error) {
	*t.deleted++

	return 1, nil
}

func (t rotateTx) CreatePasskey(context.Context, passkeystore.Row) (int64, error) {
	*t.created++

	return 1, nil
}

// TestRotatePasskeyChecksItself sends hostile inputs to the rotation helper
// alone. The Tx accepts each delete and each insert, so only the check of the
// helper stops the rotation. The first row checks that the fake rotates a
// good passkey, so that each hostile row fails for its own check only.
func TestRotatePasskeyChecksItself(t *testing.T) {
	t.Parallel()

	cases := []struct {
		wantErr       error
		next          func(k *mfa.Passkey)
		name          string
		suspendedAtMs int64
		wantWrites    int
		notBreakGlass bool
	}{
		{
			wantErr: nil, next: func(*mfa.Passkey) {}, name: "a good rotation",
			suspendedAtMs: 0, wantWrites: 1, notBreakGlass: false,
		},
		{
			wantErr: mfa.ErrInvalid, next: func(k *mfa.Passkey) { k.PersonID = "prn-2" },
			name: "a new passkey of another person", suspendedAtMs: 0, wantWrites: 0, notBreakGlass: false,
		},
		{
			wantErr: mfa.ErrNotFound, next: func(*mfa.Passkey) {}, name: "a person that is not a break-glass account",
			suspendedAtMs: 0, wantWrites: 0, notBreakGlass: true,
		},
		{
			wantErr: mfa.ErrSuspended, next: func(*mfa.Passkey) {}, name: "a suspended old passkey",
			suspendedAtMs: 5_000, wantWrites: 0, notBreakGlass: false,
		},
	}

	for _, c := range cases {
		deleted, created := 0, 0
		tx := rotateTx{
			looseTx: &looseTx{deleted: &deleted}, created: &created, suspendedAtMs: c.suspendedAtMs,
			notBreakGlass: c.notBreakGlass,
		}

		next := firstPasskey()
		next.ID = "pky-2"
		next.CredentialID = []byte("credential-2")
		c.next(&next)

		err := passkeystore.RotatePasskey(t.Context(), tx, "prn-1", "pky-1", next)
		if !errors.Is(err, c.wantErr) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.wantErr)
		}

		if deleted != c.wantWrites || created != c.wantWrites {
			t.Errorf("%s: deletes = %d, inserts = %d; want %d and %d", c.name, deleted, created, c.wantWrites,
				c.wantWrites)
		}
	}
}

// errInsert is the error of a principal insert that fails.
var errInsert = errors.New("insert failed")

// addTx is a Tx of a store with no principal yet. It counts the inserts of a
// principal and of a passkey. Each principal insert inserts one row and returns
// fail, unless fail is nil.
type addTx struct {
	*looseTx

	principals *int
	passkeys   *int
	fail       error
}

func (t addTx) CreatePrincipal(context.Context, principal.Principal) (int64, error) {
	*t.principals++

	if t.fail != nil {
		return 1, t.fail
	}

	return 1, nil
}

func (addTx) LockPrincipal(context.Context, string) (passkeystore.Principal, error) {
	return passkeystore.Principal{Kind: string(principal.KindPerson), BreakGlass: true}, nil
}

func (addTx) CountPasskeys(context.Context, string) (int64, error) { return 0, nil }

func (t addTx) CreatePasskey(context.Context, passkeystore.Row) (int64, error) {
	*t.passkeys++

	return 1, nil
}

// breakGlassPerson returns a break-glass person of the installation that
// every check passes.
func breakGlassPerson() principal.Principal {
	return principal.Principal{
		CreatedAt: time.UnixMilli(1_000).UTC(), UpdatedAt: time.UnixMilli(1_000).UTC(), DisabledAt: time.Time{},
		ID: "prn-1", Subject: "break-glass-1", DisplayName: "Break glass 1", Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}
}

// firstPasskey returns a first passkey of prn-1 that every check passes.
func firstPasskey() mfa.Passkey {
	return mfa.Passkey{
		CreatedAt: time.UnixMilli(1_000).UTC(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-1",
		PersonID: "prn-1", Name: "laptop", CredentialID: []byte("credential"), PublicKey: mfatest.ValidPublicKey(),
		Transports: []string{mfa.TransportUSB}, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
}

// TestAddBreakGlassPersonChecksItself sends hostile inputs to the store
// helper alone. The Tx accepts each insert, so only the check of the helper
// stops the row.
func TestAddBreakGlassPersonChecksItself(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		person         func(p *principal.Principal)
		first          func(k *mfa.Passkey)
		fail           error
		wantErr        error
		wantPrincipals int
	}{
		{
			name:           "an invalid person",
			person:         func(p *principal.Principal) { p.Subject = "" },
			first:          func(*mfa.Passkey) {},
			fail:           nil,
			wantErr:        principal.ErrInvalid,
			wantPrincipals: 0,
		},
		{
			name:           "an invalid first passkey",
			person:         func(*principal.Principal) {},
			first:          func(k *mfa.Passkey) { k.CredentialID = nil },
			fail:           nil,
			wantErr:        mfa.ErrInvalid,
			wantPrincipals: 0,
		},
		{
			name:           "a person that is not a break-glass account",
			person:         func(p *principal.Principal) { p.BreakGlass = false },
			first:          func(*mfa.Passkey) {},
			fail:           nil,
			wantErr:        mfa.ErrInvalid,
			wantPrincipals: 0,
		},
		{
			name:           "a service principal",
			person:         func(p *principal.Principal) { p.Kind = principal.KindService },
			first:          func(*mfa.Passkey) {},
			fail:           nil,
			wantErr:        mfa.ErrInvalid,
			wantPrincipals: 0,
		},
		{
			name:           "a person of a namespace",
			person:         func(p *principal.Principal) { p.Namespace = "team-a" },
			first:          func(*mfa.Passkey) {},
			fail:           nil,
			wantErr:        mfa.ErrInvalid,
			wantPrincipals: 0,
		},
		{
			name:           "a first passkey of another person",
			person:         func(*principal.Principal) {},
			first:          func(k *mfa.Passkey) { k.PersonID = "prn-2" },
			fail:           nil,
			wantErr:        mfa.ErrInvalid,
			wantPrincipals: 0,
		},
		{
			name:           "a principal insert that fails",
			person:         func(*principal.Principal) {},
			first:          func(*mfa.Passkey) {},
			fail:           errInsert,
			wantErr:        errInsert,
			wantPrincipals: 1,
		},
	}

	for _, c := range cases {
		principals, passkeys := 0, 0
		tx := addTx{looseTx: &looseTx{deleted: new(int)}, principals: &principals, passkeys: &passkeys, fail: c.fail}

		p := breakGlassPerson()
		c.person(&p)

		first := firstPasskey()
		c.first(&first)

		err := passkeystore.AddBreakGlassPerson(t.Context(), tx, p, first)
		if !errors.Is(err, c.wantErr) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.wantErr)
		}

		if principals != c.wantPrincipals || passkeys != 0 {
			t.Errorf("%s: principal inserts = %d, passkey inserts = %d; want %d and 0", c.name, principals, passkeys,
				c.wantPrincipals)
		}
	}
}

// TestAddBreakGlassPersonAcceptsAGoodPerson checks that the fake of the
// hostile cases stores a good person and its first passkey, so that each
// hostile case fails for its own check only.
func TestAddBreakGlassPersonAcceptsAGoodPerson(t *testing.T) {
	t.Parallel()

	principals, passkeys := 0, 0
	tx := addTx{looseTx: &looseTx{deleted: new(int)}, principals: &principals, passkeys: &passkeys, fail: nil}

	if err := passkeystore.AddBreakGlassPerson(t.Context(), tx, breakGlassPerson(), firstPasskey()); err != nil {
		t.Fatalf("add a good break-glass person: %v", err)
	}

	if principals != 1 || passkeys != 1 {
		t.Fatalf("principal inserts = %d, passkey inserts = %d; want 1 and 1", principals, passkeys)
	}
}

// zeroPrincipalTx is a Tx whose principal insert inserts no row, as a taken
// ID or subject does, while the passkey insert would succeed. Only the n != 1
// guard of AddBreakGlassPerson stops the add.
type zeroPrincipalTx struct {
	*looseTx

	principalInserts *int
	passkeyInserts   *int
}

func (t zeroPrincipalTx) CreatePrincipal(context.Context, principal.Principal) (int64, error) {
	*t.principalInserts++

	return 0, nil
}

func (zeroPrincipalTx) LockPrincipal(context.Context, string) (passkeystore.Principal, error) {
	return passkeystore.Principal{Kind: string(principal.KindPerson), BreakGlass: true}, nil
}

func (zeroPrincipalTx) CountPasskeys(context.Context, string) (int64, error) { return 0, nil }

func (t zeroPrincipalTx) CreatePasskey(context.Context, passkeystore.Row) (int64, error) {
	*t.passkeyInserts++

	return 1, nil
}

// TestAddBreakGlassPersonChecksInsertCount proves the n != 1 guard of the
// principal insert alone: the Tx inserts no principal row, so only the count
// check stops the add, with principal.ErrAlreadyExists and no passkey insert.
func TestAddBreakGlassPersonChecksInsertCount(t *testing.T) {
	t.Parallel()

	principalInserts, passkeyInserts := 0, 0
	tx := zeroPrincipalTx{
		looseTx:          &looseTx{deleted: new(int)},
		principalInserts: &principalInserts,
		passkeyInserts:   &passkeyInserts,
	}

	err := passkeystore.AddBreakGlassPerson(t.Context(), tx, breakGlassPerson(), firstPasskey())
	if !errors.Is(err, principal.ErrAlreadyExists) {
		t.Fatalf("add with no inserted principal row: err = %v, want ErrAlreadyExists", err)
	}

	if principalInserts != 1 || passkeyInserts != 0 {
		t.Fatalf("principal inserts = %d, passkey inserts = %d; want 1 and 0",
			principalInserts, passkeyInserts)
	}
}
