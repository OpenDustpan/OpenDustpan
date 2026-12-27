package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// TestRegistryFileNamespacesRefusesHostileSectionKeys sends a hostile section
// key straight to the check of the section keys, as if the manifest checks
// before it had passed. The manifest is not signed, so each key is untrusted.
func TestRegistryFileNamespacesRefusesHostileSectionKeys(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"", "a/b", "ns-a/../ns-b", "ns-a\nlevel=ERROR", "ns-a\r", "not-a-namespace", "ns-"} {
		t.Run(strings.NewReplacer("/", "_", "\n", "LF", "\r", "CR").Replace(key), func(t *testing.T) {
			t.Parallel()

			var manifest Manifest

			manifest.RegistryFiles = map[string]RegistryFileSection{
				key: {Version: RegistryFileSectionVersion, Files: nil},
			}

			if _, err := registryFileNamespaces(manifest); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("registryFileNamespaces(%q) = %v, want ErrCorrupt", key, err)
			}
		})
	}
}

// TestRegistryFileBlobKeyRefusesHostileNamespaceIDs sends a hostile namespace
// ID straight to the key builder, as if the callers had not checked it.
func TestRegistryFileBlobKeyRefusesHostileNamespaceIDs(t *testing.T) {
	t.Parallel()

	hash := strings.Repeat("a", 64)

	for _, id := range []string{"", "a/b", "ns-a/../ns-b", "ns-a\nx", "ns-a\r", "x"} {
		if _, err := RegistryFileBlobKey(id, hash); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("RegistryFileBlobKey(%q) = %v, want ErrCorrupt", id, err)
		}
	}
}

// TestRegistryFileCollectorRefusesHostileNamespaceIDs checks the collector.
func TestRegistryFileCollectorRefusesHostileNamespaceIDs(t *testing.T) {
	t.Parallel()

	for _, id := range []string{"", "a/b", "ns-a\nx"} {
		if _, err := NewRegistryFileCollector(id); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("NewRegistryFileCollector(%q) = %v, want ErrCorrupt", id, err)
		}
	}
}

// TestRegistryFileCollectorRefusesAboveTheLimits checks the limit at backup: a
// file above the limit and a negative size each stop the collector with an error
// that names the release and the version. The sum of the files has no limit.
func TestRegistryFileCollectorRefusesAboveTheLimits(t *testing.T) {
	t.Parallel()

	hashA := strings.Repeat("a", 64)

	newCollector := func(t *testing.T) *RegistryFileCollector {
		t.Helper()

		c, err := NewRegistryFileCollector("ns-abc")
		if err != nil {
			t.Fatalf("NewRegistryFileCollector = %v", err)
		}

		return c
	}

	t.Run("one file above the limit", func(t *testing.T) {
		t.Parallel()

		err := newCollector(t).AddRelease("aws", "1.0.0", []string{hashA}, []int64{MaxRegistryFileBytes + 1})
		if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), `"aws"`) {
			t.Fatalf("AddRelease = %v, want ErrCorrupt that names the release", err)
		}
	})

	t.Run("a negative size", func(t *testing.T) {
		t.Parallel()

		err := newCollector(t).AddRelease("aws", "1.0.0", []string{hashA}, []int64{-1})
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("AddRelease = %v, want ErrCorrupt", err)
		}
	})

	t.Run("a large namespace", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)

		for i := range 8 {
			err := c.AddRelease("aws", "1.0.0", []string{fileSHA([]byte{byte(i)})}, []int64{MaxRegistryFileBytes})
			if err != nil {
				t.Fatalf("AddRelease of file %d = %v, want nil", i, err)
			}
		}
	})
}

// fileSHA returns the SHA-256 of content in lowercase hex.
func fileSHA(content []byte) string {
	sum := sha256.Sum256(content)

	return hex.EncodeToString(sum[:])
}
