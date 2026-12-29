package backup_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/session"
)

// installationSealed maps each column that holds a value under an installation
// key to a scope of that key.
func installationSealed() map[string]string {
	return map[string]string{
		"agent_hmac_key.ciphertext":                          agent.HMACKeyID,
		"agent_secret_items.ciphertext":                      agent.SecretItemsScope,
		"git_host_app_registrations.old_sealed_event_secret": forge.EventSecretScope(forge.KindGitHub),
		"git_host_app_registrations.sealed_event_secret":     forge.EventSecretScope(forge.KindGitHub),
		"git_host_app_registrations.sealed_key":              forge.KeyScope(forge.KindGitHub),
		"notification_sink_secrets.ciphertext":               notify.SinkIDPrefix + "one",
		"sign_in_providers.client_secret":                    session.SecretScope("corp"),
	}
}

// The lists cover byte columns only. The test does not see a sealed value in a
// text column, so do not store one there.

// otherBytes lists the other byte columns: digests, public keys, documents,
// the keys themselves, and values that no installation key seals.
func otherBytes() []string {
	return []string{
		"agent_connection_current.document",
		"checkpoints.blob_md5",
		"checkpoints.digest",
		"checkpoints.lease_digest",
		"configuration_versions.body_mac",
		"configuration_versions.upload_digest",
		"file_sets.manifest", // Sealed with the data key of the unit.
		"file_sets.stored_md5",
		"installation_secret_keys.ciphertext", // The installation keys.
		"issuer_keys.public_key",
		"issuer_keys.sealed", // Under a key of the namespace.
		"item_keys.blob_md5",
		"job_log_chunks.stored_md5",
		"mfa_totp_factors.sealed", // Under a session key.
		"passkeys.aaguid",
		"passkeys.credential_id",
		"passkeys.public_key",
		"runner_pool_proxy_settings.credential", // Under the key of the namespace.
		"runners.key_public",
		"runners.previous_key_public",
		"secret_keys.ciphertext", // A key of a namespace.
		"state_versions.md5",
		"state_versions.outputs",
		"state_versions.received_md5",
		"state_versions.sensitive_marks",
		"state_versions.upload_digest",
		"update_events.payload",
		"update_journal.md5",
		"update_journal.sha256",
		"update_journal_sequences.sha256",
		"updates.lease_digest",
	}
}

// TestInstallationKeysMoveWithTheirValues proves that a restore takes each
// sealed value and its installation key from the same side. A new byte column
// fails the test until it is in one of the two lists.
func TestInstallationKeysMoveWithTheirValues(t *testing.T) {
	t.Parallel()

	sealed, other := installationSealed(), map[string]bool{}
	for _, column := range otherBytes() {
		other[column] = true
	}

	for _, table := range backup.PortableTables() {
		for _, column := range table.Columns {
			name := table.Table + "." + column.Name
			scope, isSealed := sealed[name]

			switch {
			case column.Kind != backup.KindBytes:
				continue
			case isSealed == other[name]:
				t.Errorf("column %s must be in one list: does an installation key seal it?", name)
			case isSealed && backup.IsAccessTable(table.Table) == backup.IsRestoredKeyScope(scope):
				t.Errorf("a restore takes %s and the installation key %q from different sides", name, scope)
			default:
			}

			delete(sealed, name)
			delete(other, name)
		}
	}

	for name := range sealed {
		t.Errorf("no byte column %s", name)
	}

	for name := range other {
		t.Errorf("no byte column %s", name)
	}

	if !backup.IsAccessTable(backup.TableInstallationSecretKeys) {
		t.Error("the installation keys are not an access table")
	}
}
