package principal

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ClassificationWrite is what each write of a ClassificationStore carries.
// For the installation, Fence is the zero value and Entry is in the scope
// audit.ServerScope. For a namespace, Fence is the fence of the namespace and
// Entry is in its audit log.
type ClassificationWrite struct {
	Fence namespace.Fence
	Entry audit.Entry
}

// ExternalRename is the new name of an external account. An empty DisplayName
// keeps the display name of the principal.
type ExternalRename struct {
	Key         ExternalKey
	Username    string
	DisplayName string
}

// ClassificationStore keeps the service classification rules and the
// principals of external accounts. It is the only port that changes the kind
// of a stored principal.
//
// Each write checks the fence of a namespace and appends its audit entry in
// its own transaction: both commit, or neither. A write returns
// audit.ErrInvalidEntry for an entry that fails validation or that names
// another scope, and namespace.ErrFenced or namespace.ErrNotFound from the
// fence check. The time of the change is w.Entry.At, and the actor of a
// classification is w.Entry.Subject.
//
// A write that classifies an existing principal returns
// access.ErrLastSiteAdministrator when it would leave the installation with
// no site administrator, and ErrBreakGlassKind when the principal is a
// break-glass account. It returns ErrPersonRecords when the principal
// sponsors an agent or has a password, a passkey or a second factor. The
// whole write then changes nothing.
//
// A store does not check access: the caller does.
type ClassificationStore interface {
	ExternalPrincipalStore
	ClassificationRuleStore
}

// ExternalPrincipalStore keeps the principals of external accounts.
type ExternalPrincipalStore interface {
	// CreateExternalPrincipal stores p as the principal of the account a, with
	// the username of a. In the transaction it reads the rules of the
	// installation and, for a principal of a namespace, of that namespace.
	// The first rule that matches a gives the kind KindService and the
	// classification, and the store adds the rule to the entry. It returns
	// the stored principal. It gives no grant. It returns:
	//   - ErrExternalAccountInvalid or ErrInvalid for values that
	//     ValidateNewExternal refuses, and for a namespace of p that is not
	//     the namespace of the fence.
	//   - ErrAlreadyExists when the ID or the subject is taken, or when a
	//     principal that exists has the key.
	//   - ErrReservedSubject as CreatePrincipal does.
	CreateExternalPrincipal(
		ctx context.Context, p Principal, a ExternalAccount, w ClassificationWrite,
	) (ExternalPrincipal, error)
	// GetExternalPrincipal returns the principal of an external account with
	// the ID id. It returns ErrNotFound for an unknown or deleted principal,
	// and for a principal with no external account.
	GetExternalPrincipal(ctx context.Context, id string) (ExternalPrincipal, error)
	// GetExternalPrincipalByKey returns the principal that exists with the
	// key, or ErrNotFound. No method finds a principal by its username.
	GetExternalPrincipalByKey(ctx context.Context, key ExternalKey) (ExternalPrincipal, error)
	// RenameExternalPrincipal stores the new username of the account r.Key.
	// When the username changes into a glob of a rule that applies, the
	// principal gets the classification of ClassifyRename and the kind
	// KindService, and the store adds the rule to the entry. A classified
	// principal keeps its classification. When neither the username nor the
	// display name changes, the store writes nothing, also no entry, and the
	// bool is false. It returns ErrNotFound for an unknown key and for a
	// principal that is not in the scope of w, and
	// ErrExternalAccountInvalid for a username that is not valid.
	RenameExternalPrincipal(
		ctx context.Context,
		r ExternalRename,
		w ClassificationWrite,
	) (ExternalPrincipal, bool, error)
	// SetExternalPrincipalOwner stores the person who answers for the
	// principal id. An empty ownerID removes the owner. It returns
	// ErrNotFound for a principal that has no external account or that is not
	// in the scope of w, and ErrOwnerInvalid for an owner that is not a
	// person of the installation that exists and is not disabled.
	SetExternalPrincipalOwner(ctx context.Context, id, ownerID string, w ClassificationWrite) error
	// RemoveClassification makes the principal id of the installation a
	// person again and removes its classification. The entry needs a reason:
	// a write with none returns ErrClassificationInvalid. It returns
	// ErrNotFound for an unknown principal and for a principal of a
	// namespace, which is always a service principal, and ErrNotClassified
	// for a principal with no classification.
	RemoveClassification(ctx context.Context, id string, w ClassificationWrite) error
}

// ClassificationRuleStore keeps the classification rules.
type ClassificationRuleStore interface {
	// ListClassificationRules returns the rules of the scope, ordered by
	// creation time, then ID. A stored row that fails the checks of a rule is
	// an error, because a rule that is left out would classify too little.
	ListClassificationRules(ctx context.Context, scope ClassificationScope) ([]ClassificationRule, error)
	// GetClassificationRule returns the rule id of the scope, or ErrNotFound.
	GetClassificationRule(
		ctx context.Context, scope ClassificationScope, id ClassificationRuleID,
	) (ClassificationRule, error)
	// PreviewClassificationRule returns the existing principals that the
	// rule would classify, and changes nothing. The set holds each principal
	// that exists in the scope of the rule, that has an external account and
	// no classification, and whose stored account the rule matches. The
	// stored account has a username only, so the set of a claim or an LDAP
	// matcher is empty.
	PreviewClassificationRule(ctx context.Context, r ClassificationRule) (ReclassifySet, error)
	// CreateClassificationRule stores r. In the transaction it reads the set
	// of PreviewClassificationRule, calls ExistingPrincipals.Decide with the
	// value of r and expectedDigest, and classifies the principals that
	// Decide returns. It adds the value, the matched principals, the
	// classified principals and their counts to the entry, and returns the
	// matched set. It returns:
	//   - the error of Decide, and changes nothing.
	//   - ErrAlreadyExists when the ID is taken.
	//   - ErrRuleLimit when the scope holds MaxClassificationRules rules.
	//   - ErrOwnerInvalid as SetExternalPrincipalOwner does.
	//   - ErrClassificationInvalid for the zero rule, and for a scope of r
	//     that is not the scope of w.
	CreateClassificationRule(
		ctx context.Context, r ClassificationRule, expectedDigest string, w ClassificationWrite,
	) (ReclassifySet, error)
	// UpdateClassificationRule stores r over the rule with its ID, as
	// CreateClassificationRule does. The scope, the creator and the creation
	// time do not change. It returns ErrNotFound for a rule that is not in
	// the scope of r, and ErrRuleStale when the revision of r is not one past
	// the stored one. The principals that the rule classified before stay
	// service principals.
	UpdateClassificationRule(
		ctx context.Context, r ClassificationRule, expectedDigest string, w ClassificationWrite,
	) (ReclassifySet, error)
	// DeleteClassificationRule removes the rule id of the scope. The
	// principals that it classified stay service principals, and keep the ID
	// of the rule. It returns ErrNotFound, and ErrRuleStale when revision is
	// not the stored one.
	DeleteClassificationRule(
		ctx context.Context, scope ClassificationScope, id ClassificationRuleID, revision int64, w ClassificationWrite,
	) error
}
