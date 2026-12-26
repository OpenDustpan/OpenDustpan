package session_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/session"
)

// TestEachProtocolCodeIsInTheError checks that the error of a refused call names
// each code of the runner protocol. It reads the codes from the source of the
// protocol, so that a new code cannot reach the log as unknown.
func TestEachProtocolCodeIsInTheError(t *testing.T) {
	t.Parallel()

	codes := protocolCodes(t)
	if len(codes) == 0 {
		t.Fatal("the source of the protocol has no code")
	}

	for _, code := range codes {
		answer := func(*session.Request) (*session.Response, error) { return errorAnswer(t, 403, code), nil }

		_, err := session.Open(t.Context(), client(newFake(t, answer)), handoff)
		if err == nil || !strings.HasSuffix(err.Error(), "the server answered 403 "+code) {
			t.Errorf("Open = %v, want the code %s", err, code)
		}
	}
}

// protocolCodes returns the values of the Error constants of the package protocol.
func protocolCodes(t *testing.T) []string {
	t.Helper()

	files, err := filepath.Glob(filepath.Join("..", "..", "runner", "protocol", "*.go"))
	if err != nil {
		t.Fatal(err)
	}

	var codes []string

	for _, name := range files {
		file, parseErr := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			t.Fatal(parseErr)
		}

		ast.Inspect(file, func(n ast.Node) bool {
			if spec, ok := n.(*ast.ValueSpec); ok {
				codes = append(codes, errorValues(t, spec)...)
			}

			return true
		})
	}

	return codes
}

// errorValues returns the text values of the names of spec that start with Error.
func errorValues(t *testing.T, spec *ast.ValueSpec) []string {
	t.Helper()

	var values []string

	for i, name := range spec.Names {
		if !strings.HasPrefix(name.Name, "Error") || i >= len(spec.Values) {
			continue
		}

		if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}

			values = append(values, value)
		}
	}

	return values
}
