package backup

import (
	"errors"
	"slices"
)

// Access table names. A restore replaces these tables only when the caller
// holds server:restore-access. The constants give every list one source:
// AccessTables, Tables and the portable spec share them.
const (
	TablePrincipals      = "principals"
	TablePrincipalGroups = "principal_groups"
	TableGroupMembers    = "group_members"
	// TableGroupMappings holds the explicit mappings from the group values of
	// an identity provider to groups. A mapping decides who joins a group, so
	// a restore without server:restore-access keeps the current rows. Each row
	// names a group by a foreign key, so the table moves with the groups.
	TableGroupMappings = "group_mappings"
	// TableTempAdmins holds the temporary administrators. A row names a
	// principal by principal_id, with a foreign key to the principals table,
	// and gives it the authority of an administrator for a time, so the table
	// moves with the principals table:
	// a restore without server:restore-access keeps the current rows and never
	// brings in a row of the backup, and never lets a row of the backup end a
	// live administrator.
	TableTempAdmins        = "temp_admins"
	TableAccessTokens      = "access_tokens"
	TableRoles             = "roles"
	TableGrants            = "grants"
	TableSessions          = "sessions"
	TableSignInRequests    = "sign_in_requests"
	TableAccessTokenPolicy = "access_token_policy"
	TableSessionPolicy     = "session_policy"
	// TableOIDCProviders keeps the issuer of each sign-in provider ID. A
	// restore that changed it could let another issuer sign in as the
	// people of the provider.
	TableOIDCProviders = "oidc_providers"
	// TableSignInProviders and TableInstallationSecretKeys move together:
	// the client secret of a provider is sealed under an installation key.
	TableSignInProviders        = "sign_in_providers"
	TableInstallationSecretKeys = "installation_secret_keys"
	// TableAgentHMACKey holds the agent HMAC key of the installation. It is
	// sealed under an installation key, so the table moves with
	// TableInstallationSecretKeys: a restore that kept the keys and took the
	// row of the backup would hold a row that no key opens, and the next start
	// would stop.
	TableAgentHMACKey = "agent_hmac_key"
	// TableGitHostAppRegistrations holds the GitHub App of the installation.
	// Its private key and its event secret are sealed under an installation
	// key, so the table moves with TableInstallationSecretKeys: a restore that
	// kept the keys and took the registration of the backup would hold a
	// sealed key that no key opens.
	TableGitHostAppRegistrations = "git_host_app_registrations"
	// TableGitHostInstallations maps a GitHub App installation to the
	// namespace that may use it. Only the operator changes it. A restore
	// without server:restore-access keeps the current rows: a backup that
	// replaced them could give an installation to another namespace.
	TableGitHostInstallations = "git_host_installations"
	// TablePersonPreferences holds the preferences of each person. A row
	// names a principal by a foreign key, so the table moves with the
	// principals table: a restore that kept the principals and took the
	// preferences of the backup would leave rows with no person.
	TablePersonPreferences = "person_preferences"
	// TableForgeAccountLinks and TableForgeLinkRequests hold the links from
	// accounts of a Git host to principals and the one-time requests that make
	// them. A link gives the account the actions of its principal, so a restore
	// without server:restore-access keeps the current rows. Both tables name
	// principals by a foreign key, so they move with the principals table.
	TableForgeAccountLinks = "forge_account_links"
	TableForgeLinkRequests = "forge_link_requests"
	// TablePreviewExemptions holds protected preview policy exceptions.
	TablePreviewExemptions = "preview_exemptions"

	// TableFirstAdministrator holds the marker "first administrator made".
	// The marker is a fact about the grants, so it moves with them: a restore
	// that took the grants of a backup and kept a marker of this installation,
	// or the reverse, could leave a route that is open beside an administrator
	// or closed with no administrator. It names the principal and the grant by
	// stable ID with no foreign key, because it is history that stays when the
	// person or the grant ends. A restore without server:restore-access keeps
	// the current marker.
	TableFirstAdministrator = "first_administrator"
	// TableLocalUsers holds the user name and the password hash of each
	// local user. A row names a principal by a foreign key and is a
	// credential of that principal, so the table moves with the principals
	// table: a restore without server:restore-access never brings in a
	// password.
	TableLocalUsers = "local_users"
	// TableSessionGenerations holds the session generation of each
	// principal that a password write or a reset bumped. It moves with the
	// principals table: a restore that took older generations without the
	// principals could make a session that a bump ended work again.
	TableSessionGenerations = "principal_session_generations"
	// TablePasskeys holds the passkeys of each person: the credential ID,
	// the public key and the signature counter. A row names a principal by
	// a foreign key and is a credential of that principal, so the table
	// moves with the principals table: a restore without
	// server:restore-access never brings in a passkey.
	TablePasskeys = "passkeys"
	// TableTrustRules holds the workload trust rules of each namespace. A
	// rule names a principal by a foreign key and lets a workload act as
	// that principal, so the table moves with the principals table: a
	// restore without server:restore-access never brings in a rule that
	// gives a new way to act as a principal.
	TableTrustRules = "trust_rules"
	// TableTrustBundles holds the trust bundle of each namespace. A bundle
	// names the CAs that the server trusts for a workload, so the table moves
	// with the principals table: a restore without server:restore-access never
	// brings in a new CA.
	TableTrustBundles = "trust_bundles"
	// TableTrustBundleVersions holds the stored versions of each trust
	// bundle, with the PEM text. It moves with TableTrustBundles.
	TableTrustBundleVersions = "trust_bundle_versions"
	// TableServiceClassificationRules holds the rules that make accounts of a
	// sign-in provider service principals. A rule decides the kind of a
	// principal, so the table moves with the principals table: a restore without
	// server:restore-access never changes who counts as a person.
	TableServiceClassificationRules = "service_classification_rules"
	// TableExternalPrincipals holds the last username, the classification and
	// the owner of each account of a sign-in provider. A row names a principal by
	// a foreign key, so the table moves with the principals table.
	TableExternalPrincipals = "external_principals"
	// TableAgentRecord holds the record of each principal of the kind agent:
	// its fallback group, its creator and its time. A row names a principal
	// by a foreign key and says who answers for the agent, so the table moves
	// with the principals table: a restore without server:restore-access
	// never brings in a record that another person sponsors.
	TableAgentRecord = "agent_record"
	// TableAgentSponsor holds the sponsors of each agent record. A row names
	// the record and the person that answers for the agent by foreign keys,
	// so the table moves with TableAgentRecord.
	TableAgentSponsor = "agent_sponsor"
)

// AccessTables lists the tables that a restore replaces only when the
// caller holds server:restore-access. A restore by any other caller keeps
// the current rows of these tables and replaces the other tables.
var AccessTables = []string{ //nolint:gochecknoglobals // Shared frozen list, like Tables.
	TablePrincipals,
	TableTempAdmins,
	TablePrincipalGroups,
	TableGroupMembers,
	TableGroupMappings,
	TableAccessTokens,
	TableRoles,
	TableGrants,
	TableSessions,
	TableSignInRequests,
	TableAccessTokenPolicy,
	TableSessionPolicy,
	TableOIDCProviders,
	TableSignInProviders,
	TableInstallationSecretKeys,
	TableAgentHMACKey,
	TableGitHostAppRegistrations,
	TableGitHostInstallations,
	TablePersonPreferences,
	TableForgeAccountLinks,
	TableForgeLinkRequests,
	TableFirstAdministrator,
	TablePreviewExemptions,
	TableLocalUsers,
	TableSessionGenerations,
	TablePasskeys,
	TableTOTPFactors,
	TableTrustRules,
	TableTrustBundles,
	TableTrustBundleVersions,
	TableServiceClassificationRules,
	TableExternalPrincipals,
	TableAgentRecord,
	TableAgentSponsor,
}

// ErrRestoreAccessMismatch reports that the backup names access data that
// is not in the current access tables. A site administrator can restore
// the access tables.
//
//nolint:staticcheck // The restore route returns this exact sentence-case text for HTTP 409.
var ErrRestoreAccessMismatch = errors.New(
	"The backup names access data that is not in the current access tables. " +
		"A site administrator can restore the access tables.",
)

// IsAccessTable reports whether table is one of AccessTables.
func IsAccessTable(table string) bool {
	return slices.Contains(AccessTables, table)
}
