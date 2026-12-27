package backup

import "strings"

// The installation keys that seal values outside AccessTables. A restore takes
// these rows of TableInstallationSecretKeys from the backup, together with the
// values that they seal, also when it keeps the access tables. Each other row
// stays with the access tables. A key on the wrong side opens nothing after
// the restore.
const (
	// RestoredKeyScope is the scope of the key of the secret items of the model
	// connection, in agent_secret_items.
	RestoredKeyScope = "agent-secret-items"
	// RestoredKeyScopePrefix starts the scope of the key of each notification
	// sink of the installation, in notification_sink_secrets. The scope is the
	// ID of the sink.
	RestoredKeyScopePrefix = "snk-"
)

// IsRestoredKeyScope reports whether a restore that keeps the access tables
// takes the installation key of scope from the backup.
func IsRestoredKeyScope(scope string) bool {
	return scope == RestoredKeyScope || strings.HasPrefix(scope, RestoredKeyScopePrefix)
}
