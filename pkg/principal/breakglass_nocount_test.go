package principal_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// TestBreakGlassTakesNoCount proves that no exported function or method of
// breakglass.go takes a count or a closure that makes one, so a caller outside
// the package cannot give the floor check a made-up number. The counts come
// from the unexported readers of the transaction only. The test
// fails when a function with an integer or a function parameter is exported.
func TestBreakGlassTakesNoCount(t *testing.T) {
	t.Parallel()

	file, err := parser.ParseFile(token.NewFileSet(), "breakglass.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse breakglass.go: %v", err)
	}

	exported := 0

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !fn.Name.IsExported() {
			continue
		}

		exported++

		for _, field := range fn.Type.Params.List {
			switch typ := field.Type.(type) {
			case *ast.FuncType:
				t.Errorf("%s takes a function parameter", fn.Name.Name)
			case *ast.Ident:
				switch typ.Name {
				case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
					t.Errorf("%s takes a number parameter of type %s", fn.Name.Name, typ.Name)
				default:
				}
			default:
			}
		}
	}

	// NewBreakGlassChange and NewBreakGlassWrite: the two constructors of the
	// adapters. Enforce: the one entry point. The readers are unexported
	// interfaces.
	if exported != 3 {
		t.Fatalf(
			"breakglass.go exports %d functions, want 3 (NewBreakGlassChange, NewBreakGlassWrite, Enforce)",
			exported,
		)
	}
}
