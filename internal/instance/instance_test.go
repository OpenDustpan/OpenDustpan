package instance_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/instance"
)

// idPattern is the form of an instance ID: the prefix and 20 lowercase
// base32 characters.
var idPattern = regexp.MustCompile(`^ins-[a-z2-7]{20}$`)

func TestNewIDFormAndUniqueness(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}

	for range 100 {
		id := instance.NewID()

		if !idPattern.MatchString(id) {
			t.Fatalf("NewID = %q, want the form %s", id, idPattern)
		}

		if seen[id] {
			t.Fatalf("NewID answered %q two times", id)
		}

		seen[id] = true
	}
}

// TestCheckNameHostile sends each hostile name straight to CheckName, as if
// the flag check and the store check both failed.
func TestCheckNameHostile(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", instance.MaxNameLength+1)

	for _, name := range []string{
		"", long, "Pod-1", "pod 1", "pod_1", "pod/1", "pod\n1", "pod\r1", "pod\x001", "-pod", "pod-", ".pod", "pod.",
		"ins-abc", "ins-aaaaaaaaaaaaaaaaaaaa", "pöd", "pod+1", "../pod", "pod%2f1",
	} {
		if err := instance.CheckName(name); !errors.Is(err, instance.ErrInvalidName) {
			t.Errorf("CheckName(%q) = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestCheckNameAllowed(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"a", "0", "opendustpan-7d9f8c6b5-x2x4z", "server.1", "insx", strings.Repeat("a", instance.MaxNameLength),
	} {
		if err := instance.CheckName(name); err != nil {
			t.Errorf("CheckName(%q) = %v, want nil", name, err)
		}
	}
}
