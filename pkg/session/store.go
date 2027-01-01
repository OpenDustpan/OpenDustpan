package session

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
)

// ValidateRenewal returns ErrInvalid unless the session names a session and a
// principal and generation is not zero.
func (s Session) ValidateRenewal(generation uint64) error {
	if s.ID == "" || s.PrincipalID == "" || generation == 0 {
		return fmt.Errorf("%w: a renewal needs a session, a principal and a generation", ErrInvalid)
	}

	return nil
}

// Store is the persistence port for sessions. Sessions
// belong to the installation, so no write carries a namespace fence.
//
// Each change of a session takes the audit entry of the change, in the scope
// audit.ServerScope, and appends it in the same transaction as the change:
// both commit, or neither. A change returns audit.ErrInvalidEntry, and
// changes nothing, when the entry fails validation or names another scope.
//
// A store keeps the digest of each secret, never the secret.
type Store interface {
	// CreateSession persists s with the digest d of its secret, sets the
	// last sign-in time of its principal to s.CreatedAt when that is later
	// than the one it holds, and appends e, in one transaction. It returns
	// ErrInvalid when s fails validation, ErrAlreadyExists when the ID or
	// the digest is taken, ErrPrincipalNotFound when the principal
	// s.PrincipalID does not exist, was deleted or is not a person, and
	// ErrPrincipalDisabled when it is disabled.
	//
	// It returns the session that it stored: s with the session generation of
	// its principal, which is never 0. A generation of 0 in s takes the stored
	// generation in this write, and another generation that is not the stored
	// one returns ErrGenerationChanged.
	// With an idempotency.Completion in ctx, it finishes the request in
	// the same transaction with the session ID (a string), never its secret.
	CreateSession(ctx context.Context, s Session, d Digest, e audit.Entry) (Session, error)
	// GetSession returns the session with the ID id, or ErrNotFound.
	GetSession(ctx context.Context, id string) (Session, error)
	// GetSessionByDigest returns the session whose secret has the digest
	// d, with its owner (its activity time and its break-glass flag too),
	// the stored digest, the session policy and the account part of the
	// access token policy, all from one read. It returns ErrNotFound when
	// no session has the digest, or when the owner was deleted. An ended
	// session comes back as it is, and a disabled owner comes back with
	// its disable time: the caller decides.
	GetSessionByDigest(ctx context.Context, d Digest) (Match, error)
	// TouchSession sets the last use of the session id to at, when the
	// session has not ended, is not idle or expired under l at that time
	// (see Limits.ActiveAfter), and its last use is at or before at minus
	// every.
	// A touch writes no audit entry. It returns nil when the session does
	// not exist, ended, is idle or expired, or was used recently.
	TouchSession(ctx context.Context, id string, at time.Time, every time.Duration, l Limits) error
	// EndSession sets the end time of the session id to e.At and its end
	// reason to reason, and appends e, in one transaction. It returns
	// ErrInvalid for a reason that ValidEndReason refuses, ErrNotFound when
	// no such session exists, and ErrEnded when it ended.
	EndSession(ctx context.Context, id string, reason EndReason, e audit.Entry) error
	// RenewSession gives the session s.ID of the principal s.PrincipalID the
	// secret with the digest d and the generation, and appends e, in one
	// transaction. The old secret stops at once. The ID, the start, the
	// sign-in time, the last use and the provider stay, so the session keeps
	// its deadlines. It returns ErrInvalid for a zero generation or an empty
	// ID, ErrNotFound when the principal has no such session, ErrEnded when it
	// ended, ErrPrincipalNotFound and ErrPrincipalDisabled as CreateSession
	// does, ErrGenerationChanged when generation is not the stored one of the
	// principal or not higher than the one of the session, and ErrAlreadyExists
	// when a session has the digest.
	RenewSession(ctx context.Context, s Session, generation uint64, d Digest, e audit.Entry) error
}
