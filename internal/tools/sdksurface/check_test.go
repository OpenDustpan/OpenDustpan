package sdksurface_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/tools/sdksurface"
)

func TestSurface(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "internal", "tools", "sdksurface")
	const perm = 0o700
	if err := os.MkdirAll(dir, perm); err != nil {
		t.Fatal(err)
	}
	tree, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := tree.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	const baseline = "baseline.txt"
	const api = "api.txt"
	expected, err := os.ReadFile("testdata/expected.txt")
	if err != nil {
		t.Fatal(err)
	}
	write(t, tree, baseline, string(expected))
	if err = sdksurface.Run(t.Context(), root, sdksurface.Options{Write: true}); err != nil {
		t.Fatal(err)
	}
	got, err := tree.ReadFile(api)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"type pkg/port.Alias = internal/hidden.Value", "func (*pkg/port.Record).Method() pkg/port/internal/detail.Nested", "const pkg/port.Version untyped int = 2"} {
		if !strings.Contains(string(got), part) {
			t.Errorf("missing %q in %s", part, got)
		}
	}
	if strings.Contains(string(got), "private") {
		t.Errorf("private field in %s", got)
	}
	if err = sdksurface.Run(t.Context(), root, sdksurface.Options{Write: false}); err != nil {
		t.Fatal(err)
	}
	write(t, tree, api, "stale")
	checkFailure(t, root, "api.txt differs")
	write(t, tree, baseline, "obsolete\n")
	checkFailure(t, root, "new: pkg/port: Store.Write names internal/hidden.Value", "obsolete: obsolete")
}

func write(t *testing.T, tree *os.Root, file, content string) {
	t.Helper()
	const mode = 0o600
	if err := tree.WriteFile(file, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func checkFailure(t *testing.T, root string, want ...string) {
	t.Helper()
	err := sdksurface.Run(t.Context(), root, sdksurface.Options{Write: false})
	for _, part := range want {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("got %v, want %q", err, part)
		}
	}
}
