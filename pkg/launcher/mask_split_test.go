package launcher_test

import (
	"bytes"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

func TestStreamMaskerSplitSecretHostile(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"abcd", "synthetic-canary"} {
		for i := 1; i < len(value); i++ {
			checkSplitSecret(t, value, value[:i], value[i:])

			for j := i + 1; j < len(value); j++ {
				checkSplitSecret(t, value, value[:i], value[i:j], value[j:])
			}
		}
	}
}

func checkSplitSecret(t *testing.T, value string, parts ...string) {
	t.Helper()

	var out bytes.Buffer

	m := launcher.NewMasker(emitTo(&out))
	if err := m.Add([]byte(value)); err != nil {
		t.Fatalf("Add: %v", err)
	}

	sizes := make([]int, len(parts))
	for i, part := range parts {
		sizes[i] = len(part)
	}

	for i, part := range parts {
		if err := m.Mask([]byte(part)); err != nil {
			t.Fatalf("chunks %v, Mask %d: %v", sizes, i+1, err)
		}

		if i+1 < len(parts) && out.Len() != 0 {
			t.Fatalf("chunks %v: emitted %d bytes after chunk %d", sizes, out.Len(), i+1)
		}
	}

	if err := m.Close(); err != nil {
		t.Fatalf("chunks %v, Close: %v", sizes, err)
	}

	if out.String() != "[masked]" {
		t.Fatalf("chunks %v: want only [masked] after Close, got %d bytes", sizes, out.Len())
	}
}
