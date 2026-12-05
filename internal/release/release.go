// Package release builds and checks the release archives of one version.
//
// Build cross-builds the server for four platform pairs, packs each binary
// with LICENSE, README.md and third_party_licenses/ into a reproducible
// archive, and writes SHA256SUMS. Verify reads a set of archives and refuses
// it with the first error that it finds. Run is the command line of both
// steps (cmd/release).
//
// The package uses the standard library only, so that the build and the
// check give the same result on Linux and on macOS, with no GNU tar, no
// GNU gzip and no sha256sum.
package release

import (
	"errors"
	"regexp"
	"strconv"
)

// ErrBadVersion is returned for a version that is not vMAJOR.MINOR.PATCH.
var ErrBadVersion = errors.New(
	"bad version; use v followed by three dot separated numbers, for example v0.1.0",
)

// versionPattern is the allowlist of a release version.
var versionPattern = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// maxVersionLength bounds the version. The longest version that a person
// can mean is far shorter.
const maxVersionLength = 64

// CheckVersion returns ErrBadVersion when version is not vMAJOR.MINOR.PATCH.
func CheckVersion(version string) error {
	if len(version) > maxVersionLength || !versionPattern.MatchString(version) {
		return ErrBadVersion
	}

	return nil
}

// Platform is one operating system and processor pair of the release.
type Platform struct {
	OS   string
	Arch string
}

// Platforms returns the four platform pairs of the release, in the order of
// the build.
func Platforms() []Platform {
	return []Platform{
		{OS: "linux", Arch: "amd64"},
		{OS: "linux", Arch: "arm64"},
		{OS: "darwin", Arch: "amd64"},
		{OS: "darwin", Arch: "arm64"},
	}
}

// ArchiveName returns the file name of the archive of one platform.
func ArchiveName(version string, p Platform) string {
	return "opendustpan_" + version + "_" + p.OS + "_" + p.Arch + ".tar.gz"
}

// ArchiveNames returns the file names of the four archives, in the order of
// Platforms.
func ArchiveNames(version string) []string {
	names := make([]string, 0, len(Platforms()))
	for _, p := range Platforms() {
		names = append(names, ArchiveName(version, p))
	}

	return names
}

// SumsName is the name of the checksum file of a set.
const SumsName = "SHA256SUMS"

// BinaryName is the name of the server binary in an archive.
const BinaryName = "opendustpan"

// The top-level entries of an archive.
const (
	licenseName    = "LICENSE"
	readmeName     = "README.md"
	thirdPartyName = "third_party_licenses"
)

// safeName reports whether a name holds only characters that a message can
// show as they are.
var safeName = regexp.MustCompile(`^[A-Za-z0-9._+@~=!/-]+$`)

// shown returns the name as a message shows it: as it is when it holds only
// safe characters, otherwise quoted, so that a name with a newline or a
// control character cannot add a line to a log.
func shown(name string) string {
	if safeName.MatchString(name) {
		return name
	}

	return strconv.QuoteToASCII(name)
}
