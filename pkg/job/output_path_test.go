package job_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestValidOutputPath is the table of the paths of an output: only a clean path
// inside the checkout is valid.
func TestValidOutputPath(t *testing.T) {
	t.Parallel()

	for path, want := range map[string]bool{
		"tfplan": true, "infra/net/tfplan": true, "..plan": true, ".plan": true,
		"": false, ".": false, "..": false, "../tfplan": false, "a/../../b": false, "a/../b": false,
		"/etc/passwd": false, "a//b": false, "a/": false, "./a": false, "a\x00b": false, `a\b`: false, "a\nb": false,
	} {
		if got := job.ValidOutputPath(path); got != want {
			t.Errorf("ValidOutputPath(%q) = %t, want %t", path, got, want)
		}
	}
}
