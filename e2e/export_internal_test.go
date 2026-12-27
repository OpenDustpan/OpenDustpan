//go:build e2e

package e2e

import (
	"context"
	"io"
	"maps"
	"path/filepath"
	"time"
)

// SetPause replaces the wait of f between two tries of a download.
func SetPause(f *Fetcher, pause func(context.Context, time.Duration) error) {
	f.pause = pause
}

// WaitForRetry waits as a Fetcher does between two tries of a download.
func WaitForRetry(ctx context.Context, d time.Duration) error {
	var f Fetcher

	return f.waitForRetry(ctx, d)
}

// SetMirrorFetcher makes m download with f.
func SetMirrorFetcher(m *ProviderMirror, f *Fetcher) {
	m.fetcher = f
}

// InstallFetcher returns the Fetcher that installed the CLI of i.
func InstallFetcher(i Install) *Fetcher {
	return i.fetcher
}

// FetchMayRetry downloads url to dst, and reports the error and whether the
// Fetcher tries again after it.
func FetchMayRetry(ctx context.Context, f *Fetcher, url string, dst io.Writer) (bool, error) {
	_, again, err := f.fetchTo(ctx, url, dst)

	return again.allowed, err
}

// RetryAfter returns the wait that value of a Retry-After header asks for.
func RetryAfter(value string, now time.Time) time.Duration {
	return askedWait(value, now)
}

// SetBeforeLock sets the function that Install runs after it finds no record
// of a check and before it takes the lock of the entry.
func SetBeforeLock(f *Fetcher, fn func()) {
	f.beforeLock = fn
}

// CacheChecks returns the number of checks of cache entries that f did.
func CacheChecks(f *Fetcher) int64 {
	return f.checks.Load()
}

// SetPinnedSum replaces the pinned checksum of archive in tool, so a test
// can serve a fake archive under the real archive name.
func SetPinnedSum(tool *Tool, archive, sum string) {
	tool.pinned[archive] = sum
}

// CheckToolCache checks the cache entry of the archive of tool version in
// cacheDir against wantSum, and returns the error of the check. Install does
// not return that error: it removes the entry and downloads the archive
// again. A test uses this to assert, by error, the refusal of a hostile
// cache entry.
func CheckToolCache(cacheDir string, tool Tool, version, archive, wantSum string) error {
	return checkCache(
		cacheDir,
		archive,
		filepath.FromSlash(tool.ArchiveBinaryName(version)),
		filepath.FromSlash(tool.binary),
		wantSum,
	)
}

// RemapCacheMember runs the member remap of the cache check for wantMember
// and wantBinary on an empty archive map, so a test can prove that the remap
// refuses a member name with the remap alone, as if every other layer had
// let the name through. An empty map holds no member, so a plain name fails
// the lookup and a name with a path part fails the name check.
func RemapCacheMember(wantMember, wantBinary string) error {
	return remapMember(map[string]archiveEntry{}, wantMember, wantBinary)
}

// PinnedSums returns a copy of the pinned checksums of tool, keyed by archive
// name, so a test can check each pinned platform and the pinned version
// without changing the map.
func PinnedSums(tool Tool) map[string]string {
	return maps.Clone(tool.pinned)
}

// ArchiveNameFor returns the archive name of tool version for goos and arch,
// so a test can check the pinned sum of each platform that CI may run on, not
// only the platform of the test host.
func ArchiveNameFor(tool Tool, version, goos, arch string) string {
	return tool.archive(version, goos, arch)
}

// ExpandVersions returns the versions that value of the version variable of
// tool selects, as Tool.Versions does for the environment, without a read of
// the environment. An empty value selects the defaults.
func ExpandVersions(tool Tool, value string) []string {
	return tool.expandVersions(value)
}

// VersionsEnv returns the name of the environment variable that selects the
// versions of tool.
func VersionsEnv(tool Tool) string {
	return tool.versionsEnv
}
