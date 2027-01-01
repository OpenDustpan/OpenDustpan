package accesstoken

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// ErrListWidening refuses a change that admits more addresses.
var ErrListWidening = fmt.Errorf("cannot widen the token IP allowlist: %w", identity.ErrDenied)

// IPAllowlistError identifies the token for the denial entry. Its text
// contains neither the token ID nor the stored value.
type IPAllowlistError struct{ TokenID string }

func (*IPAllowlistError) Error() string { return "invalid stored token IP allowlist" }
func (*IPAllowlistError) Unwrap() error { return ipallow.ErrInvalidList }

// WithIPAllowlist returns a copy with the parsed list from the store.
func (t Token) WithIPAllowlist(list ipallow.List) Token {
	t.ipAllowlist, t.unreadableIPAllowlist = list, false
	return t
}

// WithUnreadableIPAllowlist returns a copy whose stored list does not decode.
// The copy has no list, and the check of the address refuses each address.
func (t Token) WithUnreadableIPAllowlist() Token {
	t.ipAllowlist, t.unreadableIPAllowlist = ipallow.List{}, true
	return t
}

// IPAllowlist returns the stored list. An empty list imposes no restriction.
func (t Token) IPAllowlist() ipallow.List { return t.ipAllowlist }

// Store is the persistence port for access tokens. Tokens belong to the
// installation, so no write carries a namespace fence.
//
// Each change takes the audit entry of the change, in the scope
// audit.ServerScope, and appends it in the same transaction as the change
// (ADR 60, fail closed): both commit, or neither. A change returns
// audit.ErrInvalidEntry, and changes nothing, when the entry fails
// validation or names another scope. The time of the change is e.At.
//
// A store keeps the digest of each secret, never the secret.
type Store interface {
	TokenStore
	OwnerReader
	PolicyStore
}

// OwnerReader reads the owner of a token.
type OwnerReader interface {
	// OwnerIsExternal reports whether the principal principalID is an external
	// service principal: a service principal that has an account at a sign-in
	// provider. It returns ErrPrincipalNotFound when the principal does not
	// exist or was deleted.
	OwnerIsExternal(ctx context.Context, principalID string) (bool, error)
}

// IssueCheck checks the issue in the token write transaction, after the
// installation lock and before the insert. An error aborts the write.
type IssueCheck func(context.Context, access.ReachReads) error

// TokenStore keeps the token records.
type TokenStore interface {
	// CreateToken persists t with the digest d of its secret. It returns
	// ErrAlreadyExists when the ID or the digest is taken, and
	// ErrPrincipalNotFound when the principal t.PrincipalID does not exist
	// or was deleted, and ErrUnknownKind when t.Kind is not a kind that this
	// version issues. The statement that inserts the token checks the principal
	// too: it returns ErrExternalOwner for an external service principal, and
	// ErrWrongKind for a personal token of a principal that is not a person and
	// for any other token of a person.
	// The store returns ErrInvalid for a nil check. It returns a check
	// error unchanged and stores neither the token nor the success entry.
	CreateToken(ctx context.Context, t Token, d Digest, e audit.Entry, check IssueCheck) error
	// GetToken returns the token with the ID id, or ErrNotFound.
	GetToken(ctx context.Context, id string) (Token, error)
	// GetTokenByDigest returns the token whose secret has the digest d, with
	// its owner, the stored digest and the token policy of the
	// installation, read in one lookup, so a policy change applies to the
	// next lookup on every instance. It returns ErrNotFound when no token
	// has the digest. A disabled owner comes back with its disable time,
	// and an external service principal with Owner.External.
	// Two errors come with the Match, so that the caller can name the token
	// that it refuses: ErrOwnerDeleted when the owner was deleted, and
	// IPAllowlistError when the stored list does not decode. The list of the
	// Token then contains no address. The caller must never admit either Token.
	GetTokenByDigest(ctx context.Context, d Digest) (Match, error)
	// ListTokens returns the tokens that match q, newest first: the rows of
	// q and the count of every row that matches the filters of q, with no
	// regard to the cursor, read in one transaction. A stored row of an unknown
	// kind is not in the rows, and the adapter logs it: one such row does not
	// fail the page.
	ListTokens(ctx context.Context, q Query) ([]Token, int64, error)
	// RevokeToken sets the revoke time of the token id to e.At. It returns
	// ErrNotFound when no such token exists, ErrEnded when it was revoked,
	// and ErrUnknownKind, with no change, when the row has a kind that this
	// version does not know.
	RevokeToken(ctx context.Context, id string, e audit.Entry) error
	// RotateToken ends the token r.OldID and issues r.Next with the digest
	// r.Digest in one transaction. It sets the expiry of the old token to
	// r.OldEndsAt when that is earlier, and its ReplacedBy to r.Next.ID. It
	// returns ErrNotFound when no token r.OldID exists, ErrEnded when it is
	// not active at e.At or a rotation replaced it, and the errors of
	// CreateToken for r.Next.
	// The check runs before the old token changes. A nil check returns
	// ErrInvalid. A check error leaves both records unchanged.
	RotateToken(ctx context.Context, r Replacement, e audit.Entry, check IssueCheck) error
	// SetTokenIPAllowlist replaces the list, or clears it for a zero list.
	// It returns ErrNotFound, ErrEnded, ErrUnknownKind or ipallow.ErrInvalidList
	// for a missing, ended, unknown or corrupt row. With narrowOnly it returns
	// ErrListWidening for a clear or a wider list on a restricted token.
	SetTokenIPAllowlist(ctx context.Context, id string, list ipallow.List, narrowOnly bool, e audit.Entry) error
	// TouchToken sets the last-used time of the token id to at, when no
	// time is set or the set time is at or before at minus every. A touch
	// writes no audit entry. It returns nil when the token does not exist
	// or the time is recent.
	TouchToken(ctx context.Context, id string, at time.Time, every time.Duration) error
}

// PolicyStore keeps the token life cycle policy and runs the inactivity
// disable.
type PolicyStore interface {
	// GetPolicy returns the policy of the installation: the seeded
	// DefaultPolicy until a change.
	GetPolicy(ctx context.Context) (Policy, error)
	// UpdatePolicy reads the policy, calls update with it, and writes the
	// policy and the audit entry that update returns, in one transaction
	// that holds the lock of the audit scope @server: two changes run one
	// after the other, and each one sees the result of the one before. An
	// error of update ends the transaction with no change, and UpdatePolicy
	// returns it as it is. It returns the stored policy.
	UpdatePolicy(ctx context.Context, update PolicyUpdate) (Policy, error)
	// SweepInactive disables the inactive tokens and user accounts of s in
	// one transaction, at the time of the database clock. It skips a token
	// that is revoked, disabled or expired at that time, and a principal
	// that is deleted or disabled. It appends one audit entry for each
	// record it disables, made by entry from the time of the run and the
	// audit object of the record (TokenRef for a token, principal.Ref for a
	// principal), in the same transaction: all of them commit, or none. It
	// returns the time of the run and what it disabled.
	SweepInactive(ctx context.Context, s Sweep, entry SweepEntryFunc) (SweepResult, error)
}

// PolicyUpdate returns the new policy and the audit entry of a change, from
// the policy that the store holds. An error refuses the change.
type PolicyUpdate func(old Policy) (Policy, audit.Entry, error)

// SweepEntryFunc returns the audit entry of one record that a sweep
// disables, from the time of the run and the audit object of the record.
type SweepEntryFunc func(at time.Time, object string) audit.Entry

// Match is the answer of a lookup by digest: the token, its owner, the
// digest that the store keeps, and the token policy of the installation,
// read in the same lookup.
type Match struct {
	Token  Token
	Owner  Owner
	Digest Digest
	Policy Policy
}

// Defense in depth: the SQL stores join the token to its owner. Check
// the binding here too, before using the owner's authority or token list.
func (m Match) matchesCredential(d Digest) bool {
	return m.Digest.Equal(d) && m.Token.PrincipalID != "" && m.Token.PrincipalID == m.Owner.ID
}

// Replacement is one rotation as a store writes it: the old token, its new
// end time, and the new token with the digest of its secret.
type Replacement struct {
	OldEndsAt time.Time
	OldID     string
	Next      Token
	Digest    Digest
}

// Query is a page request as a store reads it. PrincipalID keeps the tokens
// of one principal, or of every principal when it is empty. Filter keeps
// the tokens by their status at the time At: active (not revoked, not
// disabled, and with an expiry after At), expiring (active, and with an
// expiry at or before At plus ExpiringWithin), or ended (revoked, disabled,
// or with an expiry at or before At). FilterAll keeps every token. When HasAfter is set, the rows come after the
// row with the creation time AfterCreatedAt and the ID AfterID in the order
// newest first: an earlier creation time, or the same time and a smaller
// ID. Limit bounds the rows.
type Query struct {
	At             time.Time
	AfterCreatedAt time.Time
	PrincipalID    string
	AfterID        string
	Filter         Filter
	Limit          int
	HasAfter       bool
}
