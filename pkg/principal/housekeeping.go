package principal

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// HousekeepingPurpose names one housekeeping purpose. A value comes only from
// HousekeepingPurposes. A purpose is one principal that holds one or two
// roles: a role granted on the installation (@server) and a role granted on
// each namespace. No role granted on the installation holds an action inside a
// namespace, so that a revoke of a grant on a namespace denies the action on
// that namespace.
type HousekeepingPurpose struct {
	name             string
	subject          string
	installationRole string
	namespaceRole    string
}

// Name returns the stable name of the purpose.
func (p HousekeepingPurpose) Name() string { return p.name }

// Subject returns the stable subject of the principal of the purpose.
func (p HousekeepingPurpose) Subject() string { return p.subject }

// ID returns the stable ID of the principal of the purpose, as the baseline
// of each store dialect writes it.
func (p HousekeepingPurpose) ID() string { return "prn-housekeeping-" + p.name }

// InstallationRole returns the name of the role that the principal holds on
// the installation (@server), or "" when the purpose does not act on the
// installation. The baseline of each store dialect writes this grant.
func (p HousekeepingPurpose) InstallationRole() string { return p.installationRole }

// NamespaceRole returns the name of the role that the principal holds on each
// namespace, or "" when the purpose does not act inside a namespace. The
// creation of a namespace writes this grant.
func (p HousekeepingPurpose) NamespaceRole() string { return p.namespaceRole }

// ActsOnInstallation reports whether the principal of the purpose holds a
// grant on the installation (@server).
func (p HousekeepingPurpose) ActsOnInstallation() bool { return p.installationRole != "" }

// ActsInsideNamespace reports whether the principal of the purpose holds a
// grant on each namespace.
func (p HousekeepingPurpose) ActsInsideNamespace() bool { return p.namespaceRole != "" }

// housekeepingPurposeList returns the closed list of housekeeping purposes, in
// name order.
func housekeepingPurposeList() []HousekeepingPurpose {
	return []HousekeepingPurpose{
		{
			name: "agent-reaper", subject: "housekeeping:agent-reaper",
			installationRole: "housekeeping-agent-reveal-sweep", namespaceRole: "housekeeping-agent-run-reaper",
		},
		{
			name: "artifact-sweep", subject: "housekeeping:artifact-sweep",
			installationRole: "housekeeping-artifact-sweep", namespaceRole: "",
		},
		{
			name: "blob-sweep", subject: "housekeeping:blob-sweep",
			installationRole: "housekeeping-blob-sweep", namespaceRole: "",
		},
		{
			name: "checkpoint-sweep", subject: "housekeeping:checkpoint-sweep",
			installationRole: "housekeeping-checkpoint-sweep", namespaceRole: "",
		},
		{
			name: "grant-expiry", subject: "housekeeping:grant-expiry",
			installationRole: "housekeeping-grant-expiry", namespaceRole: "",
		},
		{
			name: "history-retention", subject: "housekeeping:history-retention",
			installationRole: "", namespaceRole: "housekeeping-history-retention",
		},
		{
			name: "issuer-rotation", subject: "housekeeping:issuer-rotation",
			installationRole: "", namespaceRole: "housekeeping-issuer-rotation",
		},
		{
			name: "item-key-cleanup", subject: "housekeeping:item-key-cleanup",
			installationRole: "", namespaceRole: "housekeeping-item-key-cleanup",
		},
		{
			name: "job-reconcile", subject: "housekeeping:job-reconcile",
			installationRole: "", namespaceRole: "housekeeping-job-reconcile",
		},
		{
			name: "name-lock-prune", subject: "housekeeping:name-lock-prune",
			installationRole: "housekeeping-name-lock-prune", namespaceRole: "",
		},
		{
			name: "profile-purge", subject: "housekeeping:profile-purge",
			installationRole: "", namespaceRole: "housekeeping-profile-purge",
		},
		{
			name: "registry-sweep", subject: "housekeeping:registry-sweep",
			installationRole: "housekeeping-registry-sweep", namespaceRole: "",
		},
		{
			name: "saved-view-cleanup", subject: "housekeeping:saved-view-cleanup",
			installationRole: "", namespaceRole: "housekeeping-saved-view-cleanup",
		},
		{
			name: "source-sweep", subject: "housekeeping:source-sweep",
			installationRole: "housekeeping-source-sweep", namespaceRole: "",
		},
		{
			name: "temp-admin-expiry", subject: "housekeeping:temp-admin-expiry",
			installationRole: "housekeeping-temp-admin-expiry", namespaceRole: "",
		},
		{
			name: "token-sweep", subject: "housekeeping:token-sweep",
			installationRole: "housekeeping-token-sweep", namespaceRole: "",
		},
		{
			name: "write-back-cleanup", subject: "housekeeping:write-back-cleanup",
			installationRole: "", namespaceRole: "housekeeping-write-back-cleanup",
		},
	}
}

// HousekeepingPurposes returns the closed list of housekeeping purposes.
func HousekeepingPurposes() []HousekeepingPurpose { return housekeepingPurposeList() }

// HousekeepingPurposeNamed returns the purpose with the given name, or false
// when the closed list has no such purpose.
func HousekeepingPurposeNamed(name string) (HousekeepingPurpose, bool) {
	for _, p := range housekeepingPurposeList() {
		if p.name == name {
			return p, true
		}
	}

	return HousekeepingPurpose{name: "", subject: "", installationRole: "", namespaceRole: ""}, false
}

// Housekeeping returns the identity of the principal of purpose.
func Housekeeping(purpose HousekeepingPurpose) identity.Principal {
	return identity.Principal{
		Subject:                purpose.subject,
		DisplayName:            purpose.subject,
		Admin:                  false,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Kind:                   identity.KindService,
		Credential:             identity.CredentialServer,
		JobID:                  "",
	}
}

// IsBuiltinHousekeeping reports whether the identity and scope of p match
// one installed housekeeping principal. A change to its display name or
// enabled state does not change its identity.
func IsBuiltinHousekeeping(p Principal) bool {
	if p.Kind != KindService || p.Source != SourceBuiltin || p.Namespace != "" || p.BreakGlass {
		return false
	}
	for _, purpose := range HousekeepingPurposes() {
		if p.ID == purpose.ID() && p.Subject == purpose.Subject() {
			return true
		}
	}
	return false
}

// IsHousekeepingSubject reports whether the subject starts with the
// reserved prefix in any case, including a purpose that does not exist.
func IsHousekeepingSubject(subject string) bool {
	const prefix = "housekeeping:"
	return len(subject) >= len(prefix) && strings.EqualFold(subject[:len(prefix)], prefix)
}

// ErrHousekeepingPrincipal reports a credential, a session, an access token
// or a trust rule for a housekeeping principal. Only the server acts as a
// housekeeping principal, in its own process: no credential resolves to one.
var ErrHousekeepingPrincipal = errors.New("a housekeeping principal has no credential")

// IsHousekeepingPrincipal reports whether the principal with the given ID,
// subject and source is a housekeeping principal or looks like one: the
// subject starts with the reserved prefix in any case, the ID starts with the
// ID prefix of a housekeeping principal in any case, or the source is
// builtin. It does not read the closed list of purposes, so that a
// changed or restored row is refused too. An empty id or source checks only
// the other values.
func IsHousekeepingPrincipal(id, subject string, source Source) bool {
	idHousekeeping := len(id) >= len(housekeepingIDPrefix) &&
		strings.EqualFold(id[:len(housekeepingIDPrefix)], housekeepingIDPrefix)

	return idHousekeeping || source == SourceBuiltin || IsHousekeepingSubject(subject)
}

// RefuseHousekeepingCredential returns an error that wraps
// ErrHousekeepingPrincipal when the principal with the given ID, subject and
// source is a housekeeping principal or looks like one
// (IsHousekeepingPrincipal), and nil for each other principal. It writes no
// audit entry: the caller writes it.
func RefuseHousekeepingCredential(id, subject string, source Source) error {
	if !IsHousekeepingPrincipal(id, subject, source) {
		return nil
	}

	return fmt.Errorf("%w: %q acts only in the process of the server", ErrHousekeepingPrincipal, subject)
}

// ErrHousekeepingMember reports a group membership of a housekeeping
// principal. A housekeeping principal holds only the grants of its purpose,
// and a membership gives it the grants of the group. An error with this
// sentinel wraps ErrReservedSubject too.
var ErrHousekeepingMember = errors.New("a housekeeping principal cannot be a member of a group")

// housekeepingIDPrefix is the start of the ID of each housekeeping principal.
const housekeepingIDPrefix = "prn-housekeeping-"

// RefuseHousekeepingMember returns an error that wraps ErrReservedSubject and
// ErrHousekeepingMember when the principal with the given ID and subject is
// a housekeeping principal or looks like one: the subject starts
// with the reserved prefix in any case, or the ID starts with the ID prefix
// of a housekeeping principal in any case. It refuses a name that is not on
// the closed list of purposes too, so that a changed or restored row cannot
// get a membership. It returns nil for each other principal. It writes no
// audit entry: the caller writes the denied entry.
func RefuseHousekeepingMember(id, subject string) error {
	idHousekeeping := len(id) >= len(housekeepingIDPrefix) &&
		strings.EqualFold(id[:len(housekeepingIDPrefix)], housekeepingIDPrefix)
	if !idHousekeeping && !IsHousekeepingSubject(subject) {
		return nil
	}

	return fmt.Errorf(
		"%w: %w: the principal %q is a housekeeping principal, which holds only the grants of its purpose",
		ErrReservedSubject, ErrHousekeepingMember, id,
	)
}
