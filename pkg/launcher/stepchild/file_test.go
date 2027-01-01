package stepchild_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// TestStepChildFileNeedsAChannel checks that the child opens nothing when its
// standard output is not a channel.
func TestStepChildFileNeedsAChannel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if res := call(new(fake), nil, "", "create", dir, "tfplan"); res.code != 1 ||
		!strings.Contains(res.stderr, stepchild.ErrNoChannel.Error()) {
		t.Fatalf("result = %+v, want the channel refused", res)
	}

	if _, err := os.Lstat(filepath.Join(dir, "tfplan")); err == nil {
		t.Fatal("the child made a file with no channel")
	}
}
