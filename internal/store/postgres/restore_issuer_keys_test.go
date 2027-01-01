package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// restoreIssuerFixture adds the issuer port to the fixture of the restore.
type restoreIssuerFixture struct{ *redactionStoreFixture }

// IssuerPorts implements storetest.IssuerSeeder.
func (f restoreIssuerFixture) IssuerPorts() storetest.IssuerPorts {
	return storetest.IssuerPorts{Store: f.Issuer()}
}

// TestRestoreIssuerKeysConformance proves that a restore brings no signing key
// back that ended after the backup.
func TestRestoreIssuerKeysConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL restore suite", envURL)
	}

	storetest.RunRestoreIssuerKeys(t, func(t *testing.T) storetest.RestoreIssuerStore {
		t.Helper()

		s := open(t, base)

		return restoreIssuerFixture{&redactionStoreFixture{Store: s, jobs: s.Jobs()}}
	})
}
