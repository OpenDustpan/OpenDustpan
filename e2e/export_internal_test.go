//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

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

// SpawnScriptsUntilListening runs spawnUntilListening with processes that run
// the shell scripts: the first attempt runs scripts[0], the next one
// scripts[1], and the last script runs again for each later attempt. It
// returns the number of attempts, the output of the process that it kept, and
// that process. The caller ends the process.
func SpawnScriptsUntilListening(
	ctx context.Context, tb testing.TB, scripts []string,
) (int, string, *exec.Cmd) {
	tb.Helper()

	attempts := 0

	cmd, out := spawnUntilListening(ctx, tb, func() (*exec.Cmd, *lockedBuffer, error) {
		script := scripts[min(attempts, len(scripts)-1)]
		attempts++

		var buf lockedBuffer

		// The script comes in the environment, so the command line is fixed.
		cmd := exec.CommandContext(ctx, "sh", "-c", `eval "$SPAWN_SCRIPT"`)
		cmd.Env = append(os.Environ(), "SPAWN_SCRIPT="+script)
		cmd.Stdout = &buf
		cmd.Stderr = &buf

		if err := cmd.Start(); err != nil {
			return nil, nil, fmt.Errorf("start script: %w", err)
		}

		return cmd, &buf, nil
	})

	return attempts, out.String(), cmd
}

// EndServerProcess ends cmd and waits for it, as the harness does for a server
// that it started.
func EndServerProcess(tb testing.TB, cmd *exec.Cmd) {
	tb.Helper()

	reapProcess(tb, cmd)
}
