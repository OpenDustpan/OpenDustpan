package codec_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/runner"
)

// poolRow returns the row of a valid pool with the pod check check.
func poolRow(check string) codec.RunnerPoolRow {
	return codec.RunnerPoolRow{
		ID: "rp-1", NamespaceID: "ns-1", NamespaceName: "acme", Name: "prod", Purpose: "jobs", LeaseMs: 0,
		Concurrency: 0, Isolation: "[]", GitMode: "none", GitHelper: "", PodCheck: check, CreatedAtMs: 1,
		UpdatedAtMs: 1,
	}
}

// TestPoolFromRowPodCheck proves that a row keeps its pod check, and that a
// row with an empty or unknown pod check, for example from another version,
// is refused and never reaches the API or a claim.
func TestPoolFromRowPodCheck(t *testing.T) {
	t.Parallel()

	for _, check := range []runner.PodCheck{runner.PodCheckDesigned, runner.PodCheckStrict} {
		p, err := codec.PoolFromRow(poolRow(string(check)))
		if err != nil || p.PodCheck != check {
			t.Fatalf("PoolFromRow(%q) = %q, %v", check, p.PodCheck, err)
		}
	}

	for _, check := range []string{"", "lenient", "Strict", "strict\n"} {
		if _, err := codec.PoolFromRow(poolRow(check)); err == nil {
			t.Errorf("PoolFromRow(%q) = nil, want an error", check)
		}
	}
}

// TestPoolToRowPodCheck proves that a pool with no pod check is stored with
// the effective value designed.
func TestPoolToRowPodCheck(t *testing.T) {
	t.Parallel()

	p := runner.Pool{
		ID: "rp-1", Namespace: "acme", Name: "prod", Purpose: runner.PurposeJobs, Lease: 0, Concurrency: 0,
		Isolation: nil, GitCredentials: runner.GitCredentials{Mode: "", Helper: ""}, PodCheck: "",
		CreatedAt: time.Time{}, UpdatedAt: time.Time{},
	}

	row, err := codec.PoolToRow(&p)
	if err != nil || row.PodCheck != string(runner.PodCheckDesigned) {
		t.Fatalf("PoolToRow = %q, %v, want %q", row.PodCheck, err, runner.PodCheckDesigned)
	}
}
