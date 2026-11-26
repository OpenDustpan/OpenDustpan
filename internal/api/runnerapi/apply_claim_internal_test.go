package runnerapi

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// applyJob returns an apply job of one unit of tool.
func applyJob(t *testing.T, tool, name string) job.Job {
	t.Helper()

	unit, err := identity.UnitObject(tool, namespace.Name("acme"), name)
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	var j job.Job

	j.ID = "job-1"
	j.Spec.Unit = unit.WithUnitID("ws-1")

	return j
}

// TestApplyClaimFailsClosed proves the rule by tool of the apply claim guard,
// as if every other layer failed: an OpenTofu job on a server with no claim
// registry is denied, a tool with no rule is denied, and a Pulumi stack job
// needs no workspace claim.
func TestApplyClaimFailsClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, tool, unit string
		wantErr          bool
	}{
		{name: "opentofu with no registry", tool: "opentofu", unit: "network", wantErr: true},
		{name: "unknown tool", tool: "terraform", unit: "network", wantErr: true},
		{name: "pulumi stack", tool: "pulumi", unit: "web/prod", wantErr: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var h Handler

			j := applyJob(t, tc.tool, tc.unit)

			err := h.applyClaim(t.Context(), &j)
			if tc.wantErr && !errors.Is(err, workspace.ErrClaimRequired) {
				t.Fatalf("applyClaim = %v, want ErrClaimRequired", err)
			}

			if !tc.wantErr && err != nil {
				t.Fatalf("applyClaim = %v, want nil", err)
			}
		})
	}
}

// TestBlockJobWithNoBlockerLogs proves that a handler with no job blocker
// records the skip of the block in its log instead of a silent return.
func TestBlockJobWithNoBlockerLogs(t *testing.T) {
	t.Parallel()

	var (
		buf bytes.Buffer
		h   Handler
	)

	h.logger = slog.New(slog.NewTextHandler(&buf, nil))

	var (
		fence   namespace.Fence
		overlap workspace.OverlapError
	)

	overlap.Blocker, overlap.Address = "clm-a", "aws_instance.a"

	h.blockJob(t.Context(), "job-2", &overlap, fence)

	if out := buf.String(); !strings.Contains(out, "job-2") || !strings.Contains(out, "clm-a") {
		t.Fatalf("log = %q, want the job and the blocker", out)
	}
}
