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

	maxVerifierLength = 256
	keyIDLength       = 16
	maxRecordIDLength = 64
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
			return false, err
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

// Change returns the change of the audit entry of a new row.
func (k SigningKey) Change() audit.Change {
	return audit.Change{Key: "audit-signing-keys", Old: nil, New: k.ID, Layer: "", TakesEffect: ""}
}

// UnknownKeysError reports the recorded keys that a start does not know.
type UnknownKeysError struct {
	Keys []SigningKey
}

// Error names the IDs of the keys.
func (e *UnknownKeysError) Error() string {
	ids := make([]string, 0, len(e.Keys))
	for _, key := range e.Keys {
		ids = append(ids, key.ID)
	}

	return ErrSigningKeyUnknown.Error() + ": " + strings.Join(ids, ", ")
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

// StoredTokenHashing returns the salt and the cost of a stored row. It returns
// an error that wraps ErrInvalidAgreement for a value outside the range of its
// field, so that a row that a person changed never becomes another cost.
func StoredTokenHashing(salt []byte, memoryKiB, iterations, parallelism int64) (TokenHashing, error) {
	if memoryKiB < 0 || memoryKiB > math.MaxUint32 || iterations < 0 || iterations > math.MaxUint32 ||
		parallelism < 0 || parallelism > math.MaxUint8 {
		return TokenHashing{}, fmt.Errorf("%w: a cost of the token hash is out of range", ErrInvalidAgreement)
	}

	h := TokenHashing{
		Salt: salt, MemoryKiB: uint32(memoryKiB), Iterations: uint32(iterations), Parallelism: uint8(parallelism),
	}

	return h, h.Validate()
}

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
// The first verifier has position 1.
type TokenUse struct {
	Instance  string
	Verifiers []string
}

// Validate returns an error that wraps ErrInvalidAgreement for an empty list,
// a list that is too long, a verifier that is not allowed or that occurs
// twice, or an instance that is not allowed.
func (u TokenUse) Validate() error {
	if len(u.Verifiers) == 0 || len(u.Verifiers) > MaxTokenPositions {
		return fmt.Errorf("%w: a list must have 1 to %d tokens", ErrInvalidAgreement, MaxTokenPositions)
	}

	for i, verifier := range u.Verifiers {
		if err := checkVerifier(verifier); err != nil {
			return err
		}

		if slices.Contains(u.Verifiers[:i], verifier) {
			return fmt.Errorf("%w: position %d repeats a token", ErrInvalidAgreement, i+1)
		}
	}

	return checkRecordedBy(u.Instance)
}

// TokenPlan is what a start changes in the record: the new tokens, and the
// oldest rows of a position that has too many.
type TokenPlan struct {
	Add  []StoredToken
	Drop []RecordedToken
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
			return TokenPlan{}, err
		}

		byVerifier[row.Verifier] = row.RecordedToken
		byPosition[row.Position] = append(byPosition[row.Position], row.RecordedToken)
	}

	plan := TokenPlan{Add: nil, Drop: nil}

	for i, verifier := range u.Verifiers {
		position := i + 1

		row, found := byVerifier[verifier]
		if found && row.Position != position {
			return TokenPlan{}, &MovedTokenError{ID: row.ID, Position: position, Recorded: row.Position}
		}

		if found {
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

	slices.SortFunc(rows, func(a, b RecordedToken) int {
		return cmp.Or(a.RecordedAt.Compare(b.RecordedAt), cmp.Compare(a.ID, b.ID))
	})

	return rows[:extra]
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
	// RecordSigningKey compares use with the recorded keys under a lock and
	// adds the key of use when no row holds it. It appends e, with the
	// change, only then, and reports it as added. The time of the row is the
	// time of e. It returns an *UnknownKeysError, and changes nothing, when
	// use does not know a recorded key, ErrInvalidAgreement for a value or a
	// row that is not allowed, and ErrUnavailable when the store fails.
	RecordSigningKey(ctx context.Context, use SigningKeyUse, e audit.Entry) (added bool, err error)
	// ListSigningKeys returns every recorded key, oldest first. It returns
	// ErrUnavailable when the store fails.
	ListSigningKeys(ctx context.Context) ([]SigningKey, error)
	// DeleteSigningKey deletes the row of id and appends e. It returns
	// ErrSigningKeyNotFound when no row has id, ErrInvalidAgreement for an ID
	// that is not allowed, and ErrUnavailable when the store fails.
	DeleteSigningKey(ctx context.Context, id string, e audit.Entry) error
	// KeepTokenHashing stores candidate when the installation has no salt
	// yet, and returns the stored salt and cost. It returns
	// ErrInvalidAgreement for a candidate or a row that is not allowed, and
	// ErrUnavailable when the store fails.
	KeepTokenHashing(ctx context.Context, candidate TokenHashing) (TokenHashing, error)
	// RecordBootstrapTokens compares use with the recorded tokens under a lock and
	// writes the plan of TokenUse.Plan. It appends e, with the changes, only
	// when the plan is not empty. It returns a *MovedTokenError, and changes
	// nothing, for a token that is recorded for another position,
	// ErrInvalidAgreement for a value or a row that is not allowed, and
	// ErrUnavailable when the store fails.
	RecordBootstrapTokens(ctx context.Context, use TokenUse, e audit.Entry) (TokenPlan, error)
	// ListBootstrapTokens returns every recorded token by position, then oldest
	// first, with no verifier. It returns ErrUnavailable when the store
	// fails.
	ListBootstrapTokens(ctx context.Context) ([]RecordedToken, error)
	// DeleteBootstrapToken deletes the row of id and appends e. It returns
	// ErrTokenRecordNotFound when no row has id, ErrInvalidAgreement for an
	// ID that is not allowed, and ErrUnavailable when the store fails.
	DeleteBootstrapToken(ctx context.Context, id string, e audit.Entry) error
}
