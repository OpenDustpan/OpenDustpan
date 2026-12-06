// This test is internal: it sends hostile text straight to the unexported resolver.

package tofuplan

import (
	"strings"
	"testing"
)

// TestResolveReferenceRefusesHostileText sends hostile references straight to
// the resolver, as if Decode did not check the plan first.
func TestResolveReferenceRefusesHostileText(t *testing.T) {
	t.Parallel()

	for name, reference := range map[string]string{
		"an invalid byte":     "aws_instance.web\xff",
		"a hidden character":  "aws_instance.web\u202e",
		"a parent step":       "aws_instance..web",
		"an empty reference":  "",
		"a nul byte":          "aws_instance.web\x00",
		"a very long address": "aws_instance." + strings.Repeat("a", 5000),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if address, state := resolveReference(reference); state != referenceUnresolved {
				t.Fatalf("resolveReference(%q) = %q, want unresolved", reference, address)
			}
		})
	}
}
