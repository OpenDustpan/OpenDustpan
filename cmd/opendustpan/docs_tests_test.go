package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// docsPathLiteral matches a string that names a path under docs/ of the
// repository, from the root or from a package directory.
var docsPathLiteral = regexp.MustCompile(`^(\.\./)*docs/\S`)

// workflowJobStart matches the first line of a job of a workflow file.
var workflowJobStart = regexp.MustCompile(`\n {2}[a-z0-9-]+:\n`)

// skippedTreeDirs are the directories that the scan for docs readers does not
// enter: no Go package of the module or no compiled code, and e2e, which has
// its own job and filter (TestCIFilterRunsE2EForDocsTheyRead).
func skippedTreeDirs() []string {
	return []string{".git", ".claude", "node_modules", "clients", "testdata", "e2e"}
}

// docsPathFixtures names each Go file that holds a docs path only as test
// data, with the reason. The scan skips these files. A file that reads a docs
// file must not be here.
func docsPathFixtures() map[string]string {
	return map[string]string{
		"internal/errcode/errcodetest/dirs_test.go": "a fake file list of a directory with no Go file",
		"pkg/forge/forge_test.go":                   "a fake path of a repository file, for the check of the .github path",
	}
}

// isDocsLiteral reports whether the node is a string literal that names a path
// under docs/.
func isDocsLiteral(n ast.Node) bool {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}

	s, err := strconv.Unquote(lit.Value)

	return err == nil && docsPathLiteral.MatchString(s)
}

// isDocsJoin reports whether the node is a call of a Join function with the
// element "docs", as in filepath.Join(root, "docs", "reference").
func isDocsJoin(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}

	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Join" {
		return false
	}

	return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
		lit, ok := arg.(*ast.BasicLit)

		return ok && lit.Value == `"docs"`
	})
}

// readsDocs reports whether the Go file names a path under docs/.
func readsDocs(file *ast.File) bool {
	found := false

	ast.Inspect(file, func(n ast.Node) bool {
		found = found || isDocsLiteral(n) || isDocsJoin(n)

		return !found
	})

	return found
}

// fileReadsDocs parses one Go file of the repository and reports whether it
// names a path under docs/.
func fileReadsDocs(fsys fs.FS, name string) (bool, error) {
	src, err := fs.ReadFile(fsys, name)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", name, err)
	}

	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return false, fmt.Errorf("parse %s: %w", name, err)
	}

	return readsDocs(file), nil
}

// docsReaderPackages returns the directory of each package, as ./dir/, with a
// Go file that names a path under docs/.
func docsReaderPackages(fsys fs.FS) ([]string, error) {
	var pkgs []string

	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, walkErr error) error {
		switch {
		case walkErr != nil:
			return walkErr
		case d.IsDir() && name != "." && slices.Contains(skippedTreeDirs(), d.Name()):
			return fs.SkipDir
		case d.IsDir() || !strings.HasSuffix(name, ".go"):
			return nil
		}

		if _, fixture := docsPathFixtures()[name]; fixture {
			return nil
		}

		reads, err := fileReadsDocs(fsys, name)
		if err != nil {
			return err
		}

		if pkg := "./" + path.Dir(name) + "/"; reads && !slices.Contains(pkgs, pkg) {
			pkgs = append(pkgs, pkg)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan the repository: %w", err)
	}

	slices.Sort(pkgs)

	return pkgs, nil
}

// makeVariable returns the value of a simple "NAME := value" line of the
// Makefile.
func makeVariable(t *testing.T, makefile, name string) string {
	t.Helper()

	for line := range strings.SplitSeq(makefile, "\n") {
		if value, ok := strings.CutPrefix(line, name+" := "); ok {
			return strings.TrimSpace(value)
		}
	}

	t.Fatalf("the Makefile has no line %q", name+" := ...")

	return ""
}

// docsTestNames returns the test names of DOCS_TEST_RUN, which has the form
// ^(A|B|C)$$.
func docsTestNames(t *testing.T, run string) []string {
	t.Helper()

	inner, ok := strings.CutPrefix(run, "^(")
	if ok {
		inner, ok = strings.CutSuffix(inner, ")$$")
	}

	if !ok || inner == "" {
		t.Fatalf("DOCS_TEST_RUN is %q, want the form ^(TestA|TestB)$$", run)
	}

	return strings.Split(inner, "|")
}

// testsDeclared returns the names of names that a _test.go file of the package
// directory pkg (./dir/) declares as a test function.
func testsDeclared(t *testing.T, fsys fs.FS, pkg string, names []string) []string {
	t.Helper()

	files, err := fs.Glob(fsys, strings.Trim(pkg, "./")+"/*_test.go")
	if err != nil {
		t.Fatal(err)
	}

	var declared []string

	for _, f := range files {
		src, err := fs.ReadFile(fsys, f)
		if err != nil {
			t.Fatal(err)
		}

		for _, name := range names {
			if strings.Contains(string(src), "\nfunc "+name+"(t *testing.T)") {
				declared = append(declared, name)
			}
		}
	}

	return declared
}

// openRepo opens the root of the repository.
func openRepo(t *testing.T) fs.FS {
	t.Helper()

	root, err := os.OpenRoot(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})

	return root.FS()
}

// TestDocsReadersRunInTestDocs fails when a package names a path under docs/
// but is not in DOCS_TEST_PKGS of the Makefile, when a name of DOCS_TEST_RUN is
// not a test of a listed package, and when a listed package has no test of
// DOCS_TEST_RUN. A docs-only change runs no go job, so a test that reads the
// docs and is not in make test-docs runs on no docs change.
func TestDocsReadersRunInTestDocs(t *testing.T) {
	t.Parallel()

	fsys := openRepo(t)

	raw, err := fs.ReadFile(fsys, "Makefile")
	if err != nil {
		t.Fatalf("read the Makefile: %v", err)
	}

	listed := strings.Fields(makeVariable(t, string(raw), "DOCS_TEST_PKGS"))
	names := docsTestNames(t, makeVariable(t, string(raw), "DOCS_TEST_RUN"))

	readers, err := docsReaderPackages(fsys)
	if err != nil {
		t.Fatal(err)
	}

	for _, pkg := range readers {
		if !slices.Contains(listed, pkg) {
			t.Errorf("%s names a path under docs/ but is not in DOCS_TEST_PKGS of the Makefile: "+
				"add the package and the names of its docs tests to DOCS_TEST_RUN", pkg)
		}
	}

	var found []string

	for _, pkg := range listed {
		declared := testsDeclared(t, fsys, pkg, names)
		if len(declared) == 0 {
			t.Errorf("%s is in DOCS_TEST_PKGS but has no test of DOCS_TEST_RUN", pkg)
		}

		found = append(found, declared...)
	}

	for _, name := range names {
		if !slices.Contains(found, name) {
			t.Errorf("%s is in DOCS_TEST_RUN but is not a test of a package of DOCS_TEST_PKGS", name)
		}
	}
}

// TestDocsPathFixturesExist fails when docsPathFixtures names a file that is
// gone, so that the list cannot keep a stale exemption.
func TestDocsPathFixturesExist(t *testing.T) {
	t.Parallel()

	fsys := openRepo(t)

	for file := range docsPathFixtures() {
		if _, err := fs.Stat(fsys, file); err != nil {
			t.Errorf("docsPathFixtures names %s, which is gone: remove the entry", file)
		}
	}
}

// TestLintRunsTestDocs fails when the lint job of the CI workflow does not run
// make test-docs, or has a condition. The lint job must run on each event,
// also on a docs-only change.
func TestLintRunsTestDocs(t *testing.T) {
	t.Parallel()

	raw, err := fs.ReadFile(openRepo(t), ".github/workflows/ci.yml")
	if err != nil {
		t.Fatalf("read the CI workflow: %v", err)
	}

	workflow := string(raw)

	start := strings.Index(workflow, "\n  lint:\n")
	if start < 0 {
		t.Fatal("ci.yml has no lint job")
	}

	job := workflow[start+1:]
	if end := workflowJobStart.FindStringIndex(job[1:]); end != nil {
		job = job[:end[0]+1]
	}

	if !strings.Contains(job, "run: make test-docs\n") {
		t.Error("the lint job of ci.yml does not run make test-docs")
	}

	if strings.Contains(job, "\n    if:") || strings.Contains(job, "\n    needs:") {
		t.Error("the lint job of ci.yml has a condition: it must run on each event")
	}
}

// TestReadsDocs proves the docs path scan on each form it must find and on
// strings that are not a docs path.
func TestReadsDocs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`package p; var a = "../../docs/reference/x.md"`, true},
		{`package p; var a = "docs/guides/install.md"`, true},
		{`package p; import "path/filepath"; var a = filepath.Join("..", "docs", "tfe-api.md")`, true},
		{`package p; var a = "docs"`, false},
		{`package p; var a = "https://docs.example.com"`, false},
		{`package p; var a = "mydocs/x.md"`, false},
		{`package p; func f(m map[string]bool) bool { return m["docs"] }`, false},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "x.go", tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}

		if got := readsDocs(file); got != tc.want {
			t.Errorf("readsDocs(%s) = %v, want %v", tc.src, got, tc.want)
		}
	}
}
