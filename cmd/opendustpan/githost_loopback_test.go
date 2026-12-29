package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
)

// isLoopbackSeam reports whether name is one of the names of a seam that opens
// the loopback interface to a connection of the server, for example to a Git
// host, a CAS server or an LDAP directory. Only tests may use them. The match is
// on the end of the name, so that a new seam is in the scan too.
func isLoopbackSeam(name string) bool {
	return strings.HasSuffix(name, "LoopbackForTests")
}

// TestNoSettingReachesTheGitHostLoopbackSeam proves that no flag, environment
// variable or configuration file key declares a way to open the loopback
// interface to a Git host. The settings table is the only source of those
// three, so a new one must show up here.
func TestNoSettingReachesTheGitHostLoopbackSeam(t *testing.T) {
	t.Parallel()

	for _, s := range cli.Settings {
		for _, name := range []string{s.Flag, s.Env, s.File} {
			lower := strings.ToLower(name)
			if strings.Contains(lower, "loopback") || strings.Contains(lower, "githost-local") {
				t.Errorf("the setting %q names a loopback seam", name)
			}
		}
	}
}

// TestProductionCodeNeverNamesTheGitHostLoopbackSeam parses each file of the
// binary and of the settings package that is not a test, and fails on a name
// of the seam. Code in these directories is the only code that turns a flag, a
// variable or a key into an option of the server.
func TestProductionCodeNeverNamesTheGitHostLoopbackSeam(t *testing.T) {
	t.Parallel()

	var files []string

	for _, dir := range []string{".", filepath.Join("..", "..", "internal", "cli")} {
		found, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatalf("glob %s: %v", dir, err)
		}

		files = append(files, found...)
	}

	checked := 0

	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}

		checked++

		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}

		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && isLoopbackSeam(id.Name) {
				t.Errorf("%s names the test seam %s", fset.Position(id.Pos()), id.Name)
			}

			return true
		})
	}

	if checked < 10 {
		t.Fatalf("scanned %d files, want the production files of both directories", checked)
	}
}

// TestTheLoopbackSeamScanSeesTheSeam is the positive control of the scan: a
// source that names a seam must fail the same walk.
func TestTheLoopbackSeamScanSeesTheSeam(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"WithGitHostLoopbackForTests", "WithSignInLoopbackForTests", "WithLDAPLoopbackForTests",
		"WithTrustRuleKeysLoopbackForTests",
	} {
		if !scanFindsSeam(t, "package x\nvar _ = dustpan."+name+"()\n") {
			t.Errorf("the scan did not find the seam %s in a source that names it", name)
		}
	}
}

// scanFindsSeam reports whether the source src names a seam.
func scanFindsSeam(t *testing.T, src string) bool {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), "x.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	found := false

	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && isLoopbackSeam(id.Name) {
			found = true
		}

		return true
	})

	return found
}
