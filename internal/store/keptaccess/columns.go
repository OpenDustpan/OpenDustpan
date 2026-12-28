// Package keptaccess holds the check of a restore that keeps the current
// access tables. The other tables come from the backup, so a kept row can name
// a namespace, a unit, a collection or a profile that is another one in the
// backup, or that the backup does not hold. The check compares each such
// reference by stable ID. It does not depend on the SQL dialect: an adapter
// gives it the reads of the live data and of the staged data.
//
// Columns lists every column of every kept table with how the check treats it.
// A test of each adapter reads the columns of the schema and fails when the
// list and the schema differ, so a new column needs a decision here.
package keptaccess

import "opendustpan.org/opendustpan/pkg/backup"

// Ref says what a column of a kept table refers to, and how the check treats
// it.
type Ref int

// The kinds of a column.
const (
	// NoRef is a column that refers to no entity. Why gives the reason.
	NoRef Ref = iota + 1
	// KeptRow is a reference to a row of a kept table. The restore keeps both
	// rows, so they still agree. Why names the table.
	KeptRow
	// NamespaceName holds the name of a namespace. The namespace with that
	// name must have the same ID in the live data and in the backup.
	NamespaceName
	// NamespaceID holds the ID of a namespace, which the backup must hold.
	NamespaceID
	// GrantObject holds the object of a grant. The check reads its namespace
	// as NamespaceName, and its unit, collection or profile by stable ID.
	GrantObject
	// PreviewTarget binds a unit to a stable namespace ID.
	PreviewTarget
)

// Column is one column of a kept table.
type Column struct {
	Table string
	Name  string
	Ref   Ref
	// Why gives the reason for NoRef and the referred table for KeptRow.
	Why string
}

// endedBy returns, for a table that keeps ended rows with a reference that the
// check reads, the column that is NULL while a row is current, or "". A revoked
// grant is history: it gives no access and needs no target. A deleted principal
// still counts: the swap keeps its row, and the foreign key of that row needs
// the namespace in the backup.
func endedBy(table string) string {
	if table == backup.TableGrants {
		return "revoked_at_ms"
	}

	return ""
}

// KeptTables returns every table whose live rows such a restore keeps as
// access data: the access tables and the recovery codes, which no backup
// carries.
func KeptTables() []string {
	return append(append([]string(nil), backup.AccessTables...), backup.TableMFARecoveryCodes)
}

// Columns returns every column of every table of KeptTables.
func Columns() []Column {
	var out []Column

	for _, group := range [][]Column{
		principalColumns(), groupColumns(), credentialColumns(), grantColumns(),
		signInColumns(), gitHostColumns(), trustColumns(), agentColumns(),
	} {
		out = append(out, group...)
	}

	return out
}

// The reasons that many columns share.
const (
	ownID    = "the ID of the row itself"
	ownData  = "a value of the row itself, not a reference"
	timeText = "a time"
	byText   = "the subject of a principal as text for people; no decision reads it"
	external = "a value of an external system"
)

// table returns the columns of one table.
func table(name string, groups ...[]Column) []Column {
	var out []Column

	for _, group := range groups {
		for _, c := range group {
			c.Table = name
			out = append(out, c)
		}
	}

	return out
}

// refs returns one column of the kind ref with the reason why for each name.
func refs(ref Ref, why string, names ...string) []Column {
	out := make([]Column, 0, len(names))
	for _, name := range names {
		out = append(out, Column{Table: "", Name: name, Ref: ref, Why: why})
	}

	return out
}

// none returns columns that refer to nothing, for the reason why.
func none(why string, names ...string) []Column {
	return refs(NoRef, why, names...)
}

// kept returns columns that name a row of the kept table to.
func kept(to string, names ...string) []Column {
	return refs(KeptRow, to, names...)
}

// joined returns the columns of all groups.
func joined(groups ...[]Column) []Column {
	var out []Column
	for _, group := range groups {
		out = append(out, group...)
	}

	return out
}

func principalColumns() []Column {
	return joined(
		table(
			backup.TablePrincipals,
			none(ownID, "id"),
			none(ownData, "subject", "name", "display_name", "kind", "source", "break_glass"),
			none(timeText, "created_at_ms", "updated_at_ms", "deleted_at_ms", "disabled_at_ms", "last_active_at_ms",
				"last_sign_in_at_ms"),
			refs(NamespaceID, "the namespace that owns the principal", "namespace_id"),
		),
		table(
			backup.TableTempAdmins,
			kept(backup.TablePrincipals, "principal_id", "subject"),
			none(timeText, "expires_at_ms", "created_at_ms", "ended_at_ms", "review_opened_at_ms"),
			none(byText, "created_by"),
			none(ownData, "reason"),
		),
		table(
			backup.TableSessionGenerations,
			kept(backup.TablePrincipals, "principal_id"),
			none(ownData, "generation"),
		),
		table(
			backup.TablePersonPreferences,
			kept(backup.TablePrincipals, "principal_id"),
			none("the display settings of a person, such as the theme and the time zone; no field names an entity",
				"document"),
			none(timeText, "updated_at_ms"),
		),
		table(
			backup.TableServiceClassificationRules,
			none(ownID, "id"),
			none("a pattern of the usernames of a sign-in provider, not a reference", "glob"),
			none(ownData, "existing_principals", "revision"),
			kept(backup.TablePrincipals, "owner_id"),
			none(byText, "created_by"),
			none(timeText, "created_at_ms", "updated_at_ms"),
		),
		table(
			backup.TableExternalPrincipals,
			kept(backup.TablePrincipals, "principal_id", "owner_id"),
			none(external, "username"),
			none("the rule that classified the principal, which can be deleted; no decision reads that rule",
				"classification_rule_id"),
			none(byText, "classified_by"),
			none(timeText, "classified_at_ms"),
		),
		table(
			backup.TablePreviewExemptions,
			none(ownID, "id"),
			refs(PreviewTarget, "the unit in its namespace", "namespace_id", "unit_id"),
			kept(backup.TablePrincipals, "principal_id", "creator_id"),
			none(timeText, "created_at_ms", "end_ms", "revoked_at_ms"),
			none(ownData, "rule_id", "revision", "class_id", "reason", "expiry"),
		),
		table(
			backup.TableFirstAdministrator,
			none("the fixed ID of the only row", "id"),
			kept(backup.TablePrincipals, "principal_id"),
			kept(backup.TableGrants, "grant_id"),
			kept(backup.TableSessions, "session_id"),
			none(byText, "created_by"),
			none(timeText, "made_at_ms"),
		),
	)
}

func groupColumns() []Column {
	return joined(
		table(
			backup.TablePrincipalGroups,
			none(ownID, "id"),
			none(ownData, "name", "name_key", "description", "source", "closed_to_identity_provider"),
			none("the subject that set the trust, as text for people; a decision reads only whether it is set",
				"trusted_by"),
			none(timeText, "created_at_ms", "updated_at_ms", "deleted_at_ms", "trusted_at_ms"),
		),
		table(
			backup.TableGroupMembers,
			kept(backup.TablePrincipalGroups, "group_id"),
			kept(backup.TablePrincipals, "principal_id"),
			kept(backup.TableSignInProviders, "source_id"),
			none(ownData, "source", "state", "pinned"),
			none(timeText, "added_at_ms", "removed_at_ms", "suspended_at_ms"),
		),
		table(
			backup.TableGroupMappings,
			kept(backup.TableSignInProviders, "source_id"),
			kept(backup.TablePrincipalGroups, "group_id"),
			none(external, "claim_value"),
			none(ownData, "source"),
			none(byText, "created_by"),
			none(timeText, "created_at_ms"),
		),
	)
}

func credentialColumns() []Column {
	return joined(
		table(
			backup.TableAccessTokens,
			none(ownID, "id"),
			kept(backup.TablePrincipals, "principal_id", "maker_id"),
			kept(backup.TableAccessTokens, "replaced_by"),
			none(ownData, "ip_allowlist", "name", "kind", "digest"),
			none(byText, "created_by"),
			none(timeText, "created_at_ms", "expires_at_ms", "last_used_at_ms", "revoked_at_ms", "disabled_at_ms"),
		),
		table(
			backup.TableAccessTokenPolicy,
			none("the fixed ID of the only row", "id"),
			none(ownData, "max_lifetime_ms", "inactivity_ms", "disable_tokens", "disable_accounts",
				"disable_break_glass", "exchange_lifetime_ms"),
			none(timeText, "updated_at_ms"),
		),
		table(
			backup.TableLocalUsers,
			none(ownID, "id"),
			kept(backup.TablePrincipals, "principal_id"),
			none(ownData, "user_name", "password_hash", "change_required", "demo"),
			none(byText, "created_by"),
			none(timeText, "password_set_at_ms", "created_at_ms"),
		),
		table(
			backup.TablePasskeys,
			none(ownID, "id"),
			kept(backup.TablePrincipals, "principal_id"),
			none(ownData, "name", "credential_id", "public_key", "transports", "aaguid", "sign_count",
				"backup_eligible"),
			none(timeText, "created_at_ms", "last_used_at_ms", "suspended_at_ms"),
		),
		table(
			backup.TableTOTPFactors,
			none(ownID, "id"),
			kept(backup.TablePrincipals, "person_id"),
			none(ownData, "sealed", "pending", "last_step", "failures", "disabled", "sign_in_failures"),
			none(timeText, "pending_until_ms", "locked_until_ms", "sign_in_locked_until_ms"),
		),
		table(
			backup.TableMFARecoveryCodes,
			kept(backup.TablePrincipals, "person_id"),
			none(ownData, "digest"),
		),
	)
}

func grantColumns() []Column {
	return joined(
		table(
			backup.TableRoles,
			none(ownID, "id"),
			none(ownData, "name", "name_key", "description"),
			none("names of actions, which the code defines", "actions"),
			none(timeText, "created_at_ms", "updated_at_ms", "deleted_at_ms"),
		),
		table(
			backup.TableGrants,
			none(ownID, "id"),
			refs(KeptRow, backup.TablePrincipals+" or "+backup.TablePrincipalGroups, "subject", "subject_id"),
			none("the kind of the holder: principal or group", "subject_kind"),
			refs(KeptRow, backup.TableRoles+", or a built-in role of the code", "role"),
			refs(GrantObject, "the object of the grant, by name and by what the grant matches", "object", "target"),
			none("the kind of the object, which the target holds too", "object_kind"),
			refs(NamespaceName, "the namespace of the object, empty for the installation", "namespace"),
			none("room for a condition: the server writes none and no decision reads one", "condition"),
			none(byText, "created_by", "revoked_by"),
			none(timeText, "created_at_ms", "revoked_at_ms", "expires_at_ms"),
		),
	)
}

func signInColumns() []Column {
	return joined(
		table(
			backup.TableSessions,
			none(ownID, "id"),
			kept(backup.TablePrincipals, "principal_id"),
			kept(backup.TableOIDCProviders, "provider"),
			none(ownData, "digest", "end_reason", "source_ip", "user_agent", "generation", "sign_in_reason"),
			none(timeText, "created_at_ms", "last_seen_at_ms", "auth_time_ms", "ended_at_ms"),
		),
		table(
			backup.TableSignInRequests,
			kept(backup.TableOIDCProviders, "provider"),
			none(ownData, "digest", "nonce", "verifier", "max_age_ms"),
			none("a path of the console that the browser opens after the sign-in; it gives no access", "return_path"),
			none(timeText, "created_at_ms", "expires_at_ms"),
		),
		table(
			backup.TableSessionPolicy,
			none("the fixed ID of the only row", "id"),
			none(ownData, "idle_ms", "max_length_ms", "token_freshness_ms"),
			none(timeText, "updated_at_ms"),
		),
		table(
			backup.TableOIDCProviders,
			none(ownID, "provider_id"),
			none(external, "issuer"),
			none(timeText, "created_at_ms"),
		),
		table(
			backup.TableSignInProviders,
			none(ownID, "provider_id"),
			none(external, "issuer", "client_id", "authorization_url", "token_url", "userinfo_url",
				"cas_server_url", "cas_subject_attribute", "header_issuer", "header_audience", "header_key_url",
				"header_signer_arn", "header_client_id"),
			none(
				ownData,
				"display_name",
				"client_secret",
				"scopes",
				"auto_create",
				"enabled",
				"version",
				"mode",
				"name_claim",
				"username_claim",
				"email_claim",
				"header_preset",
				"header_name",
				"header_trusted_proxies",
			),
			none(timeText, "created_at_ms", "updated_at_ms"),
		),
		table(
			backup.TableInstallationSecretKeys,
			none(ownID, "scope_id"),
			none("the key-encryption key of the server, which is outside the database", "wrapper_id"),
			none(ownData, "ciphertext"),
			none(timeText, "created_at_ms"),
		),
		// The value of ref is the scope of the installation key that seals the
		// row. The restore keeps the row of that key too.
		table(
			backup.TableAgentHMACKey,
			kept(backup.TableInstallationSecretKeys, "ref"),
			none(ownData, "ciphertext"),
		),
	)
}

func gitHostColumns() []Column {
	return joined(
		table(
			backup.TableGitHostAppRegistrations,
			none("the kind of the Git host, which is the key of the row", "kind"),
			none(external, "app_id", "base_url"),
			kept(backup.TableInstallationSecretKeys, "key_set_id", "event_secret_set_id", "old_event_secret_set_id"),
			none(ownData, "hook_id", "sealed_key", "sealed_event_secret", "old_sealed_event_secret", "address_digest",
				"version"),
			none(timeText, "key_created_at_ms", "event_secret_created_at_ms", "old_event_secret_ends_at_ms",
				"created_at_ms", "updated_at_ms"),
		),
		table(
			backup.TableGitHostInstallations,
			none(external, "installation_id"),
			refs(NamespaceID, "the namespace that may use the installation of the app", "namespace_id"),
			none(ownData, "version"),
			none(timeText, "created_at_ms", "updated_at_ms"),
		),
		table(
			backup.TableForgeAccountLinks,
			none(external, "kind", "host", "account_id", "login"),
			kept(backup.TablePrincipals, "principal_id"),
			none(timeText, "linked_at_ms"),
		),
		table(
			backup.TableForgeLinkRequests,
			none(ownData, "token_sha256"),
			kept(backup.TablePrincipals, "principal_id"),
			none(external, "proved_kind", "proved_host", "proved_account_id", "proved_login", "proved_delivery_id"),
			none(timeText, "created_at_ms", "expires_at_ms", "proved_at_ms", "used_at_ms"),
		),
	)
}

func trustColumns() []Column {
	return joined(
		table(
			backup.TableTrustRules,
			none(ownID, "id"),
			refs(NamespaceName, "the namespace whose administrators manage the rule", "namespace"),
			none(ownData, "name", "key_source", "static_keys", "revision"),
			none(external, "issuer", "audience", "spiffe_id_pattern"),
			none("claims of the token of an external issuer and their values", "conditions_json"),
			kept(backup.TablePrincipals, "principal_id"),
			kept(backup.TableTrustBundles, "bundle_id"),
			none(byText, "created_by"),
			none(timeText, "created_at_ms"),
		),
		table(
			backup.TableTrustBundles,
			none(ownID, "id"),
			refs(NamespaceName, "the namespace whose workloads the bundle checks", "namespace"),
			kept(backup.TableTrustBundleVersions, "active_version"),
			none(ownData, "revision"),
			none(timeText, "created_at_ms"),
		),
		table(
			backup.TableTrustBundleVersions,
			kept(backup.TableTrustBundles, "bundle_id"),
			none(ownData, "version", "pem"),
			none(timeText, "created_at_ms", "overlap_ends_at_ms"),
		),
	)
}

func agentColumns() []Column {
	return joined(
		table(
			backup.TableAgentRecord,
			kept(backup.TablePrincipals, "principal_id", "creator_id"),
			kept(backup.TablePrincipalGroups, "fallback_group_id"),
			none(timeText, "created_at_ms"),
		),
		table(
			backup.TableAgentSponsor,
			kept(backup.TableAgentRecord, "principal_id"),
			kept(backup.TablePrincipals, "sponsor_id", "added_by"),
			none(timeText, "added_at_ms"),
		),
	)
}
