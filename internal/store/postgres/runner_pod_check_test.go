package postgres_test

import (
	"os"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestRunnerPoolPodCheckColumn proves that the column of the pod check takes
// only designed and strict, so a row with another value never reaches a read.
func TestRunnerPoolPodCheckColumn(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL store tests", envURL)
	}

	s := open(t, base)
	domain := &runnerDomain{t: t, s: s, counter: atomic.Int64{}}

	if _, err := domain.CreateNamespace(t.Context(), "acme"); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	const plant = `INSERT INTO runner_pools
(id, namespace_id, name, purpose, lease_ms, concurrency, isolation, git_mode, git_helper, pod_check,
 created_at_ms, updated_at_ms)
SELECT 'rp-' || $1, id, $2, 'jobs', 0, 0, '[]', 'none', '', $3, 1, 1 FROM namespaces WHERE name = 'acme'`

	for _, check := range []string{"", "lenient", "Strict", "strict "} {
		if err := s.ExecForTest(t.Context(), plant, "bad", "bad", check); err == nil {
			t.Fatalf("insert of the pod check %q = nil, want a refusal of the column check", check)
		}
	}

	if err := s.ExecForTest(t.Context(), plant, "strict", "strict", "strict"); err != nil {
		t.Fatalf("insert of the pod check strict: %v", err)
	}

	p, err := s.Runners().Pool(t.Context(), "rp-strict")
	if err != nil || p.PodCheck != runner.PodCheckStrict {
		t.Fatalf("Pool = %q, %v, want %q", p.PodCheck, err, runner.PodCheckStrict)
	}
}
