// Package sdksurface checks the public Go API from the module root.
package sdksurface

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
)

const (
	dir      = "internal/tools/sdksurface/"
	module   = "opendustpan.org/opendustpan/"
	entry    = "pkg/dustpan"
	protocol = "pkg/runner/protocol"
	// runnerOnly is the parent of the packages for the runner of OpenDustpan
	// only. The runner is a module of its own, so it needs them in pkg. The
	// snapshot lists them, so that each change shows in a diff. They are not
	// frozen: they can change in any release.
	runnerOnly = "pkg/runner/runneronly/"
)

var (
	errMissing  = errors.New("missing " + entry)
	errAPI      = errors.New("api.txt differs. Run go run ./cmd/sdksurface -write and review the diff")
	errBaseline = errors.New("baseline.txt differs. Fix new findings and remove obsolete lines")
)

// Options selects whether to write the API snapshot.
type Options struct{ Write bool }

// Run checks the SDK in root. Only an explicit update writes the snapshot.
// The baseline always requires a manual deletion.
func Run(ctx context.Context, root string, opts Options) error {
	packages, err := load(ctx, root)
	if err != nil {
		return err
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open module: %w", err)
	}
	checkErr := check(tree, inspect(packages), opts)
	if err = tree.Close(); err != nil {
		return errors.Join(checkErr, fmt.Errorf("close module: %w", err))
	}
	return checkErr
}

func check(tree *os.Root, result surface, opts Options) error {
	api, findings := result.api, result.findings
	if opts.Write {
		const mode = 0o600
		if err := tree.WriteFile(dir+"api.txt", api, mode); err != nil {
			return fmt.Errorf("write snapshot: %w", err)
		}
	}
	baseline, err := tree.ReadFile(dir + "baseline.txt")
	if err != nil {
		return fmt.Errorf("read baseline: %w", err)
	}
	if !bytes.Equal(baseline, findings) {
		return fmt.Errorf(
			"%w%s%s",
			errBaseline,
			report("new", findings, baseline),
			report("obsolete", baseline, findings),
		)
	}
	got, err := tree.ReadFile(dir + "api.txt")
	if err != nil {
		return fmt.Errorf("read snapshot: %w", err)
	}
	if !bytes.Equal(got, api) {
		return errAPI
	}
	return nil
}

func report(label string, a, b []byte) string {
	var out strings.Builder
	known := map[string]bool{}
	for line := range strings.Lines(string(b)) {
		known[line] = true
	}
	for line := range strings.Lines(string(a)) {
		if !known[line] {
			fmt.Fprintf(&out, "\n%s: %s", label, strings.TrimSpace(line))
		}
	}
	return out.String()
}

func load(ctx context.Context, root string) ([]*types.Package, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-export", "-deps", "-json=ImportPath,Export", "./pkg/...")
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list SDK packages: %w", err)
	}
	files := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p struct {
			ImportPath string `json:"importPath"`
			Export     string `json:"export"`
		}
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("read package list: %w", err)
		}
		files[p.ImportPath] = p.Export
	}
	imp := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(files[path])
	})
	var packages []*types.Package
	for path := range files {
		if !public(path) {
			continue
		}
		pkg, err := imp.Import(path)
		if err != nil {
			return nil, fmt.Errorf("import %s: %w", path, err)
		}
		packages = append(packages, pkg)
	}
	if files[module+entry] == "" {
		return nil, errMissing
	}
	return packages, nil
}

func public(path string) bool {
	return strings.HasPrefix(path, module+"pkg/") && !internal(path)
}

func internal(path string) bool { return strings.Contains(path+"/", "/internal/") }

func qualify(p *types.Package) string { return strings.TrimPrefix(p.Path(), module) }

func lines(values []string) []byte {
	slices.Sort(values)
	var buf bytes.Buffer
	for _, s := range slices.Compact(values) {
		buf.WriteString(s)
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}
