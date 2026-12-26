//go:build e2e

package e2e

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e/githubfake"
)

// NewWriteBackHost starts a fake whose installation can commit and open pull
// requests. Its environment also runs a worker, which delivers the edits. The fake
// keeps the real time, as the worker does.
func NewWriteBackHost(tb testing.TB) *GitHostFake {
	tb.Helper()

	var cfg githubfake.Config

	cfg.Now = time.Now
	cfg.Permissions = map[string]string{"metadata": "read"}

	for _, name := range []string{"contents", "pull_requests", "issues"} {
		cfg.Permissions[name] = "write"
	}

	var host GitHostFake

	host.fake, host.worker = githubfake.New(tb, cfg), true

	return &host
}
