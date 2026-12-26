package installation

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Sentinel errors of the record that each start compares itself with.
var (
	// ErrInvalidAgreement reports a value for the record, or a stored row,
	// that is not allowed.
	ErrInvalidAgreement = errors.New("invalid agreement record")
	// ErrSigningKeyUnknown reports a start that does not know a recorded
	// audit signing key. An *UnknownKeysError wraps it.
	ErrSigningKeyUnknown = errors.New("a recorded audit signing key is not known")
	// ErrTokenMoved reports a bootstrap admin token that is recorded for
	// another position. A *MovedTokenError wraps it.
	ErrTokenMoved = errors.New("a bootstrap admin token is recorded for another position")
	// ErrSigningKeyNotFound reports a key ID that has no row.
	ErrSigningKeyNotFound = errors.New("recorded audit signing key not found")
	// ErrTokenRecordNotFound reports an ID that has no row of a recorded
	// bootstrap admin token.
	ErrTokenRecordNotFound = errors.New("recorded bootstrap admin token not found")
	// ErrNoTokenHashing reports an installation with no stored salt.
	ErrNoTokenHashing = errors.New("the salt of the bootstrap admin tokens is not stored")
	// ErrTokenHashingStale reports a list of tokens that a start hashed with
	// another salt or cost than the stored one. Another start stored its salt
	// first. The caller reads the stored salt and tries again.
	ErrTokenHashingStale = errors.New("the salt of the bootstrap admin tokens changed during the start")
	// ErrTokenHashingLost reports recorded tokens that nobody can compare,
	// because their salt is gone or is another one. A *LostHashingError wraps
	// it.
	ErrTokenHashingLost = errors.New("the recorded bootstrap admin tokens cannot be compared")
)

// Bounds of the record.
const (
	// MaxTokensPerPosition is the count of the tokens that the record keeps
	// for one position of the list. One more drops the oldest one.
	MaxTokensPerPosition = 8
	// MaxTokenPositions is the longest list of bootstrap admin tokens.
	MaxTokenPositions = identity.MaxStaticTokens
	// MinTokenSaltBytes and MaxTokenSaltBytes bound the salt of the
	// verifiers.
	MinTokenSaltBytes = 16
	MaxTokenSaltBytes = 64
	// MaxShownKeys is the count of the unknown signing keys that one refusal
	// shows.
	MaxShownKeys = 4

	maxVerifierLength = 256
	verifierKeyBytes  = 32
	keyIDLength       = 16
	maxRecordIDLength = 64
)

// Names of the tables of the record. An error about a damaged row names the
// table, so that an operator can find the row.
const (
	signingKeysTable  = "audit_signing_keys"
	tokensTable       = "bootstrap_tokens"
	tokenHashingTable = "bootstrap_token_hashing"
)

// tokenRecordPrefix starts the ID of each row of a recorded token.
const tokenRecordPrefix = "bat-"

// SigningKey is one public key that signs the audit checkpoints of the
// installation. The record holds the key and not only its ID, so that a
// refused start can show the line that its verify keys file needs.
type SigningKey struct {
	// RecordedAt is the time of the start that recorded the key, in UTC.
	RecordedAt time.Time
	// ID is the key ID that a checkpoint names.
	ID string
	// PublicKey is the Ed25519 public key in standard base64, the form of a
	// line of the verify keys file.
	PublicKey string
	// RecordedBy is the name or the ID of the instance of that start. It is
	// a label for a person: nothing decides on it.
	RecordedBy string
}

// Validate returns an error that wraps ErrInvalidAgreement when a field is not
// allowed or the ID is not the ID of the public key.
func (k SigningKey) Validate() error {
	pub, err := decodePublicKey(k.PublicKey)
	if err != nil {
		return err
	}

	if audit.KeyID(pub) != k.ID {
		return fmt.Errorf("%w: the key ID does not belong to the public key", ErrInvalidAgreement)
	}

	return checkRecordedBy(k.RecordedBy)
}

// SigningKeyUse is what a start knows: the public key that it signs with and
// the public keys that it accepts, each in standard base64.
type SigningKeyUse struct {
	PublicKey string
	Instance  string
	Accepts   []string
}

// Validate returns an error that wraps ErrInvalidAgreement when a key or the
// instance is not allowed.
func (u SigningKeyUse) Validate() error {
	for _, key := range append([]string{u.PublicKey}, u.Accepts...) {
		if _, err := decodePublicKey(key); err != nil {
			return err
		}
	}

	return checkRecordedBy(u.Instance)
}

// Check compares the start with the recorded keys. It returns an
// *UnknownKeysError when the start does not know one of them. Else it returns
// whether the key of the start needs a row. There is no current key: a start
// must know every recorded key, so an old instance that starts again cannot
// move the record back.
func (u SigningKeyUse) Check(recorded []SigningKey) (bool, error) {
	var unknown []SigningKey

	known := false

	for _, key := range recorded {
		// Defense in depth: the store checks each row that it writes; this
		// check stays so that a row that a person changed in the database
		// does not reach the comparison or the text of the error.
		if err := key.Validate(); err != nil {
			return false, damagedRow(signingKeysTable, key.ID, ValidKeyID(key.ID), err)
		}

		if key.PublicKey == u.PublicKey {
			known = true
		} else if !slices.Contains(u.Accepts, key.PublicKey) {
			unknown = append(unknown, key)
		}
	}

	if len(unknown) > 0 {
		return false, &UnknownKeysError{Keys: unknown}
	}

	return !known, nil
}

// Row returns the row of the key of the start.
func (u SigningKeyUse) Row(at time.Time) (SigningKey, error) {
	pub, err := decodePublicKey(u.PublicKey)
	if err != nil {
		return SigningKey{}, err
	}

	return SigningKey{
		RecordedAt: at.UTC(), ID: audit.KeyID(pub), PublicKey: u.PublicKey, RecordedBy: u.Instance,
	}, nil
}

// plan compares the start with the recorded keys. It returns the row of the key
// of the start, and whether the record needs it.
func (u SigningKeyUse) plan(recorded []SigningKey, at time.Time) (SigningKey, bool, error) {
	add, err := u.Check(recorded)
	if err != nil {
		return SigningKey{}, false, err
	}

	row, err := u.Row(at)

	return row, add, err
}

// Change returns the change of the audit entry of a new row.
func (k SigningKey) Change() audit.Change {
	return audit.Change{Key: "audit-signing-keys", Old: nil, New: k.ID, Layer: "", TakesEffect: ""}
}

// damagedRow returns the error of a stored row that is not allowed. It names
// the table, and the row only when idErr is nil: an ID that is not allowed
// never reaches a log line or a terminal.
func damagedRow(table, id string, idErr, err error) error {
	if idErr != nil {
		return fmt.Errorf("the table %s has a row whose ID is not allowed: %w", table, err)
	}

	return fmt.Errorf("the row %s of the table %s is damaged: %w", id, table, err)
}

// UnknownKeysError reports the recorded keys that a start does not know.
type UnknownKeysError struct {
	Keys []SigningKey
}

// Shown returns the keys that a refusal shows: the oldest ones, at most
// MaxShownKeys. A person who can write to the database can add many rows, and
// the limit keeps the text short enough to read.
func (e *UnknownKeysError) Shown() []SigningKey {
	return e.Keys[:min(len(e.Keys), MaxShownKeys)]
}

// Error names the ID of each shown key with the instance that recorded it, and
// the count of the other keys.
func (e *UnknownKeysError) Error() string {
	shown := e.Shown()

	names := make([]string, 0, len(shown))
	for _, key := range shown {
		names = append(names, key.ID+" (recorded by "+key.RecordedBy+")")
	}

	text := ErrSigningKeyUnknown.Error() + ": " + strings.Join(names, ", ")
	if more := len(e.Keys) - len(shown); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}

	return text
}

// Unwrap returns ErrSigningKeyUnknown.
func (*UnknownKeysError) Unwrap() error { return ErrSigningKeyUnknown }

// TokenHashing is the salt and the cost of the verifiers of an installation.
// One salt for the installation lets a start compare a token with every
// position after one hash.
type TokenHashing struct {
	Salt        []byte
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
}

// VerifierPrefix returns the text that each verifier of h starts with: the
// algorithm, the cost and the salt, in the PHC string format. So a stored
// verifier shows the salt and the cost that it was made with.
func (h TokenHashing) VerifierPrefix() string {
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$",
		h.MemoryKiB, h.Iterations, h.Parallelism, base64.RawStdEncoding.EncodeToString(h.Salt))
}

// Validate returns an error that wraps ErrInvalidAgreement for a salt with a
// wrong length or a cost of zero. The hasher checks the upper bounds.
func (h TokenHashing) Validate() error {
	if len(h.Salt) < MinTokenSaltBytes || len(h.Salt) > MaxTokenSaltBytes {
		return fmt.Errorf("%w: the salt must have %d to %d bytes",
			ErrInvalidAgreement, MinTokenSaltBytes, MaxTokenSaltBytes)
	}

	if h.MemoryKiB == 0 || h.Iterations == 0 || h.Parallelism == 0 {
		return fmt.Errorf("%w: a cost of the token hash is zero", ErrInvalidAgreement)
	}

	return nil
}

// made reports whether verifier has the salt and the cost of h, and only the
// hash after them.
func (h TokenHashing) made(verifier string) bool {
	key, found := strings.CutPrefix(verifier, h.VerifierPrefix())

	return found && !strings.Contains(key, "$")
}

// StoredTokenHashing returns the salt and the cost of a stored row. It returns
// an error that wraps ErrInvalidAgreement for a value outside the range of its
// field, so that a row that a person changed never becomes another cost.
func StoredTokenHashing(salt []byte, memoryKiB, iterations, parallelism int64) (TokenHashing, error) {
	if memoryKiB < 0 || memoryKiB > math.MaxUint32 || iterations < 0 || iterations > math.MaxUint32 ||
		parallelism < 0 || parallelism > math.MaxUint8 {
		return TokenHashing{}, damagedRow(tokenHashingTable, tokenHashingRow, nil,
			fmt.Errorf("%w: a cost of the token hash is out of range", ErrInvalidAgreement))
	}

	h := TokenHashing{
		Salt: salt, MemoryKiB: uint32(memoryKiB), Iterations: uint32(iterations), Parallelism: uint8(parallelism),
	}

	if err := h.Validate(); err != nil {
		return TokenHashing{}, damagedRow(tokenHashingTable, tokenHashingRow, nil, err)
	}

	return h, nil
}

// tokenHashingRow is the ID of the one row of the salt.
const tokenHashingRow = "1"

// RecordedToken is one bootstrap admin token that a position had. It holds no
// token and no verifier.
type RecordedToken struct {
	// RecordedAt is the time of the start that recorded the token, in UTC.
	RecordedAt time.Time
	// ID names the row.
	ID string
	// RecordedBy is the name or the ID of the instance of that start, a
	// label for a person.
	RecordedBy string
	// Position is the place of the token in the list, from 1. It decides
	// the subject.
	Position int
}

// StoredToken is a RecordedToken with its verifier. Only a store and the
// check of a start use it.
type StoredToken struct {
	RecordedToken

	Verifier string
}

// Validate returns an error that wraps ErrInvalidAgreement when a field is not
// allowed.
func (t StoredToken) Validate() error {
	if err := ValidRecordID(t.ID); err != nil {
		return err
	}

	if t.Position < 1 || t.Position > MaxTokenPositions {
		return fmt.Errorf("%w: a position must be 1 to %d", ErrInvalidAgreement, MaxTokenPositions)
	}

	if err := checkVerifier(t.Verifier); err != nil {
		return err
	}

	return checkRecordedBy(t.RecordedBy)
}

// TokenUse is the list of tokens of a start, as one verifier for each token.
// The first verifier has position 1. Hashing is the salt and the cost that the
// start made the verifiers with: the stored ones, or new ones when the
// installation has none.
type TokenUse struct {
	Instance  string
	Verifiers []string
	Hashing   TokenHashing
}

// Validate returns an error that wraps ErrInvalidAgreement for an empty list,
// a list that is too long, a verifier that is not allowed, that occurs twice
// or that has another salt or cost than Hashing, or an instance that is not
// allowed.
func (u TokenUse) Validate() error {
	if err := u.Hashing.Validate(); err != nil {
		return err
	}

	if len(u.Verifiers) == 0 || len(u.Verifiers) > MaxTokenPositions {
		return fmt.Errorf("%w: a list must have 1 to %d tokens", ErrInvalidAgreement, MaxTokenPositions)
	}

	for i, verifier := range u.Verifiers {
		if err := checkVerifier(verifier); err != nil {
			return err
		}

		if !u.Hashing.made(verifier) {
			return fmt.Errorf("%w: position %d has a verifier with another salt or cost", ErrInvalidAgreement, i+1)
		}

		if slices.Contains(u.Verifiers[:i], verifier) {
			return fmt.Errorf("%w: position %d repeats a token", ErrInvalidAgreement, i+1)
		}
	}

	return checkRecordedBy(u.Instance)
}

// TokenPlan is what a start changes in the record: the new tokens, and the
// oldest rows of a position that has too many. Older changes nothing: it holds
// the rows of the listed tokens that have a newer token at their position.
type TokenPlan struct {
	Add   []StoredToken
	Drop  []RecordedToken
	Older []RecordedToken
}

// Plan compares the list with the recorded tokens. It returns a
// *MovedTokenError when a token is recorded for another position. A token
// that is not recorded is a replacement at its position.
func (u TokenUse) Plan(recorded []StoredToken, at time.Time) (TokenPlan, error) {
	byVerifier := make(map[string]RecordedToken, len(recorded))
	byPosition := make(map[int][]RecordedToken, len(u.Verifiers))

	for _, row := range recorded {
		// Defense in depth: the store checks each row that it writes; this
		// check stays so that a row that a person changed in the database
		// does not take part in the comparison.
		if err := row.Validate(); err != nil {
			return TokenPlan{}, damagedRow(tokensTable, row.ID, ValidRecordID(row.ID), err)
		}

		byVerifier[row.Verifier] = row.RecordedToken
		byPosition[row.Position] = append(byPosition[row.Position], row.RecordedToken)
	}

	plan := TokenPlan{Add: nil, Drop: nil, Older: nil}

	for i, verifier := range u.Verifiers {
		position := i + 1

		row, found := byVerifier[verifier]
		if found && row.Position != position {
			return TokenPlan{}, &MovedTokenError{ID: row.ID, Position: position, Recorded: row.Position}
		}

		if found {
			if row.ID != newest(byPosition[position]).ID {
				plan.Older = append(plan.Older, row)
			}

			continue
		}

		plan.Add = append(plan.Add, StoredToken{
			RecordedAt: at.UTC(), ID: ident.NewID(tokenRecordPrefix), RecordedBy: u.Instance, Position: position,
			Verifier: verifier,
		})
		plan.Drop = append(plan.Drop, oldest(byPosition[position])...)
	}

	return plan, nil
}

// oldest returns the rows to drop from the rows of one position, so that one
// more row fits.
func oldest(rows []RecordedToken) []RecordedToken {
	extra := len(rows) - MaxTokensPerPosition + 1
	if extra <= 0 {
		return nil
	}

	return slices.SortedFunc(slices.Values(rows), byAge)[:extra]
}

// newest returns the row of one position that a start recorded last. rows has
// at least one row.
func newest(rows []RecordedToken) RecordedToken { return slices.MaxFunc(rows, byAge) }

// byAge orders the rows of one position from the oldest one to the newest one.
func byAge(a, b RecordedToken) int {
	return cmp.Or(a.RecordedAt.Compare(b.RecordedAt), cmp.Compare(a.ID, b.ID))
}

// Empty reports whether the plan changes nothing.
func (p TokenPlan) Empty() bool { return len(p.Add) == 0 && len(p.Drop) == 0 }

// Changes returns the changes of the audit entry of the plan: the ID of each
// row and the subject of its position, never a verifier. A dropped row has the
// subject as the old value.
func (p TokenPlan) Changes() []audit.Change {
	out := make([]audit.Change, 0, len(p.Add)+len(p.Drop))
	for _, row := range p.Drop {
		subject := identity.StaticTokenSubject(row.Position)
		out = append(out, audit.Change{
			Key: tokenChangeKey(row.ID), Old: &subject, New: "", Layer: "", TakesEffect: "",
		})
	}

	for i := range p.Add {
		out = append(out, audit.Change{
			Key: tokenChangeKey(p.Add[i].ID), Old: nil, New: identity.StaticTokenSubject(p.Add[i].Position),
			Layer: "", TakesEffect: "",
		})
	}

	return out
}

func tokenChangeKey(id string) string { return "bootstrap-tokens/" + id }

// MovedTokenError reports a token whose position in the list is not the
// recorded one. It never holds the token or its verifier.
type MovedTokenError struct {
	// ID names the row of the token.
	ID string
	// Position is the place of the token in the list of the start.
	Position int
	// Recorded is the place that the record holds.
	Recorded int
}

// Error names both positions and the row.
func (e *MovedTokenError) Error() string {
	return fmt.Sprintf("the token at position %d is recorded for position %d (%s)", e.Position, e.Recorded, e.ID)
}

// Unwrap returns ErrTokenMoved.
func (*MovedTokenError) Unwrap() error { return ErrTokenMoved }

// LostHashingError reports recorded tokens whose salt or cost is not the stored
// one. A comparison would find no token of the list, so each start would pass.
type LostHashingError struct {
	// ID names the first row that has another salt or cost.
	ID string
	// Missing is true when the installation has no stored salt.
	Missing bool
}

// Error names the tables and the row.
func (e *LostHashingError) Error() string {
	if e.Missing {
		return fmt.Sprintf("%v: the table %s has rows, but the table %s has none",
			ErrTokenHashingLost, tokensTable, tokenHashingTable)
	}

	return fmt.Sprintf("%v: the row %s of the table %s has another salt or cost than the table %s",
		ErrTokenHashingLost, e.ID, tokensTable, tokenHashingTable)
}

// Unwrap returns ErrTokenHashingLost.
func (*LostHashingError) Unwrap() error { return ErrTokenHashingLost }

// StartUse is what one start compares with the record. A part that is nil is
// not compared: SigningKey with signed checkpoints off, and Tokens for an
// authenticator that keeps no list.
type StartUse struct {
	// At is the time of each new row.
	At         time.Time
	SigningKey *SigningKeyUse
	Tokens     *TokenUse
}

// Validate returns the error of the first part that is not allowed.
func (u StartUse) Validate() error {
	if u.SigningKey != nil {
		if err := u.SigningKey.Validate(); err != nil {
			return err
		}
	}

	if u.Tokens != nil {
		return u.Tokens.Validate()
	}

	return nil
}

// StartRecord is the stored record that a start compares itself with. Hashing
// is nil when the installation has no stored salt.
type StartRecord struct {
	Hashing     *TokenHashing
	SigningKeys []SigningKey
	Tokens      []StoredToken
}

// StartPlan is what a start changes in the record. SigningKey and Hashing are
// nil when the record holds them.
type StartPlan struct {
	SigningKey *SigningKey
	Hashing    *TokenHashing
	Tokens     TokenPlan
}

// Plan compares each part of the start with the record, before the store
// writes a row. So a start that one part refuses leaves nothing of the other
// part in the record. It returns the errors of SigningKeyUse.Check and
// TokenUse.Plan, a *LostHashingError, and ErrTokenHashingStale.
func (u StartUse) Plan(record StartRecord) (StartPlan, error) {
	none := StartPlan{SigningKey: nil, Hashing: nil, Tokens: TokenPlan{Add: nil, Drop: nil, Older: nil}}
	plan := none

	if u.SigningKey != nil {
		row, add, err := u.SigningKey.plan(record.SigningKeys, u.At)
		if err != nil {
			return none, err
		}

		if add {
			plan.SigningKey = &row
		}
	}

	if u.Tokens == nil {
		return plan, nil
	}

	// A damaged row comes first: the check of the salt reads the rows. The
	// check of the salt comes before a moved token, because with another salt
	// the comparison of the tokens means nothing.
	tokens, err := u.Tokens.Plan(record.Tokens, u.At)
	if errors.Is(err, ErrInvalidAgreement) {
		return none, err
	}

	if hashingErr := u.Tokens.checkHashing(record); hashingErr != nil {
		return none, hashingErr
	}

	if err != nil {
		return none, err
	}

	plan.Tokens = tokens
	if record.Hashing == nil {
		plan.Hashing = &u.Tokens.Hashing
	}

	return plan, nil
}

// checkHashing proves that a comparison of the verifiers means something: the
// stored tokens and the tokens of the start have the stored salt and cost.
func (u TokenUse) checkHashing(record StartRecord) error {
	if record.Hashing == nil {
		if len(record.Tokens) > 0 {
			return &LostHashingError{ID: record.Tokens[0].ID, Missing: true}
		}

		return nil
	}

	for i := range record.Tokens {
		if !record.Hashing.made(record.Tokens[i].Verifier) {
			return &LostHashingError{ID: record.Tokens[i].ID, Missing: false}
		}
	}

	if u.Hashing.VerifierPrefix() != record.Hashing.VerifierPrefix() {
		return ErrTokenHashingStale
	}

	return nil
}

// StartEntries are the audit entries of the two parts of a start. Each part
// has its own action and object.
type StartEntries struct {
	SigningKey audit.Entry
	Tokens     audit.Entry
}

// Entries returns the entry of each part that the plan changes, with its
// changes.
func (p StartPlan) Entries(entries *StartEntries) []audit.Entry {
	var out []audit.Entry

	if p.SigningKey != nil {
		e := entries.SigningKey
		e.Changes = append(slices.Clone(e.Changes), p.SigningKey.Change())
		out = append(out, e)
	}

	if !p.Tokens.Empty() {
		e := entries.Tokens
		e.Changes = append(slices.Clone(e.Changes), p.Tokens.Changes()...)
		out = append(out, e)
	}

	return out
}

// ValidKeyID returns an error that wraps ErrInvalidAgreement when id is not
// the ID of a signing key: 16 lowercase hexadecimal digits.
func ValidKeyID(id string) error {
	if len(id) != keyIDLength || strings.Trim(id, "0123456789abcdef") != "" {
		return fmt.Errorf("%w: a key ID must have %d lowercase hexadecimal digits", ErrInvalidAgreement, keyIDLength)
	}

	return nil
}

// ValidRecordID returns an error that wraps ErrInvalidAgreement when id is not
// the ID of a recorded token: the prefix bat- and lowercase letters or digits.
func ValidRecordID(id string) error {
	rest, ok := strings.CutPrefix(id, tokenRecordPrefix)
	if !ok || rest == "" || len(id) > maxRecordIDLength ||
		strings.Trim(rest, "0123456789abcdefghijklmnopqrstuvwxyz") != "" {
		return fmt.Errorf("%w: an ID must be bat- and lowercase letters or digits", ErrInvalidAgreement)
	}

	return nil
}

func decodePublicKey(key string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(key)
	if err != nil || len(raw) != ed25519.PublicKeySize || base64.StdEncoding.EncodeToString(raw) != key {
		return nil, fmt.Errorf("%w: a public key must be %d bytes in standard base64",
			ErrInvalidAgreement, ed25519.PublicKeySize)
	}

	return raw, nil
}

// checkVerifier returns an error for a verifier that no start can make: a token
// never matches it, so each start would record its token as a replacement. The
// part after the last $ is the hash. The caller compares the part before it
// with the salt and the cost.
func checkVerifier(verifier string) error {
	if verifier == "" || len(verifier) > maxVerifierLength {
		return fmt.Errorf("%w: a verifier must have 1 to %d characters", ErrInvalidAgreement, maxVerifierLength)
	}

	for _, r := range verifier {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("$=,+/", r):
		default:
			return fmt.Errorf("%w: a verifier has a character that is not allowed", ErrInvalidAgreement)
		}
	}

	// Strict refuses bits after the last byte, so one hash has one text. The
	// decoder skips a line break, and the loop above refuses it.
	hash := verifier[strings.LastIndexByte(verifier, '$')+1:]

	raw, err := base64.RawStdEncoding.Strict().DecodeString(hash)
	if err != nil || len(raw) != verifierKeyBytes {
		return fmt.Errorf("%w: a verifier must end with the base64 text of %d bytes with no padding",
			ErrInvalidAgreement, verifierKeyBytes)
	}

	return nil
}

func checkRecordedBy(name string) error {
	if err := ValidInstanceID(name); err != nil {
		return fmt.Errorf("%w: instance: %w", ErrInvalidAgreement, err)
	}

	return nil
}

// AgreementStore is the port of the record that each start compares itself
// with: the audit signing keys and the bootstrap admin tokens of the
// installation. The rows live in the control tables, which a restore never
// replaces and a backup leaves out. It is no list of instances.
//
// Each method that changes the record appends the entry in the same
// transaction, so no change commits without it. Each write also returns the
// error of a binary below the minimum of the schema, and it works in
// maintenance mode.
type AgreementStore interface {
	// CompareStart compares use with the record in one read and returns the
	// plan of StartUse.Plan. It writes nothing and takes no lock, so another
	// start can change the record after it: only RecordStart decides. A start
	// calls it before its first write. It returns the errors of RecordStart.
	CompareStart(ctx context.Context, use StartUse) (StartPlan, error)
	// RecordStart compares use with the record under a lock and writes the plan
	// of StartUse.Plan. It compares the signing keys, the tokens and the salt
	// before the first write, so a refused start changes nothing. For each part
	// that the plan changes, it appends the entry of the part with the changes.
	// entries is not nil, and the store does not change it.
	// It returns the errors of StartUse.Plan, ErrInvalidAgreement for a value
	// or a row that is not allowed, and ErrUnavailable when the store fails.
	RecordStart(ctx context.Context, use StartUse, entries *StartEntries) (StartPlan, error)
	// GetTokenHashing returns the stored salt and cost. It returns
	// ErrNoTokenHashing when the installation has none, ErrInvalidAgreement for
	// a row that is not allowed, and ErrUnavailable when the store fails.
	GetTokenHashing(ctx context.Context) (TokenHashing, error)
	// ListSigningKeys returns every recorded key, oldest first. It returns
	// ErrUnavailable when the store fails.
	ListSigningKeys(ctx context.Context) ([]SigningKey, error)
	// DeleteSigningKey deletes the row of id and appends e. It returns
	// ErrSigningKeyNotFound when no row has id, ErrInvalidAgreement for an ID
	// that is not allowed, and ErrUnavailable when the store fails. A context
	// with an idempotency.Completion stores the answer in the transaction of the
	// delete, and the call returns idempotency.ErrLost and changes nothing when
	// the pending record is not in place.
	DeleteSigningKey(ctx context.Context, id string, e audit.Entry) error
	// ListBootstrapTokens returns every recorded token by position, then oldest
	// first, with no verifier. It returns ErrUnavailable when the store
	// fails.
	ListBootstrapTokens(ctx context.Context) ([]RecordedToken, error)
	// DeleteBootstrapToken deletes the row of id and appends e. It returns
	// ErrTokenRecordNotFound when no row has id, ErrInvalidAgreement for an
	// ID that is not allowed, and ErrUnavailable when the store fails. It takes
	// an idempotency.Completion as DeleteSigningKey does.
	DeleteBootstrapToken(ctx context.Context, id string, e audit.Entry) error
}
