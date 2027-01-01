package stack

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
)

// TestLoggedKeyHoldsAKeyOnly proves that the text of a damaged row does not reach
// the log.
func TestLoggedKeyHoldsAKeyOnly(t *testing.T) {
	t.Parallel()

	const good = blob.Key("namespaces/ns-1/pulumi/stk-1/a.json.gz")

	for key, want := range map[blob.Key]string{
		good:                    good.String(),
		"":                      "(invalid)",
		"a\nlevel=ERROR forged": "(invalid)",
		"a/../../etc/passwd":    "(invalid)",
		"a\u202eb":              "(invalid)",
	} {
		if got := loggedKey(key); got != want {
			t.Errorf("loggedKey(%q) = %q, want %q", key, got, want)
		}
	}
}
