// Package passkeystore holds the logic of the passkey tables that the SQL
// adapters share: the checks and the order of the writes of mfa.PasskeyStore.
// Each adapter gives it a Tx over its own queries, in the transaction that
// also appends the audit entry, and keeps its own SQL.
//
// Each write that changes the passkeys of a person reads the principal row
// first with Tx.LockPrincipal. In PostgreSQL the read takes the lock of the
// row. SQLite has one writer, so the transaction holds the database. The
// local user store takes the same lock, so a removal of the password and a
// removal of the last passkey run one after the other.
package passkeystore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrNoRow is the error that a Tx returns when a read finds no row. The
// adapter translates the error of its driver into it.
var ErrNoRow = errors.New("no row")

// transportSeparator joins the transports of a passkey in its row.
const transportSeparator = ","

// Principal is the part of a principal row that the checks read.
type Principal struct {
	Kind       string
	BreakGlass bool
}

// LocalUser is the part of the local user row of a person that the checks
// read.
type LocalUser struct {
	PasswordHash string
	Demo         bool
}

// Row is a row of the passkey table.
type Row struct {
	ID             string
	PrincipalID    string
	Name           string
	Transports     string
	CredentialID   []byte
	PublicKey      []byte
	AAGUID         []byte
	SignCount      int64
	CreatedAtMs    int64
	LastUsedAtMs   int64
	SuspendedAtMs  int64
	BackupEligible bool
}

// ChallengeRow is a row of the challenge table.
type ChallengeRow struct {
	Digest      string
	Kind        string
	PrincipalID string
	PendingID   string
	SessionID   string
	Source      string
	SourceGroup string
	CreatedAtMs int64
	ExpiresAtMs int64
}

// Tx holds the queries of one adapter in one transaction. Each read returns
// ErrNoRow when it finds no row. Each write that names a row returns the
// count of rows that it changed.
type Tx interface {
	Reads
	Writes
	ChallengeWrites
}

// Reads are the reads of a Tx.
type Reads interface {
	// LockPrincipal reads the principal id that exists (not deleted). In
	// PostgreSQL it locks the row until the end of the transaction.
	LockPrincipal(ctx context.Context, id string) (Principal, error)
	// LocalUserOf reads the local user of the person principalID.
	LocalUserOf(ctx context.Context, principalID string) (LocalUser, error)
	CountPasskeys(ctx context.Context, principalID string) (int64, error)
	// CountLivePasskeys counts the passkeys of the person that are not
	// suspended.
	CountLivePasskeys(ctx context.Context, principalID string) (int64, error)
	PasskeyByID(ctx context.Context, id string) (Row, error)
	PasskeyByCredentialID(ctx context.Context, credentialID []byte) (Row, error)
	ListPasskeys(ctx context.Context, principalID string) ([]Row, error)
}

// Writes are the writes of a Tx to the passkey table.
type Writes interface {
	CreatePasskey(ctx context.Context, r Row) (int64, error)
	// CreatePrincipal inserts the principal p and returns the count of rows
	// that it inserted: 0 when its ID or its subject is taken.
	CreatePrincipal(ctx context.Context, p principal.Principal) (int64, error)
	DeletePasskey(ctx context.Context, id, principalID string) (int64, error)
	// RecordUse sets the counter and the last use of the passkey id when it
	// is not suspended and the counter does not go back.
	RecordUse(ctx context.Context, id string, signCount, atMs int64) (int64, error)
	Suspend(ctx context.Context, id string, atMs int64) (int64, error)
}

// ChallengeWrites are the writes of a Tx to the challenge table.
type ChallengeWrites interface {
	CreateChallenge(ctx context.Context, r ChallengeRow) (int64, error)
	DeleteExpiredChallenges(ctx context.Context, atMs int64) (int64, error)
	// LockSignInChallenges orders the sign-in starts that write a challenge:
	// it returns when no other transaction holds the lock, and the lock
	// holds until the end of this transaction. An adapter whose write
	// transactions already run one at a time may do nothing.
	LockSignInChallenges(ctx context.Context) error
	// CountOpenChallenges counts the challenges of the kind that have not
	// expired at atMs.
	CountOpenChallenges(ctx context.Context, kind string, atMs int64) (int64, error)
	// CountOpenChallengesBySource counts the challenges of the kind from the
	// source that have not expired at atMs.
	CountOpenChallengesBySource(ctx context.Context, kind, source string, atMs int64) (int64, error)
	// CountOpenChallengesBySourceGroup counts the challenges of the kind from
	// the site group that have not expired at atMs.
	CountOpenChallengesBySourceGroup(ctx context.Context, kind, group string, atMs int64) (int64, error)
	// TakeChallenge deletes the challenge digest and returns it.
	TakeChallenge(ctx context.Context, digest string) (ChallengeRow, error)
}

// RowOf returns the row of the passkey p.
func RowOf(p mfa.Passkey) Row {
	return Row{
		ID:             p.ID,
		PrincipalID:    p.PersonID,
		Name:           p.Name,
		Transports:     strings.Join(p.Transports, transportSeparator),
		CredentialID:   p.CredentialID,
		PublicKey:      p.PublicKey,
		AAGUID:         p.AAGUID[:],
		SignCount:      int64(p.SignCount),
		CreatedAtMs:    codec.Millis(p.CreatedAt),
		LastUsedAtMs:   0,
		SuspendedAtMs:  0,
		BackupEligible: p.BackupEligible,
	}
}

// PasskeyOf returns the domain record of a row. A row is untrusted input: it
// returns mfa.ErrInvalid for a row that no write of this package makes, so
// that a changed row cannot reach a ceremony.
func PasskeyOf(r Row) (mfa.Passkey, error) {
	var none mfa.Passkey

	if r.SignCount < 0 || r.SignCount > math.MaxUint32 {
		return none, fmt.Errorf("%w: stored passkey counter is out of range", mfa.ErrInvalid)
	}

	if r.CreatedAtMs <= 0 || r.LastUsedAtMs < 0 || r.SuspendedAtMs < 0 {
		return none, fmt.Errorf("%w: stored passkey time is out of range", mfa.ErrInvalid)
	}

	var aaguid [16]byte
	if len(r.AAGUID) != len(aaguid) {
		return none, fmt.Errorf("%w: stored passkey AAGUID has %d bytes", mfa.ErrInvalid, len(r.AAGUID))
	}

	copy(aaguid[:], r.AAGUID)

	var ts []string
	if r.Transports != "" {
		ts = strings.Split(r.Transports, transportSeparator)
	}

	p := mfa.Passkey{
		CreatedAt:      codec.FromMillis(r.CreatedAtMs),
		LastUsedAt:     optionalTime(r.LastUsedAtMs),
		SuspendedAt:    optionalTime(r.SuspendedAtMs),
		ID:             r.ID,
		PersonID:       r.PrincipalID,
		Name:           r.Name,
		CredentialID:   slices.Clone(r.CredentialID),
		PublicKey:      slices.Clone(r.PublicKey),
		Transports:     ts,
		AAGUID:         aaguid,
		SignCount:      uint32(r.SignCount),
		BackupEligible: r.BackupEligible,
	}

	// Defense in depth: each write checks the passkey, and the CHECK
	// constraints of the table refuse most such rows. This check stays so
	// that a restored or changed row cannot bring in a value that skips them.
	if err := p.Validate(); err != nil {
		return none, fmt.Errorf("stored passkey: %w", err)
	}

	return p, nil
}

// optionalTime returns the time of ms, or the zero time for 0.
func optionalTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}

	return codec.FromMillis(ms)
}

// person reads and locks the principal id and checks that it is a person.
// It returns mfa.ErrInvalid, wrapped with principal.ErrNotFound, for no such
// principal or another kind.
func person(ctx context.Context, tx Tx, id string) (Principal, error) {
	p, err := tx.LockPrincipal(ctx, id)
	if errors.Is(err, ErrNoRow) {
		return Principal{}, fmt.Errorf("%w: %w: %s", mfa.ErrInvalid, principal.ErrNotFound, id)
	}

	if err != nil {
		return Principal{}, fmt.Errorf("select principal of a passkey: %w", err)
	}

	if p.Kind != string(principal.KindPerson) {
		return Principal{}, fmt.Errorf("%w: %w: the principal is a %s, not a person", mfa.ErrInvalid,
			principal.ErrNotFound, p.Kind)
	}

	return p, nil
}

// localUser reads the local user of the person principalID. found is false
// when the person has no local user.
func localUser(ctx context.Context, tx Tx, principalID string) (LocalUser, bool, error) {
	u, err := tx.LocalUserOf(ctx, principalID)
	if errors.Is(err, ErrNoRow) {
		var none LocalUser

		return none, false, nil
	}

	if err != nil {
		return LocalUser{}, false, fmt.Errorf("select local user of a passkey: %w", err)
	}

	return u, true, nil
}

// AddPasskey stores p. The caller checked p with Validate.
func AddPasskey(ctx context.Context, tx Tx, p mfa.Passkey) error {
	// Defense in depth: the service makes each passkey with no use and no
	// suspension. This check stays so that a new caller cannot store a
	// passkey that skips the counter rule.
	if !p.LastUsedAt.IsZero() || !p.SuspendedAt.IsZero() {
		return fmt.Errorf("%w: a new passkey has no use and no suspension", mfa.ErrInvalid)
	}

	if _, err := person(ctx, tx, p.PersonID); err != nil {
		return err
	}

	u, found, err := localUser(ctx, tx, p.PersonID)
	if err != nil {
		return err
	}

	// The service refuses the first passkey of the demo person too. This check
	// does not rely on it, and it is the only one for a person with a factor.
	if found && u.Demo {
		return localuser.ErrDemoFixed
	}

	count, err := tx.CountPasskeys(ctx, p.PersonID)
	if err != nil {
		return fmt.Errorf("count passkeys: %w", err)
	}

	if count >= mfa.MaxPasskeys {
		return fmt.Errorf("%w: the person holds %d passkeys", mfa.ErrLimit, count)
	}

	n, err := tx.CreatePasskey(ctx, RowOf(p))
	if err != nil {
		return fmt.Errorf("insert passkey: %w", err)
	}

	if n != 1 {
		return fmt.Errorf("%w: the passkey ID or the credential ID is taken", mfa.ErrAlreadyExists)
	}

	return nil
}

// Passkeys returns the passkeys of the person personID in the order of the
// add.
func Passkeys(ctx context.Context, tx Tx, personID string) ([]mfa.Passkey, error) {
	rows, err := tx.ListPasskeys(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("list passkeys: %w", err)
	}

	out := make([]mfa.Passkey, 0, len(rows))

	for i := range rows {
		p, err := PasskeyOf(rows[i])
		if err != nil {
			return nil, err
		}

		out = append(out, p)
	}

	return out, nil
}

// ByCredentialID returns the passkey with the credential ID id, or
// mfa.ErrNotFound.
func ByCredentialID(ctx context.Context, tx Tx, id []byte) (mfa.Passkey, error) {
	// Defense in depth: the relying party adapter reads a credential ID of
	// at most this size. This check stays so that no lookup sends a value
	// that no row can hold.
	if len(id) == 0 || len(id) > mfa.MaxCredentialIDBytes {
		return mfa.Passkey{}, mfa.ErrNotFound
	}

	r, err := tx.PasskeyByCredentialID(ctx, id)
	if errors.Is(err, ErrNoRow) {
		return mfa.Passkey{}, mfa.ErrNotFound
	}

	if err != nil {
		return mfa.Passkey{}, fmt.Errorf("select passkey by credential ID: %w", err)
	}

	return PasskeyOf(r)
}

// RecordUse applies the use u. It returns regressed true, with no error,
// when it suspended the passkey: the adapter then appends the entry of the
// suspension, commits, and returns mfa.ErrCounterRegressed.
func RecordUse(ctx context.Context, tx Tx, u mfa.PasskeyUse) (bool, error) {
	if u.PasskeyID == "" || u.At.IsZero() {
		return false, fmt.Errorf("%w: a use names a passkey and a time", mfa.ErrInvalid)
	}

	at := codec.Millis(u.At)

	n, err := tx.RecordUse(ctx, u.PasskeyID, int64(u.SignCount), at)
	if err != nil {
		return false, fmt.Errorf("record passkey use: %w", err)
	}

	if n == 1 {
		return false, nil
	}

	r, err := tx.PasskeyByID(ctx, u.PasskeyID)
	if errors.Is(err, ErrNoRow) {
		return false, mfa.ErrNotFound
	}

	if err != nil {
		return false, fmt.Errorf("select passkey: %w", err)
	}

	if r.SuspendedAtMs != 0 {
		return false, mfa.ErrSuspended
	}

	n, err = tx.Suspend(ctx, u.PasskeyID, at)
	if err != nil {
		return false, fmt.Errorf("suspend passkey: %w", err)
	}

	if n != 1 {
		return false, mfa.ErrSuspended
	}

	return true, nil
}

// RemovePasskey deletes the passkey id of the person personID. A local user
// with no password, and a break-glass person, keep at least one passkey.
func RemovePasskey(ctx context.Context, tx Tx, personID, id string) error {
	p, err := person(ctx, tx, personID)
	if errors.Is(err, principal.ErrNotFound) {
		return mfa.ErrNotFound
	}

	if err != nil {
		return err
	}

	removed, err := owned(ctx, tx, personID, id)
	if err != nil {
		return err
	}

	u, found, err := localUser(ctx, tx, personID)
	if err != nil {
		return err
	}

	if found && u.Demo {
		return localuser.ErrDemoFixed
	}

	if needsPasskey(p, u, found) {
		if lastErr := leavesLive(ctx, tx, personID, removed); lastErr != nil {
			return lastErr
		}
	}

	n, err := tx.DeletePasskey(ctx, id, personID)
	if err != nil {
		return fmt.Errorf("delete passkey: %w", err)
	}

	if n != 1 {
		return mfa.ErrNotFound
	}

	return nil
}

// RotatePasskey ends the passkey oldID of the person personID and stores
// next in its place. The adapter runs it in one transaction, so a failure
// of any step keeps the old passkey. It returns mfa.ErrNotFound for an
// unknown passkey, the passkey of another person, or a person that is not a
// break-glass account. It returns mfa.ErrSuspended for a suspended passkey,
// which a rotation would otherwise clear.
func RotatePasskey(ctx context.Context, tx Tx, personID, oldID string, next mfa.Passkey) error {
	// Defense in depth: the service passes the person of the request. This
	// check stays so that a new caller cannot rotate into another person.
	if next.PersonID != personID {
		return fmt.Errorf("%w: the new passkey belongs to another person", mfa.ErrInvalid)
	}

	p, err := person(ctx, tx, personID)
	if err != nil {
		if errors.Is(err, principal.ErrNotFound) {
			return mfa.ErrNotFound
		}

		return err
	}

	// Defense in depth: the HTTP handler and the service check that the
	// person is a break-glass account too. This check reads the locked row in
	// this transaction and does not rely on them. It stays so that a new
	// caller cannot skip it and rotate the passkey of another person.
	if !p.BreakGlass {
		return fmt.Errorf("%w: the person is not a break-glass account", mfa.ErrNotFound)
	}

	old, err := owned(ctx, tx, personID, oldID)
	if err != nil {
		return err
	}

	// Defense in depth: the new passkey has no suspension, so a rotation of a
	// suspended passkey would clear it. This check refuses that rotation and
	// does not rely on the service or the handler to refuse it first.
	if old.SuspendedAtMs != 0 {
		return mfa.ErrSuspended
	}

	n, err := tx.DeletePasskey(ctx, oldID, personID)
	if err != nil {
		return fmt.Errorf("delete passkey: %w", err)
	}

	// Defense in depth: owned() above already checks the owner of the passkey.
	// This check stays so that a race, or a later change of owned(), cannot
	// let the rotation store a new passkey after a delete that removed no row
	// of this person. It does not rely on owned() or on the service.
	if n != 1 {
		return mfa.ErrNotFound
	}

	return AddPasskey(ctx, tx, next)
}

// AddBreakGlassPerson stores the break-glass person p and its first passkey
// in tx. The adapter runs it in one transaction that also appends the entries,
// so a failed passkey insert rolls back the person too. It returns
// principal.ErrAlreadyExists when the ID or the subject of p is taken.
func AddBreakGlassPerson(ctx context.Context, tx Tx, p principal.Principal, first mfa.Passkey) error {
	// Defense in depth: the service makes the person as a break-glass account
	// of the installation. This check stays so that a new caller cannot store
	// another kind of principal as a break-glass account.
	if !p.BreakGlass || p.Kind != principal.KindPerson || p.Namespace != "" {
		return fmt.Errorf("%w: the principal is not a break-glass person of the installation", mfa.ErrInvalid)
	}

	// Defense in depth: the service names the person of the first passkey too.
	// This check stays so that a new caller cannot store a passkey of another
	// person with the new person.
	if first.PersonID != p.ID {
		return fmt.Errorf("%w: the passkey belongs to another person", mfa.ErrInvalid)
	}

	// Defense in depth: the service validates the person and the passkey before
	// it calls the store. These checks stay so that a value that no store must
	// hold never reaches a row.
	if err := p.Validate(); err != nil {
		return err
	}

	if err := first.Validate(); err != nil {
		return err
	}

	n, err := tx.CreatePrincipal(ctx, p)
	if err != nil {
		return fmt.Errorf("insert principal: %w", err)
	}

	if n != 1 {
		return fmt.Errorf("create principal: %w", principal.ErrAlreadyExists)
	}

	return AddPasskey(ctx, tx, first)
}

// owned returns the row of the passkey id, or mfa.ErrNotFound unless it
// exists and belongs to the person personID.
func owned(ctx context.Context, tx Tx, personID, id string) (Row, error) {
	var none Row

	r, err := tx.PasskeyByID(ctx, id)
	if errors.Is(err, ErrNoRow) {
		return none, mfa.ErrNotFound
	}

	if err != nil {
		return none, fmt.Errorf("select passkey: %w", err)
	}

	// Defense in depth: the delete names the person too, and the service
	// passes the person of the session. This check stays so that the count of
	// the removal is of the person of the passkey, also for a new caller or a
	// delete that names no person.
	if r.PrincipalID != personID {
		return none, mfa.ErrNotFound
	}

	return r, nil
}

// needsPasskey reports whether the person p keeps at least one passkey: a
// break-glass person, and a local user u with no password. found is false
// when the person has no local user.
func needsPasskey(p Principal, u LocalUser, found bool) bool {
	return p.BreakGlass || (found && u.PasswordHash == "")
}

// leavesLive returns mfa.ErrLastCredential when the removal of the passkey
// removed leaves the person personID with no passkey that is not suspended. A
// suspended passkey cannot sign in, so it does not count. When no passkey of
// the person is live, each removal fails closed. The caller holds the lock of
// the principal.
func leavesLive(ctx context.Context, tx Tx, personID string, removed Row) error {
	live, err := tx.CountLivePasskeys(ctx, personID)
	if err != nil {
		return fmt.Errorf("count passkeys that are not suspended: %w", err)
	}

	if removed.SuspendedAtMs == 0 {
		live--
	}

	if live < 1 {
		return mfa.ErrLastCredential
	}

	return nil
}

// ChallengeRowOf returns the row of the challenge c with the digest d.
func ChallengeRowOf(c mfa.Challenge, d mfa.Digest) ChallengeRow {
	return ChallengeRow{
		Digest:      d.String(),
		Kind:        string(c.Kind),
		PrincipalID: c.PersonID,
		PendingID:   c.PendingID,
		SessionID:   c.SessionID,
		Source:      c.Source,
		SourceGroup: c.SourceGroup,
		CreatedAtMs: codec.Millis(c.CreatedAt),
		ExpiresAtMs: codec.Millis(c.ExpiresAt),
	}
}

// ChallengeOf returns the domain record of a row. It returns mfa.ErrInvalid
// for a row that fails the checks of a challenge.
func ChallengeOf(r ChallengeRow) (mfa.Challenge, error) {
	c := mfa.Challenge{
		CreatedAt:   codec.FromMillis(r.CreatedAtMs),
		ExpiresAt:   codec.FromMillis(r.ExpiresAtMs),
		Kind:        mfa.Ceremony(r.Kind),
		PersonID:    r.PrincipalID,
		PendingID:   r.PendingID,
		SessionID:   r.SessionID,
		Source:      r.Source,
		SourceGroup: r.SourceGroup,
	}

	// Defense in depth: each write checks the challenge, and the CHECK
	// constraints of the table refuse most such rows. This check stays so
	// that a changed row cannot start a ceremony of another kind.
	if err := c.Validate(); err != nil {
		return mfa.Challenge{}, fmt.Errorf("stored challenge: %w", err)
	}

	return c, nil
}

// CreateChallenge deletes the challenges that expired at the time of c, and
// stores c with the digest d. The caller checked c with Validate. A sign-in
// challenge over mfa.MaxOpenSignInChallengesPerSource open ones from its
// source stores no row and returns mfa.ErrSourceChallengeLimit, so one source
// cannot fill the table. A sign-in challenge over mfa.MaxOpenSignInChallenges
// open ones stores no row and returns mfa.ErrChallengeLimit: the start of a
// sign-in is public, and many sources can send together. The source count is
// checked first, so a source that is over its count never learns the state of
// the installation total.
func CreateChallenge(ctx context.Context, tx Tx, c mfa.Challenge, d mfa.Digest) error {
	if _, err := tx.DeleteExpiredChallenges(ctx, codec.Millis(c.CreatedAt)); err != nil {
		return fmt.Errorf("delete expired challenges: %w", err)
	}

	if c.Kind == mfa.CeremonySignIn {
		// The caps count rows and then the insert adds one. The lock makes
		// that read and write one step for all starts at the same time, so a
		// flood cannot go over a cap.
		if err := tx.LockSignInChallenges(ctx); err != nil {
			return fmt.Errorf("lock sign-in challenges: %w", err)
		}

		if err := checkSignInCaps(ctx, tx, c); err != nil {
			return err
		}
	}

	n, err := tx.CreateChallenge(ctx, ChallengeRowOf(c, d))
	if err != nil {
		return fmt.Errorf("insert challenge: %w", err)
	}

	if n != 1 {
		return mfa.ErrAlreadyExists
	}

	return nil
}

// checkSignInCaps returns mfa.ErrSourceChallengeLimit when the source or the
// site group of the sign-in challenge c holds the most open ones, and mfa.ErrChallengeLimit when
// the installation holds the most open ones.
func checkSignInCaps(ctx context.Context, tx Tx, c mfa.Challenge) error {
	bySource, err := tx.CountOpenChallengesBySource(ctx, string(c.Kind), c.Source, codec.Millis(c.CreatedAt))
	if err != nil {
		return fmt.Errorf("count open challenges of a source: %w", err)
	}

	if bySource >= mfa.MaxOpenSignInChallengesPerSource {
		return mfa.ErrSourceChallengeLimit
	}

	byGroup, err := tx.CountOpenChallengesBySourceGroup(ctx, string(c.Kind), c.SourceGroup, codec.Millis(c.CreatedAt))
	if err != nil {
		return fmt.Errorf("count open challenges of a source group: %w", err)
	}

	if byGroup >= mfa.MaxOpenSignInChallengesPerSourceGroup {
		return mfa.ErrSourceChallengeLimit
	}

	open, err := tx.CountOpenChallenges(ctx, string(c.Kind), codec.Millis(c.CreatedAt))
	if err != nil {
		return fmt.Errorf("count open challenges: %w", err)
	}

	if open >= mfa.MaxOpenSignInChallenges {
		return mfa.ErrChallengeLimit
	}

	return nil
}

// Taken is the result of a take of a challenge. Refused is the error that
// the port returns for the take, after the commit of the delete:
// mfa.ErrNotFound for no challenge or one that expired, and mfa.ErrInvalid
// for a row that fails the checks of a challenge.
type Taken struct {
	Refused   error
	Challenge mfa.Challenge
}

// TakeChallenge deletes the challenge d and returns it. A challenge that
// expired at or before at, or a row that fails the checks, is deleted too, so
// the adapter commits and then returns Taken.Refused. The error is an error
// of the transaction, which rolls back.
func TakeChallenge(ctx context.Context, tx Tx, d mfa.Digest, at time.Time) (Taken, error) {
	r, err := tx.TakeChallenge(ctx, d.String())
	var none mfa.Challenge

	if errors.Is(err, ErrNoRow) {
		return Taken{Refused: mfa.ErrNotFound, Challenge: none}, nil
	}

	if err != nil {
		return Taken{}, fmt.Errorf("take challenge: %w", err)
	}

	if r.ExpiresAtMs <= codec.Millis(at) {
		return Taken{Refused: fmt.Errorf("%w: the challenge expired", mfa.ErrNotFound), Challenge: none}, nil
	}

	// A row that fails the checks is deleted too, and its error is the
	// refusal of the take.
	c, refused := ChallengeOf(r)

	return Taken{Refused: refused, Challenge: c}, nil
}
