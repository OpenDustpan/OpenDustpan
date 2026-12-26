package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// httpClientNames are the names of net/http that send a request or read an
// answer.
func httpClientNames() []string {
	return []string{
		"Client", "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm", "ReadResponse", "Transport",
	}
}

// httpClientUses are the uses that TestOnlyOneHTTPClient allows. The transport
// of the launcher sends through callerror.Client. The job proxy returns a
// fixed reason for each error, and never its text.
func httpClientUses() []string {
	return []string{
		"cmd/dustpan-launcher/transport.go DefaultTransport",
		"cmd/dustpan-launcher/transport.go Transport",
		"pkg/launcher/proxy/dial.go ReadResponse",
		"pkg/launcher/proxy/forward.go RoundTrip",
		"pkg/launcher/proxy/forward.go Transport",
		"pkg/launcher/proxy/proxy.go Transport",
	}
}

// TestOnlyOneHTTPClient reads the source of the launcher and of the job proxy. A
// call past callerror.Client can put the bytes of an answer into the log.
func TestOnlyOneHTTPClient(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..")

	var found []string

	for _, dir := range []string{"cmd/dustpan-launcher", "pkg/launcher", "pkg/runner", "internal/runnerproxysvc"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}

			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return fmt.Errorf("read the source: %w", err)
			}

			name := strings.TrimPrefix(filepath.ToSlash(path), "../../")
			for _, use := range usesOf(file) {
				found = append(found, name+" "+use)
			}

			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	slices.Sort(found)
	found = slices.Compact(found)

	if want := httpClientUses(); !slices.Equal(found, want) {
		t.Errorf("uses of an HTTP client = %q, want %q: send the request through callerror.Client", found, want)
	}
}

// importsOf returns the names of net/http in file, and the imports that hide a
// client from usesOf.
func importsOf(file *ast.File) (map[string]bool, []string) {
	var hidden []string

	names := map[string]bool{}

	for _, spec := range file.Imports {
		path := strings.Trim(spec.Path.Value, "\"`")

		switch {
		case strings.HasPrefix(path, "net/http/"), path == "net/rpc":
			hidden = append(hidden, "import "+spec.Path.Value)
		case path != "net/http":
		case spec.Name == nil:
			names["http"] = true
		case spec.Name.Name == ".":
			hidden = append(hidden, "import . "+spec.Path.Value)
		default:
			names[spec.Name.Name] = true
		}
	}

	return names, hidden
}

// usesOf returns the names of httpClientNames that file uses, "RoundTrip" for a
// call of a method with that name, and the imports that hide a client.
func usesOf(file *ast.File) []string {
	names, uses := importsOf(file)

	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}

		pkg, ok := sel.X.(*ast.Ident)

		switch {
		case sel.Sel.Name == "RoundTrip":
			uses = append(uses, "RoundTrip")
		case ok && names[pkg.Name] && slices.Contains(httpClientNames(), sel.Sel.Name):
			uses = append(uses, sel.Sel.Name)
		default:
		}

		return true
	})

	return uses
}

// TestUsesOfFindsEachClient checks the search itself.
func TestUsesOfFindsEachClient(t *testing.T) {
	t.Parallel()

	for source, want := range map[string]string{
		`import "net/http"; var _ = http.Client{}`:                            "Client",
		`import "net/http"; var _, _ = http.Get("")`:                          "Get",
		`import "net/http"; var _ = http.DefaultClient`:                       "DefaultClient",
		`import web "net/http"; var _ web.Client`:                             "Client",
		`import . "net/http"`:                                                 `import . "net/http"`,
		`import "net/http/httputil"`:                                          `import "net/http/httputil"`,
		`import "net/http"; func f(t http.RoundTripper) { t.RoundTrip(nil) }`: "RoundTrip",
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x; "+source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}

		if got := usesOf(file); !slices.Contains(got, want) {
			t.Errorf("%s: uses = %q, want %q", source, got, want)
		}
	}
}
