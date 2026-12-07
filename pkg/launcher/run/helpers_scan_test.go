package run_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
)

// processStarters lists the files that may start a process: the command of a
// step, and the step child of a step user (identity_child.go). The file that
// starts the sweep helper is added by the change that adds the helper. The
// launcher starts no other process of its own, because the kill(-1) of a sweep
// in mode pid1 would end it.
func processStarters() []string {
	return []string{
		"pkg/launcher/run/command.go", "pkg/launcher/run/step.go", "pkg/launcher/run/identity_child.go",
	}
}

// startsProcess reports whether the file src calls exec.Command,
// exec.CommandContext, os.StartProcess or syscall.ForkExec, or makes an
// exec.Cmd with a composite literal. A type name or a comment is no start.
func startsProcess(t *testing.T, name, src string) bool {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}

	found := false

	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && isProcessCall(sel) {
				found = true
			}
		case *ast.CompositeLit:
			if sel, ok := x.Type.(*ast.SelectorExpr); ok && selectorIs(sel, "exec", "Cmd") {
				found = true
			}
		default:
		}

		return !found
	})

	return found
}

func isProcessCall(sel *ast.SelectorExpr) bool {
	return selectorIs(sel, "exec", "Command") || selectorIs(sel, "exec", "CommandContext") ||
		selectorIs(sel, "os", "StartProcess") || selectorIs(sel, "syscall", "ForkExec")
}

func selectorIs(sel *ast.SelectorExpr, pkg, name string) bool {
	id, ok := sel.X.(*ast.Ident)

	return ok && id.Name == pkg && sel.Sel.Name == name
}

// TestStartsProcessFindsEachForm checks the scan on fixtures, so that a green
// scan of the tree means something.
//
// Removal test: remove a case of isProcessCall, and its row fails.
func TestStartsProcessFindsEachForm(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		src  string
		want bool
	}{
		{"exec.Command", `package p; import "os/exec"; func f() { _ = exec.Command("x") }`, true},
		{"exec.CommandContext", `package p; import "os/exec"; func f() { _ = exec.CommandContext(nil, "x") }`, true},
		{"an exec.Cmd literal", `package p; import "os/exec"; var c = &exec.Cmd{}`, true},
		{"os.StartProcess", `package p; import "os"; func f() { _, _ = os.StartProcess("x", nil, nil) }`, true},
		{"syscall.ForkExec", `package p; import "syscall"; func f() { _, _ = syscall.ForkExec("x", nil, nil) }`, true},
		{"a type name only", `package p; import "os/exec"; type s struct{ c *exec.Cmd }`, false},
		{"a comment only", "package p\n// exec.Command is not called here.\n", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := startsProcess(t, "fixture.go", tt.src); got != tt.want {
				t.Fatalf("startsProcess = %t, want %t", got, tt.want)
			}
		})
	}
}

// goFiles returns the paths of the Go files of dirs below root that are not
// tests.
func goFiles(t *testing.T, root fs.FS, dirs ...string) []string {
	t.Helper()

	var files []string

	for _, dir := range dirs {
		err := fs.WalkDir(root, dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr == nil && !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				files = append(files, path)
			}

			return walkErr
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	return files
}

// TestLauncherStartsOnlyTheStepAndTheSweepHelper parses the Go files of
// pkg/launcher and cmd/dustpan-launcher, and fails when a file that is not on
// the list starts a process. A helper process of the same user as the
// launcher would end with the kill(-1) of a sweep in mode pid1.
func TestLauncherStartsOnlyTheStepAndTheSweepHelper(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot("../../..")
	if err != nil {
		t.Fatalf("open the root of the repository: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	allowed := processStarters()

	for _, rel := range goFiles(t, root.FS(), "pkg/launcher", "cmd/dustpan-launcher") {
		src, readErr := root.ReadFile(rel)
		if readErr != nil {
			t.Fatalf("read %s: %v", rel, readErr)
		}

		if startsProcess(t, rel, string(src)) && !slices.Contains(allowed, rel) {
			t.Errorf("%s starts a process, and it is not on the list %v", rel, allowed)
		}
	}
}
