package access

import (
	"context"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// IDs of the built-in roles. A built-in role ID is its name.
const (
	// RoleViewer reads namespaces, collections and units.
	RoleViewer = "viewer"
	// RoleAuditor reads like a viewer, and reads the audit log and the
	// access-review export of its object.
	RoleAuditor = "auditor"
	// RoleSecretViewer reads like a viewer, and reveals secret values
	// (ADR 41, decision 4).
	RoleSecretViewer = "secret-viewer"
	// RolePlanner reads like a viewer, starts a runner job that only plans,
	// and reads the masked plans and the job logs, where a Pulumi preview is.
	// It cannot apply, destroy, approve or read a secret value.
	RolePlanner = "planner"
	// RoleWriter reads, and runs updates and applies: it reads state with
	// plain secret values and writes it, sets the context of units, and
	// encrypts and decrypts secrets.
	RoleWriter = "writer"
	// RoleMaintainer writes, and makes, renames, deletes, restores, unlocks
	// and moves units, and manages collections. It cannot purge a deleted
	// unit: a purge cannot be undone, so only the admin role holds it. It also
	// manages runner pools and runners, and defines custom steps.
	RoleMaintainer = "maintainer"
	// RoleAdmin holds every data action on its object: it also manages
	// access, the override switches, forced and unlocked writes, the purge of
	// deleted units and the namespace. The creator of a namespace holds it on the namespace.
	RoleAdmin = "admin"
	// RoleNamespaceAdmin is the role that the creator of a namespace gets on
	// it.
	RoleNamespaceAdmin = RoleAdmin
	// RoleInstallationOperator holds the operator actions only: backups,
	// restores, maintenance, metrics and the installation audit log. It reads
	// no namespace data and manages no principal.
	RoleInstallationOperator = "installation-operator"
	// RoleAccountAdministrator holds the administration, data and
	// delegation actions: the tenant side of a hosted installation. It holds
	// no operator action, and no action of siteOnlyActions. On the installation, the delegation actions let it
	// make a token for a service principal whose reach fits inside its own
	// reach, and so act as that principal, with every grant that the
	// principal has now or gets later.
	RoleAccountAdministrator = "account-administrator"
	// RoleSiteAdministrator holds the actions of every family except the
	// housekeeping actions, which only the housekeeping roles hold. A
	// self-hosted installation can use it. Like RoleAccountAdministrator,
	// it can act as any service principal.
	RoleSiteAdministrator = "site-administrator"
	// RoleTokenManager makes, rotates and revokes the tokens of a service
	// principal. Granted on one service principal, it lets its holder act
	// as that principal, with every grant that the principal has now or
	// gets later.
	RoleTokenManager = "token-manager"

	// RoleHousekeepingAgentRevealSweep sweeps expired agent reveals on the
	// installation. It holds no action inside a namespace.
	RoleHousekeepingAgentRevealSweep = "housekeeping-agent-reveal-sweep"
	// RoleHousekeepingAgentRunReaper ends orphan agent runs in a namespace.
	RoleHousekeepingAgentRunReaper = "housekeeping-agent-run-reaper"
	// RoleHousekeepingArtifactSweep sweeps expired job artifacts.
	RoleHousekeepingArtifactSweep = "housekeeping-artifact-sweep"
	// RoleHousekeepingBlobSweep sweeps expired blobs.
	RoleHousekeepingBlobSweep = "housekeeping-blob-sweep"
	// RoleHousekeepingChangeOrderExpiry expires idle change orders.
	RoleHousekeepingChangeOrderExpiry = "housekeeping-changeorder-expiry"
	// RoleHousekeepingCheckpointSweep sweeps superseded checkpoints.
	RoleHousekeepingCheckpointSweep = "housekeeping-checkpoint-sweep"
	// RoleHousekeepingGrantExpiry ends the grants that are past their end time.
	RoleHousekeepingGrantExpiry = "housekeeping-grant-expiry"
	// RoleHousekeepingHistoryRetention redacts history by retention.
	RoleHousekeepingHistoryRetention = "housekeeping-history-retention"
	// RoleHousekeepingIssuerRotation rotates the issuer of a namespace.
	RoleHousekeepingIssuerRotation = "housekeeping-issuer-rotation"
	// RoleHousekeepingItemKeyCleanup deletes the item key blobs of a namespace
	// that no record names.
	RoleHousekeepingItemKeyCleanup = "housekeeping-item-key-cleanup"
	// RoleHousekeepingJobReconcile reconciles jobs that a person started.
	RoleHousekeepingJobReconcile = "housekeeping-job-reconcile"
	// RoleHousekeepingNameLockPrune prunes expired name locks.
	RoleHousekeepingNameLockPrune = "housekeeping-name-lock-prune"
	// RoleHousekeepingProfilePurge purges the deleted profiles of a
	// namespace whose recovery window ended.
	RoleHousekeepingProfilePurge = "housekeeping-profile-purge"
	// RoleHousekeepingRegistrySweep sweeps the registry files that no release
	// names.
	RoleHousekeepingRegistrySweep = "housekeeping-registry-sweep"
	// RoleHousekeepingSavedViewCleanup deletes expired saved views.
	RoleHousekeepingSavedViewCleanup = "housekeeping-saved-view-cleanup"
	// RoleHousekeepingSourceSweep deletes the old code of runner jobs.
	RoleHousekeepingSourceSweep = "housekeeping-source-sweep"
	// RoleHousekeepingTempAdminExpiry expires temporary administrators.
	RoleHousekeepingTempAdminExpiry = "housekeeping-temp-admin-expiry"
	// RoleHousekeepingTokenSweep sweeps expired and inactive tokens.
	RoleHousekeepingTokenSweep = "housekeeping-token-sweep"
	// RoleHousekeepingWriteBackCleanup closes the review request and deletes the
	// branch of a write-back job that ended without success.
	RoleHousekeepingWriteBackCleanup = "housekeeping-write-back-cleanup"
	// RoleFreezeBreaker holds the break-freeze action only. It is granted on
	// the installation, and lets its holder start a job through an active
	// freeze. It cannot create or end a freeze.
	RoleFreezeBreaker = "freeze-breaker"
	// RoleGateBreaker holds the namespace:break-gate-error action only. It
	// lets its holder ask for a break-glass pass for the gates in error of a
	// change in a namespace.
	RoleGateBreaker = "gate-breaker"
	// RoleInstallationGateBreaker holds the installation:break-gate-error
	// action only. It is granted on the installation. A pass for a final gate
	// of the installation in error needs it and RoleGateBreaker.
	RoleInstallationGateBreaker = "installation-gate-breaker"
	// RoleAgentToolsRead holds the read actions of the Dusty tool set. The
	// model connect request grants it on the installation, so Dusty reads
	// every namespace.
	RoleAgentToolsRead = "agent-tools-read"
	// RoleAgentTools holds the propose and operate actions of the Dusty
	// tool set. The model connect request grants it on each namespace that
	// the administrator lists.
	RoleAgentTools = "agent-tools"
)

// builtInDescriptions describes each built-in role, in catalog order.
//
//nolint:gochecknoglobals // A constant table of the built-in roles.
var builtInDescriptions = []struct {
	id          string
	description string
}{
	{RoleViewer, "Reads namespaces, collections and units, their state with secret values masked, and jobs."},
	{RoleAuditor, "Reads like a viewer, and reads the audit log and the access review."},
	{RoleSecretViewer, "Reads like a viewer, and reveals secret values."},
	{
		RolePlanner,
		"Reads like a viewer, starts jobs that only plan, and reads the masked plans and the job logs. Cannot apply or read secret values.",
	},
	{
		RoleWriter,
		"Holds the actions of planner, writes state, reads secret values, and sets the context of units.",
	},
	{
		RoleMaintainer,
		"Writes, and makes, renames, deletes, restores, unlocks and moves units, manages collections and runner pools, and defines custom steps.",
	},
	{
		RoleAdmin,
		"Holds every action inside its object, access management included, except the break-glass of a gate in error.",
	},
	{
		RoleInstallationOperator,
		"Operates the installation: backups, restores, maintenance, metrics and the installation audit log. Reads no namespace data.",
	},
	{
		RoleAccountAdministrator,
		"Manages principals, groups, roles, grants and namespaces, makes the tokens of each service principal whose reach fits inside its own reach, and holds every data action.",
	},
	{
		RoleSiteAdministrator,
		"Holds every action of the installation except the housekeeping actions, which only the housekeeping " +
			"roles hold, and the break-glass actions of a gate in error, which it can give and take away.",
	},
	{
		RoleTokenManager,
		"Makes, rotates and revokes the tokens of a service principal, and so acts as that principal.",
	},
	{
		RoleHousekeepingAgentRevealSweep,
		"Sweeps expired agent reveals.",
	},
	{
		RoleHousekeepingAgentRunReaper,
		"Ends orphan agent runs in a namespace.",
	},
	{
		RoleHousekeepingArtifactSweep,
		"Sweeps expired job artifacts.",
	},
	{
		RoleHousekeepingBlobSweep,
		"Sweeps expired blobs.",
	},
	{
		RoleHousekeepingChangeOrderExpiry,
		"Expires idle change orders.",
	},
	{
		RoleHousekeepingCheckpointSweep,
		"Sweeps superseded checkpoints.",
	},
	{
		RoleHousekeepingGrantExpiry,
		"Expires grants past their end time.",
	},
	{
		RoleHousekeepingHistoryRetention,
		"Redacts history by retention.",
	},
	{
		RoleHousekeepingIssuerRotation,
		"Rotates the issuer of a namespace.",
	},
	{
		RoleHousekeepingItemKeyCleanup,
		"Deletes the item key blobs of a namespace that no record names.",
	},
	{
		RoleHousekeepingJobReconcile,
		"Reconciles jobs that a person started.",
	},
	{
		RoleHousekeepingNameLockPrune,
		"Prunes expired name locks.",
	},
	{
		RoleHousekeepingProfilePurge,
		"Purges deleted profiles after their recovery window.",
	},
	{
		RoleHousekeepingRegistrySweep,
		"Sweeps registry files that no release names.",
	},
	{
		RoleHousekeepingSavedViewCleanup,
		"Deletes expired saved views.",
	},
	{
		RoleHousekeepingSourceSweep,
		"Deletes the old code of runner jobs.",
	},
	{
		RoleHousekeepingTempAdminExpiry,
		"Expires temporary administrators.",
	},
	{
		RoleHousekeepingTokenSweep,
		"Sweeps expired and inactive tokens.",
	},
	{
		RoleHousekeepingWriteBackCleanup,
		"Closes the review request and deletes the branch of a write-back job that ended without success.",
	},
	{
		RoleFreezeBreaker,
		"Starts jobs through an active freeze with a reason, on the installation. Holds no other action.",
	},
	{
		RoleGateBreaker,
		"Asks for a break-glass pass for a gate in error of a namespace. Holds no other action.",
	},
	{
		RoleInstallationGateBreaker,
		"With gate-breaker, asks for a break-glass pass that also covers a final gate of the installation in error. Holds no other action.",
	},
	{
		RoleAgentToolsRead,
		"Reads like a viewer, with no write action: the ceiling of what Dusty, the agent principal of the model connect request, reads.",
	},
	{
		RoleAgentTools,
		"Starts plan runs and reads jobs, their plans and logs: the ceiling of what Dusty, the agent principal of the model connect request, does.",
	},
}

// viewerActions are the actions of RoleViewer.
func viewerActions() []identity.Action {
	return []identity.Action{
		identity.ActionNamespaceRead,
		identity.ActionCollectionRead,
		identity.ActionUnitRead,
		identity.ActionUnitReadOutputs,
		identity.ActionProfileRead,
		identity.ActionNamespaceReadGates,
		identity.ActionNamespaceReadRunners,
		identity.ActionViewCreate,
		identity.ActionViewRead,
		identity.ActionViewDelete,
		identity.ActionJobRead,
	}
}

// plannerActions are the actions of RolePlanner: the actions of RoleViewer,
// the start of a job that only plans, and the read of the masked plans and of
// the logs.
func plannerActions() []identity.Action {
	return append(viewerActions(),
		identity.ActionUnitRunPlan,
		identity.ActionJobReadPlans,
		identity.ActionJobReadLogs,
	)
}

// writerActions are the actions of RoleWriter: the actions of RolePlanner and
// the write of state.
func writerActions() []identity.Action {
	return append(plannerActions(),
		identity.ActionUnitWrite,
		identity.ActionUnitEncrypt,
		identity.ActionUnitDecrypt,
		identity.ActionUnitReadSecrets,
		identity.ActionUnitSetContext,
	)
}

// maintainerActions are the actions of RoleMaintainer.
func maintainerActions() []identity.Action {
	return append(writerActions(),
		identity.ActionUnitManage,
		identity.ActionUnitMove,
		identity.ActionUnitRestore,
		identity.ActionUnitLock,
		identity.ActionCollectionCreate,
		identity.ActionCollectionUpdate,
		identity.ActionCollectionDelete,
		identity.ActionCollectionCreateUnit,
		identity.ActionCollectionSetContext,
		identity.ActionCollectionSetUnitDefaults,
		identity.ActionNamespaceReadGitHostConnections,
		identity.ActionNamespaceUseGitHostConnection,
		identity.ActionNamespaceReadPlacementRules,
		identity.ActionUnitDefineSteps,
		identity.ActionNamespaceManageRunners,
	)
}

// siteOnlyActions are the administration actions that, of the built-in
// roles, only RoleSiteAdministrator holds. The sign-in settings decide who
// can sign in to the whole installation, and a restore with the access
// tables replaces who has access, so the tenant side of a hosted
// installation holds neither of them. The grant of the break-glass of a gate
// in error can pass a final gate of the operator, so it does not hold that
// either.
func siteOnlyActions() []identity.Action {
	return []identity.Action{
		identity.ActionServerManageSignIn, identity.ActionServerRestoreAccess,
		identity.ActionInstallationGrantGateBreaker,
	}
}

// housekeepingOnlyActions are the actions that only the housekeeping roles
// hold. No other built-in role gets them from its family.
func housekeepingOnlyActions() []identity.Action {
	return []identity.Action{
		identity.ActionServerSweepArtifacts,
		identity.ActionServerSweepBlobs,
		identity.ActionServerSweepCheckpoints,
		identity.ActionServerSweepSource,
		identity.ActionServerSweepRegistry,
		identity.ActionServerPruneNameLocks,
		identity.ActionServerExpireTemporaryAdministrators,
		identity.ActionServerExpireGrants,
		identity.ActionServerSweepAgentReveals,
		identity.ActionJobReconcile,
		identity.ActionJobCleanUp,
		identity.ActionChangeOrderExpire,
		identity.ActionNamespaceManageAgentRuns,
		identity.ActionNamespaceCleanUpItemKeys,
		identity.ActionProfilePurge,
	}
}

// breakGateActions are the break-glass actions of a gate in error. Only
// RoleGateBreaker and RoleInstallationGateBreaker hold them, one each. No other
// built-in role gets them from its family, so an administrator does not hold
// the pass without a grant of its own.
func breakGateActions() []identity.Action {
	return []identity.Action{identity.ActionNamespaceBreakGateError, identity.ActionInstallationBreakGateError}
}

// familyActions returns the actions of the family f without the actions that
// only the housekeeping roles hold and without the break-glass actions of a
// gate in error.
func familyActions(f Family) []identity.Action {
	only := append(housekeepingOnlyActions(), breakGateActions()...)

	return slices.DeleteFunc(Actions(f), func(a identity.Action) bool {
		return slices.Contains(only, a)
	})
}

// accountAdministratorActions are the actions of RoleAccountAdministrator.
func accountAdministratorActions() []identity.Action {
	site := siteOnlyActions()
	out := slices.DeleteFunc(familyActions(FamilyAdministration), func(a identity.Action) bool {
		return slices.Contains(site, a)
	})
	out = append(out, familyActions(FamilyData)...)

	return append(out, familyActions(FamilyDelegation)...)
}

// familyRoleActions returns the actions of the built-in roles whose action
// set is exactly one action family, and reports whether id is such a role.
func familyRoleActions(id string) ([]identity.Action, bool) {
	switch id {
	case RoleAdmin:
		return familyActions(FamilyData), true
	case RoleTokenManager:
		return familyActions(FamilyDelegation), true
	}

	return nil, false
}

// breakerRoleActions returns the one action of a built-in role that breaks a
// block, and reports whether id is such a role.
func breakerRoleActions(id string) ([]identity.Action, bool) {
	switch id {
	case RoleFreezeBreaker:
		return []identity.Action{identity.ActionNamespaceBreakFreeze}, true
	case RoleGateBreaker:
		return []identity.Action{identity.ActionNamespaceBreakGateError}, true
	case RoleInstallationGateBreaker:
		return []identity.Action{identity.ActionInstallationBreakGateError}, true
	}

	return nil, false
}

// builtInActions returns the actions of the built-in role id.
func builtInActions(id string) []identity.Action {
	if actions, ok := familyRoleActions(id); ok {
		return actions
	}

	if actions, ok := breakerRoleActions(id); ok {
		return actions
	}

	switch id {
	case RoleViewer:
		return viewerActions()
	case RoleWriter:
		return writerActions()
	case RoleMaintainer:
		return maintainerActions()
	case RoleInstallationOperator:
		// The break-freeze action is an operator action that only RoleFreezeBreaker
		// and RoleSiteAdministrator hold, so this role leaves it out.
		return slices.DeleteFunc(familyActions(FamilyOperator), func(a identity.Action) bool {
			return a == identity.ActionNamespaceBreakFreeze
		})
	case RoleAccountAdministrator:
		return accountAdministratorActions()
	case RoleSiteAdministrator:
		out := append(familyActions(FamilyOperator), familyActions(FamilyAdministration)...)
		out = append(out, familyActions(FamilyData)...)

		return append(out, familyActions(FamilyDelegation)...)
	case RoleAgentToolsRead:
		return agentToolsReadActions()
	case RoleAgentTools:
		return agentToolsActions()
	}

	if actions := housekeepingActions(id); actions != nil {
		return actions
	}

	return readerActions(id)
}

// IsProtectedRole reports whether role holds a sensitive action, or a data
// action that gives access. A grant of such a role to a principal of the kind
// agent is refused: an agent holds its ceiling roles only, and they hold no
// such action. The rule that protects a group on the installation is wider:
// see protectsGroup.
func IsProtectedRole(role Role) bool {
	return slices.ContainsFunc(role.Actions, protectsRole)
}

// agentToolsReadActions are the actions of RoleAgentToolsRead: the read
// actions of a viewer, on the installation, so Dusty reads every namespace.
// It holds no write action: a viewer may also create and delete a saved
// view, and this role may not. Every action is in the data family and in the
// catalog.
func agentToolsReadActions() []identity.Action {
	return []identity.Action{
		identity.ActionNamespaceRead,
		identity.ActionCollectionRead,
		identity.ActionUnitRead,
		identity.ActionUnitReadOutputs,
		identity.ActionProfileRead,
		identity.ActionNamespaceReadGates,
		identity.ActionNamespaceReadRunners,
		identity.ActionViewRead,
	}
}

// agentToolsActions are the actions of RoleAgentTools: the plan and job-read
// actions on a namespace, so Dusty proposes a change and reads what its jobs
// did. Every action is in the data family, so a grant of the role works on a
// namespace, and in the catalog.
func agentToolsActions() []identity.Action {
	return []identity.Action{
		identity.ActionUnitRunPlan,
		identity.ActionJobRead,
		identity.ActionJobReadPlans,
		identity.ActionJobReadLogs,
	}
}

// housekeepingRole is the ID of a housekeeping role and its actions.
type housekeepingRole struct {
	id      string
	actions []identity.Action
}

// housekeepingRoleActions returns the role and the actions of each
// housekeeping role, in catalog order.
func housekeepingRoleActions() []housekeepingRole {
	return []housekeepingRole{
		{id: RoleHousekeepingAgentRevealSweep, actions: []identity.Action{identity.ActionServerSweepAgentReveals}},
		{id: RoleHousekeepingAgentRunReaper, actions: []identity.Action{identity.ActionNamespaceManageAgentRuns}},
		{id: RoleHousekeepingArtifactSweep, actions: []identity.Action{identity.ActionServerSweepArtifacts}},
		{id: RoleHousekeepingBlobSweep, actions: []identity.Action{identity.ActionServerSweepBlobs}},
		{id: RoleHousekeepingChangeOrderExpiry, actions: []identity.Action{identity.ActionChangeOrderExpire}},
		{id: RoleHousekeepingCheckpointSweep, actions: []identity.Action{identity.ActionServerSweepCheckpoints}},
		{id: RoleHousekeepingGrantExpiry, actions: []identity.Action{identity.ActionServerExpireGrants}},
		{id: RoleHousekeepingHistoryRetention, actions: []identity.Action{identity.ActionUnitRedact}},
		{id: RoleHousekeepingIssuerRotation, actions: []identity.Action{identity.ActionNamespaceManageIssuer}},
		{id: RoleHousekeepingItemKeyCleanup, actions: []identity.Action{identity.ActionNamespaceCleanUpItemKeys}},
		{id: RoleHousekeepingJobReconcile, actions: []identity.Action{identity.ActionJobReconcile}},
		{id: RoleHousekeepingNameLockPrune, actions: []identity.Action{identity.ActionServerPruneNameLocks}},
		{id: RoleHousekeepingProfilePurge, actions: []identity.Action{identity.ActionProfilePurge}},
		{id: RoleHousekeepingRegistrySweep, actions: []identity.Action{identity.ActionServerSweepRegistry}},
		{id: RoleHousekeepingSavedViewCleanup, actions: []identity.Action{identity.ActionViewDelete}},
		{id: RoleHousekeepingSourceSweep, actions: []identity.Action{identity.ActionServerSweepSource}},
		{
			id:      RoleHousekeepingTempAdminExpiry,
			actions: []identity.Action{identity.ActionServerExpireTemporaryAdministrators},
		},
		{id: RoleHousekeepingTokenSweep, actions: []identity.Action{identity.ActionServerManageTokenPolicy}},
		{id: RoleHousekeepingWriteBackCleanup, actions: []identity.Action{identity.ActionJobCleanUp}},
	}
}

// housekeepingActions returns the actions of the housekeeping role id, or nil
// when id names no housekeeping role.
func housekeepingActions(id string) []identity.Action {
	for _, r := range housekeepingRoleActions() {
		if r.id == id {
			return r.actions
		}
	}

	return nil
}

// readerActions returns the actions of a built-in role that reads like a
// viewer, and nil for another ID.
func readerActions(id string) []identity.Action {
	switch id {
	case RoleAuditor:
		return append(viewerActions(),
			identity.ActionNamespaceReadAudit,
			identity.ActionNamespaceReadAccess,
			identity.ActionCollectionReadAccess,
			identity.ActionUnitReadAccess,
		)
	case RoleSecretViewer:
		return append(viewerActions(), identity.ActionUnitReadSecrets)
	case RolePlanner:
		return plannerActions()
	default:
		return nil
	}
}

// BuiltInRoles returns the built-in roles in catalog order.
func BuiltInRoles() []Role {
	out := make([]Role, 0, len(builtInDescriptions))

	for _, d := range builtInDescriptions {
		r, _ := BuiltInRole(d.id)
		out = append(out, r)
	}

	return out
}

// BuiltInRole returns the built-in role with the ID id, and false when no
// built-in role has it.
func BuiltInRole(id string) (Role, bool) {
	for _, d := range builtInDescriptions {
		if d.id != id {
			continue
		}

		return Role{
			CreatedAt:   epoch(),
			UpdatedAt:   epoch(),
			ID:          d.id,
			Name:        d.id,
			Description: d.description,
			Actions:     normalizeActions(withFollowingActions(builtInActions(d.id))),
			BuiltIn:     true,
		}, true
	}

	return Role{}, false //nolint:exhaustruct_v5 // The zero role answers no role.
}

// withFollowingActions returns actions with the actions that follow the unit
// actions: changeorder:read and blueprint:read for a role with unit:read, and
// changeorder:author for a role with unit:run-plan. One rule for each role, so
// a new built-in role gets these actions from its unit actions.
func withFollowingActions(actions []identity.Action) []identity.Action {
	out := slices.Clone(actions)

	if slices.Contains(actions, identity.ActionUnitRead) {
		out = append(out, identity.ActionChangeOrderRead, identity.ActionBlueprintRead)
	}

	if slices.Contains(actions, identity.ActionUnitRunPlan) {
		out = append(out, identity.ActionChangeOrderAuthor)
	}

	return out
}

// epoch is the creation time of every built-in role: the Unix epoch, UTC.
func epoch() time.Time {
	return time.Unix(0, 0).UTC()
}

// rolesByID returns the roles that grants name, by ID: the built-in roles
// from code and the custom roles in one query of store. cached answers the
// roles read before, and keep keeps each role read now. A role that no
// longer exists is left out, so its grants give nothing.
func rolesByID(
	ctx context.Context,
	grants []Grant,
	cached func(string) (Role, bool),
	keep func(Role),
	store RoleStore,
) (map[string]Role, error) {
	out := make(map[string]Role, len(grants))

	var missing []string

	for i := range grants {
		id := grants[i].Role
		if _, done := out[id]; done {
			continue
		}

		if r, ok := BuiltInRole(id); ok {
			out[id] = r

			continue
		}

		if r, ok := cached(id); ok {
			out[id] = r

			continue
		}

		if !slices.Contains(missing, id) {
			missing = append(missing, id)
		}
	}

	if len(missing) == 0 {
		return out, nil
	}

	custom, err := store.GetRoles(ctx, missing)
	if err != nil {
		return nil, fmt.Errorf("read roles: %w", err)
	}

	for i := range custom {
		out[custom[i].ID] = custom[i]
		keep(custom[i])
	}

	return out, nil
}
