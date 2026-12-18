package cli_test

import (
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestSizeLimitDefaultsShowTheEffectiveValue proves that the declared default
// of each size limit is the value that the server applies when the limit is
// unset, so the settings API and the reference never show 0 for it.
func TestSizeLimitDefaultsShowTheEffectiveValue(t *testing.T) {
	t.Parallel()

	for flag, want := range map[string]int64{
		"max-checkpoint-bytes":     stack.DefaultMaxCheckpointBytes,
		"max-secret-batch-bytes":   secret.DefaultMaxBatchBytes,
		"max-state-bytes":          workspace.DefaultMaxStateBytes,
		"max-body-bytes-in-flight": bodygate.DefaultMaxInFlight,
	} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()

			if got := cli.ByFlag(flag).Default; got != strconv.FormatInt(want, 10) {
				t.Fatalf("default of --%s = %q, want %d", flag, got, want)
			}
		})
	}
}
