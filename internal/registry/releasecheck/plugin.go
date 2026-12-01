package releasecheck

import (
	"fmt"
	"regexp"
	"strings"

	"opendustpan.org/opendustpan/pkg/registry"
)

// platformTailRE splits the part of a plugin archive name after the prefix
// "pulumi-resource-<name>-v<version>-": "<os>-<arch>.tar.gz". The pattern is
// anchored, so the parts are exact and nothing follows the extension.
var platformTailRE = regexp.MustCompile(`^([a-z0-9]+)-([a-z0-9]+)\.tar\.gz$`)

// CheckPlugin checks set against the parsed checksums for the plugin release of
// version at addr, as Check does for a provider, and returns the release fields
// that the set decides: the file names, the hashes and the archives. The caller
// fills the publisher, the time and the fingerprint of the key. A plugin has no
// protocol versions, and its archives have no H1 digest.
//
// The order of the checks is: the address, the version, the names of the
// checksums file and the signature file, the lines against the files of the
// upload, the hash of every archive, and the name of every archive against the
// address, the version and the platform.
func CheckPlugin(addr registry.Address, version string, set Set, sums map[string]string) (registry.Release, error) {
	var none registry.Release

	// Defense in depth: the service checks the address of the request too. This
	// check stays so that a set of a provider or of a module never becomes a
	// plugin release. It does not rely on the service or on the store.
	if err := addr.Validate(); err != nil || addr.Kind != registry.KindPlugin {
		return none, fmt.Errorf("%w: the address is not a plugin", ErrRefused)
	}

	if err := registry.ValidateVersion(version); err != nil {
		return none, fmt.Errorf("%w: %w", ErrRefused, err)
	}

	if want := registry.PluginSumsName(addr.Name, version); set.Sums.Name != want {
		return none, refuse(set.Sums.Name, "the checksums file must be named %s", want)
	}

	if want := registry.PluginSignatureName(addr.Name, version); set.Signature.Name != want {
		return none, refuse(set.Signature.Name, "the signature file must be named %s", want)
	}

	if err := checkLines(set, sums); err != nil {
		return none, err
	}

	var rel registry.Release

	rel.Address, rel.Version = addr, version
	rel.SumsFile, rel.SumsSHA256 = set.Sums.Name, set.Sums.SHA256
	rel.SignatureFile, rel.SignatureSHA256 = set.Signature.Name, set.Signature.SHA256

	for _, a := range set.Archives {
		platform, err := checkPluginArchive(addr, version, a, sums)
		if err != nil {
			return none, err
		}

		rel.Archives = append(rel.Archives, registry.Archive{
			Platform: platform, FileName: a.Name, SHA256: a.SHA256, Size: a.Size, H1: "",
		})
	}

	return rel, nil
}

// checkPluginArchive checks the hash of one plugin archive and its name, and
// returns its platform. The expected prefix comes from the address and the
// version, and the rest of the name must be "<os>-<arch>.tar.gz".
func checkPluginArchive(addr registry.Address, version string, a File, sums map[string]string) (string, error) {
	// Defense in depth: checkLines refuses an archive with no line in the
	// checksums file. This check stays so that an archive with an empty SHA-256
	// and no line cannot pass if checkLines changes. It does not rely on
	// checkLines.
	if want, ok := sums[a.Name]; !ok || want != a.SHA256 {
		return "", refuse(a.Name, "the SHA-256 of the file is not the SHA-256 in the checksums file")
	}

	form := "pulumi-resource-" + addr.Name + "-v" + version + "-<os>-<arch>.tar.gz"
	prefix := "pulumi-resource-" + addr.Name + "-v" + version + "-"

	tail, ok := strings.CutPrefix(a.Name, prefix)
	if !ok {
		return "", refuse(a.Name, "the name must be %s", form)
	}

	m := platformTailRE.FindStringSubmatch(tail)
	if m == nil {
		return "", refuse(a.Name, "the name must be %s", form)
	}

	return m[1] + "_" + m[2], nil
}
