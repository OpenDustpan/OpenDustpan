package cli_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/servertext"
)

// TestServerTextRemovesEachAdminToken shows that the text layer stops each
// token of the environment alone, without the transport.
func TestServerTextRemovesEachAdminToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens")
	if err := os.WriteFile(file, []byte("fake-file-one\nfake-file-two\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	removed := servertext.Removed

	for _, tc := range []struct{ name, variable, file, text, want string }{
		{
			"variable", "fake-token-one, fake-token-two", "",
			"x fake-token-two\x1b\n fake-token-one", "x " + removed + " " + removed,
		},
		{"file", "", file, "x fake-file-two fake-file-one", "x " + removed + " " + removed},
		{"no token", "", "", "x fake-token-one", "x fake-token-one"},
		{"long text", "", "", strings.Repeat("x", 2*servertext.MaxText), strings.Repeat("x", servertext.MaxText) + servertext.Cut},
		{
			"file that cannot be read", "", file + "-missing",
			"x fake-file-one", "[server text withheld: the admin token file cannot be read]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", tc.variable)
			t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", tc.file)

			if got := cli.ServerText(tc.text); got != tc.want {
				t.Errorf("ServerText = %q, want %q", got, tc.want)
			}
		})
	}
}

// httpClientsAllowed names each function of the client commands that makes an
// HTTP client or a transport, with the reason why it prints no credential.
func httpClientsAllowed() map[string]string {
	return map[string]string{
		"internal/cli/collection.go#inventoryHTTPClient":    "it uses ClientTransport",
		"internal/cli/collection.go#NewClientTransport":     "it makes the pools of ClientTransport",
		"internal/cli/client/backup.go#newBackupHTTPClient": "it uses ClientTransport",
		"internal/cli/client/expiry.go#warnOnExpiry":        "it wraps the transport of its caller",
		"internal/cli/client/health.go#newHealthClient":     "the probe sends no credential",
		"cmd/opendustpan/s3client.go#s3ClientWithRoots":     "the server uses it for its blob store",
		"cmd/demo-seed/main.go#runSeed":                     "it uses servertext.Transport",
	}
}

// TestEachHTTPClientOfACommandIsKnown fails when a command makes its own HTTP
// client, because that client does not remove the credentials from an answer.
func TestEachHTTPClientOfACommandIsKnown(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..")
	found := map[string]bool{}

	for _, dir := range []string{"internal/cli", "cmd/opendustpan", "cmd/demo-seed"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}

			name, err := filepath.Rel(root, path)
			if err != nil {
				return fmt.Errorf("name of %s: %w", path, err)
			}

			return findHTTPClients(path, filepath.ToSlash(name), found)
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for site := range found {
		if httpClientsAllowed()[site] == "" {
			t.Errorf("%s makes an HTTP client: use NewClientTransport, which removes the credentials from an answer", site)
		}
	}

	for site := range httpClientsAllowed() {
		if !found[site] {
			t.Errorf("%s makes no HTTP client: remove it from httpClientsAllowed", site)
		}
	}
}

// findHTTPClients adds each function of the file that makes a client or a
// transport of net/http, or that uses the default one.
func findHTTPClients(path, name string, found map[string]bool) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}

	defaults := []string{"DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"}

	for _, decl := range file.Decls {
		site := name + "#"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			site += fn.Name.Name
		}

		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				found[site] = found[site] || httpName(n.Type, "Client", "Transport")
			case *ast.ValueSpec:
				found[site] = found[site] || httpName(n.Type, "Client", "Transport")
			case *ast.CallExpr:
				if fn, ok := n.Fun.(*ast.Ident); ok && fn.Name == "new" && len(n.Args) == 1 {
					found[site] = found[site] || httpName(n.Args[0], "Client", "Transport")
				}
			case ast.Expr:
				found[site] = found[site] || httpName(n, defaults...)
			}

			return true
		})

		if !found[site] {
			delete(found, site)
		}
	}

	return nil
}

// httpName reports whether expr is one of names in the package net/http.
func httpName(expr ast.Expr, names ...string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}

	pkg, ok := sel.X.(*ast.Ident)

	return ok && pkg.Name == "http" && slices.Contains(names, sel.Sel.Name)
}
