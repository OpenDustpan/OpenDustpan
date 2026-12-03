package releasecheck

import "opendustpan.org/opendustpan/pkg/registry"

// CheckPluginArchiveForTest runs checkPluginArchive, for the external test that
// proves its hash check alone. CheckPlugin runs checkLines first, which refuses
// an archive with no line in the checksums file, so CheckPlugin never reaches
// the hash check with such an archive.
func CheckPluginArchiveForTest(addr registry.Address, version string, a File, sums map[string]string) (string, error) {
	return checkPluginArchive(addr, version, a, sums)
}
