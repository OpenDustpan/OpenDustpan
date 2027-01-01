package accesstoken

import (
	"errors"
	"slices"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ActionAuthenticate is the audit action of a refused access token. It is not
// an authorization action: no role holds it.
const ActionAuthenticate = "token:authenticate"

// Reason is the cause of a refusal. The values are a closed list.
type Reason string

// Reasons of a refusal.
const (
	// ReasonNotSecret is a value that does not have the form of a secret.
	ReasonNotSecret Reason = "not a secret"
	// ReasonUnknown is a value of the form of a secret that no token has.
	ReasonUnknown Reason = "unknown token"
	// ReasonExpired is a token whose expiry passed.
	ReasonExpired Reason = "expired"
	// ReasonRevoked is a token that a revoke ended.
	ReasonRevoked Reason = "revoked"
	// ReasonDisabled is a token that the inactivity disable ended.
	ReasonDisabled Reason = "disabled"
	// ReasonPrincipalDisabled is a token whose principal is disabled.
	ReasonPrincipalDisabled Reason = "principal disabled"
	// ReasonPrincipalDeleted is a token whose principal was deleted.
	ReasonPrincipalDeleted Reason = "principal deleted"
	// ReasonExternalOwner is a token of an external service principal: the server
	// cannot check its account in the source.
	ReasonExternalOwner Reason = "external service principal"
	// ReasonOwnerMisfit is a personal token whose principal is not a person, or
	// another token whose principal is a person.
	ReasonOwnerMisfit Reason = "owner does not fit the token"
	// ReasonNamespaceService is a token of the namespace service principal.
	ReasonNamespaceService Reason = "namespace service principal"
	// ReasonHousekeeping is a token of a housekeeping principal.
	ReasonHousekeeping Reason = "housekeeping principal"
	// ReasonBreakGlass is a token of a break-glass account.
	ReasonBreakGlass Reason = "break-glass account"
	// ReasonTokenInactive is a token that the policy counts as inactive.
	ReasonTokenInactive Reason = "token inactive"
	// ReasonAccountInactive is a token whose account the policy counts as inactive.
	ReasonAccountInactive Reason = "account inactive"
	// ReasonUnknownKind is a token of a kind that this version does not know.
	ReasonUnknownKind Reason = "unknown kind"
	// ReasonMakerPath is a service token whose maker lost the path to its principal.
	ReasonMakerPath Reason = "maker without path"
)

// Reasons returns every Reason, in a fixed order.
func Reasons() []Reason {
	return []Reason{
		ReasonNotSecret,
		ReasonUnknown,
		ReasonExpired,
		ReasonRevoked,
		ReasonDisabled,
		ReasonPrincipalDisabled,
		ReasonPrincipalDeleted,
		ReasonExternalOwner,
		ReasonOwnerMisfit,
		ReasonNamespaceService,
		ReasonHousekeeping,
		ReasonBreakGlass,
		ReasonTokenInactive,
		ReasonAccountInactive,
		ReasonUnknownKind,
		ReasonMakerPath,
	}
}

// Valid reports whether r is one of Reasons.
func (r Reason) Valid() bool {
	return slices.Contains(Reasons(), r)
}

// refusalText is the text of every Refusal: the answer never tells one reason
// from another.
const refusalText = "unauthenticated"

// RefusalError is the error of a refused access token. Unwrap answers
// identity.ErrUnauthenticated. Error answers the same text for every Reason.
// It has no exported constructor: refuse builds it.
type RefusalError struct {
	Reason Reason
	// TokenID is empty when no token is known: ReasonNotSecret, ReasonUnknown.
	TokenID string
	cause   error
}

// Error answers the fixed text of every reason. It answers the same text for a
// nil receiver, so an error that wraps a typed nil pointer never panics.
func (r *RefusalError) Error() string { return refusalText }

// Unwrap answers identity.ErrUnauthenticated, and the cause when the refusal
// has one (for example ErrUnknownKind). A nil receiver answers
// identity.ErrUnauthenticated only: an errors.Is on a wrapped typed nil pointer
// must not panic.
func (r *RefusalError) Unwrap() []error {
	if r == nil || r.cause == nil {
		return []error{identity.ErrUnauthenticated}
	}

	return []error{identity.ErrUnauthenticated, r.cause}
}

// refuse builds the refusal of a token. cause is for errors.Is only and never
// shows in the text.
func refuse(reason Reason, tokenID string, cause error) error {
	return &RefusalError{Reason: reason, TokenID: tokenID, cause: cause}
}

// reasonOfStatus maps an ended status to its reason.
func reasonOfStatus(s Status) Reason {
	switch s {
	case StatusExpired:
		return ReasonExpired
	case StatusRevoked:
		return ReasonRevoked
	case StatusDisabled:
		return ReasonDisabled
	case StatusActive:
		return ""
	default:
		return ReasonUnknown
	}
}

// AsRefusal returns the RefusalError in the chain of err.
//
// It never returns a nil pointer: when the chain holds no RefusalError, it
// returns an empty one and false.
func AsRefusal(err error) (*RefusalError, bool) {
	var r *RefusalError

	if !errors.As(err, &r) || r == nil {
		return new(RefusalError), false
	}

	return r, true
}
