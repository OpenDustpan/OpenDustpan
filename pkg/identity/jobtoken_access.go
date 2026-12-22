package identity

import (
	"fmt"
	"slices"
)

// JobTokenNeverActions returns the actions that change who can do what: roles,
// grants, principals, groups, tokens, trust rules, sign-in, runners, gates,
// overrides, sharing and the settings of an installation or a namespace. No
// phase of a job gives one of them to a job token.
//
// Defense in depth: the rule of job tokens refuses each action that its own
// lists do not hold, and this list does not rely on those lists. So a wrong
// entry there, or a server without the rule, gives a job no access change.
func JobTokenNeverActions() []Action {
	return []Action{
		ActionServerManageAccess, ActionNamespaceManageAccess, ActionCollectionManageAccess, ActionUnitManageAccess,
		ActionServerManageRoles, ActionServerManageGroups,
		ActionServerManagePrincipals, ActionNamespaceManagePrincipals,
		ActionPrincipalManageTokens, ActionNamespaceManagePrincipalTokens, ActionTokenManageOwn,
		ActionServerManageTokens, ActionServerManageServiceTokens, ActionServerManageTokenPolicy,
		ActionNamespaceManageTrustRules, ActionNamespaceManageIssuer, ActionServerManageSignIn,
		ActionServerRestoreAccess, ActionServerRestore, ActionServerCreateNamespace, ActionServerLinkNamespaces,
		ActionServerOfferFirstAdministrator, ActionCallerRedeemFirstAdministrator,
		ActionCallerManageSignIn, ActionCallerManageGitHostLinks,
		ActionNamespaceManageIPAllowlist, ActionNamespaceManageRunners, ActionRunnerJoin,
		ActionInstallationManageGates, ActionNamespaceManageGates, ActionJobApprove,
		ActionNamespaceManageProxyRules, ActionUnitManageProxyRules, ActionUnitManageSharing,
		ActionNamespaceSetOverrides, ActionUnitSetOverrides, ActionNamespaceBreakFreeze,
		ActionServerManageSettings, ActionNamespaceManageSettings, ActionNamespaceAdmin,
		ActionServerManageAgent, ActionNamespaceManageAgent, ActionServerAcceptAgentSecretAccess,
		ActionServerManageGitHost, ActionNamespaceManageGitHostConnections, ActionRegistryManageKeys,
		ActionServerManageAudit, ActionServerDisableAuditChain, ActionServerSetAuditChain,
	}
}

// RefuseJobAction returns an error that wraps ErrJobTokenPhase when p has a mark
// of a job token, and action is one of JobTokenNeverActions or is on the list of
// no phase. So a delete, a create, a move or a new action is refused here too. It
// returns nil for each other principal and action: it gives no permission, and it
// does not know the phase or the unit of the job.
//
// Defense in depth: a wrong entry in the list of a phase does not pass
// JobTokenNeverActions, and an action that is missing there does not pass the list.
func RefuseJobAction(p *Principal, action Action, obj Object) error {
	if !p.ClaimsJob() || jobMayAsk(action, JobTokenApplyActions(), JobTokenNeverActions()) {
		return nil
	}

	return fmt.Errorf("%w: %w", ErrJobTokenPhase, &DeniedError{Subject: p.Subject, Action: action, Object: obj})
}

// jobMayAsk reports whether action is on the list of a phase and not on the never
// list. The never list wins.
func jobMayAsk(action Action, phase, never []Action) bool {
	return slices.Contains(phase, action) && !slices.Contains(never, action)
}

// RefuseJobChange returns an error that wraps ErrJobTokenPhase when a job makes
// an access change: jobID, the job of the audit entry, is not empty, or a caller
// has a mark of a job token. The services of grants, roles, principals, groups,
// tokens and trust rules ask it first.
//
// Defense in depth: the rule of job tokens and the recorder of the API refuse
// the action too. This check relies on neither, so a route that forgets its
// authorization still gives a job no access change.
func RefuseJobChange(jobID string, callers ...*Principal) error {
	if jobID == "" && !slices.ContainsFunc(callers, func(p *Principal) bool { return p.ClaimsJob() }) {
		return nil
	}

	return fmt.Errorf("%w: a job changes no access", ErrJobTokenPhase)
}
