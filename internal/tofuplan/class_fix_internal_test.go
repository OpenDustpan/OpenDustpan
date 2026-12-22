package tofuplan

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// TestJoinsDoNotAllocateForALongPart sends a part that is too long straight
// to each join. The join must refuse it before it builds a result, so it must
// allocate nothing.
//
// The test is not parallel: AllocsPerRun panics in a parallel test. The call
// to t.Setenv marks the test as serial.
func TestJoinsDoNotAllocateForALongPart(t *testing.T) {
	t.Setenv("TOFUPLAN_SERIAL_TEST", "1")

	long := strings.Repeat("a", maxAddressLength+1)
	b := newPlanBuilder()

	cases := map[string]func(){
		"joinAddress, long prefix":      func() { _, _ = b.joinAddress(long, "aws_instance.a") },
		"joinAddress, long address":     func() { _, _ = b.joinAddress("module.m", long) },
		"joinInstanceKey, long address": func() { _, _ = b.joinInstanceKey(long, `["a"]`) },
		"joinInstanceKey, long key":     func() { _, _ = b.joinInstanceKey("aws_instance.a", long) },
	}

	for name, call := range cases {
		if allocs := testing.AllocsPerRun(10, call); allocs != 0 {
			t.Errorf("%s: allocations = %v, want 0", name, allocs)
		}
	}
}

// TestJoinInstanceKeyRefusesADotPair sends a key with two dots straight to
// the join. The result check refuses it, and no other layer is involved.
func TestJoinInstanceKeyRefusesADotPair(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	if joined, ok := b.joinInstanceKey("aws_instance.a", `["a..b"]`); ok {
		t.Fatalf("joinInstanceKey() = %q, want a refusal", joined)
	}
}

// TestListBytesAreCharged proves that the entries of a list cost work by their
// bytes, that the builder stops at the first entry that is not valid, and that
// enough long entries spend the budget.
func TestListBytesAreCharged(t *testing.T) {
	t.Parallel()

	full := "aws_instance." + strings.Repeat("a", maxAddressLength-len("aws_instance."))

	b := newPlanBuilder()

	if list, ok := b.addressList([]any{full}); !ok || len(list) != 1 ||
		b.work != 1+maxAddressLength/addressBytesPerUnit {
		t.Fatalf("addressList(full): ok = %v, work = %d, want true and %d",
			ok, b.work, 1+maxAddressLength/addressBytesPerUnit)
	}

	b = newPlanBuilder()
	if _, ok := b.addressList([]any{"aws_instance.a", "aws_instance..b", full}); ok || b.work != 1 {
		t.Fatalf("addressList(bad second entry): ok = %v, work = %d, want false and 1", ok, b.work)
	}

	b = newPlanBuilder()
	if _, ok := b.tokenList([]any{"update", 42}); ok {
		t.Fatal("tokenList(non text) = true, want false")
	}

	b = newPlanBuilder()

	many := make([]any, 0, maxWork)
	for range maxWork {
		many = append(many, full)
	}

	if _, ok := b.addressList(many); ok || !b.workLimit {
		t.Fatalf("addressList(many): ok = %v, workLimit = %v, want false and true", ok, b.workLimit)
	}
}

// TestTokenBytesAreCharged proves that a provider key and an output name cost
// work by their bytes.
func TestTokenBytesAreCharged(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	if ref, err := b.providerAddress("aws", nil); err != nil || ref.address != "provider.aws" || b.work != 1 {
		t.Fatalf("providerAddress(aws) = %q, %v, work = %d, want provider.aws, nil and 1", ref.address, err, b.work)
	}

	long := strings.Repeat("a", maxAddressLength-len("provider."))
	b = newPlanBuilder()

	if _, err := b.providerAddress(long, nil); err != nil || b.work != 1+len(long)/addressBytesPerUnit {
		t.Fatalf("providerAddress(long): error = %v, work = %d, want nil and %d",
			err, b.work, 1+len(long)/addressBytesPerUnit)
	}

	if _, err := b.providerAddress(long+"a", nil); !errors.Is(err, ErrPlanFormat) {
		t.Fatalf("providerAddress(too long) error = %v, want ErrPlanFormat", err)
	}
}

// errTestCause is the error that the step of the test returns.
var errTestCause = errors.New("cause")

// TestStepErrorReportsASpentBudget proves that a step that stops at the end
// of the work budget gives the error for a plan that is too large, whatever
// error the step returned.
func TestStepErrorReportsASpentBudget(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()
	cause := errTestCause

	if err := b.stepError(cause); !errors.Is(err, cause) {
		t.Fatalf("stepError() = %v, want the cause", err)
	}

	b.charge(maxWork + 1)

	if err := b.stepError(cause); !errors.Is(err, ErrPlanTooLarge) || errors.Is(err, cause) {
		t.Fatalf("stepError() = %v, want ErrPlanTooLarge only", err)
	}
}

// rawStringReads returns the name of each function of file that reads a plan
// string without a checked reader: a type assertion to string, or a case
// string of a type switch. allowed names the functions that may.
//
// The scan is not complete. A helper such as fmt.Sprint turns a value into
// text without a type assertion, and this test does not see it; a review of
// the helper calls is the layer for that case.
func rawStringReads(file *ast.File, allowed map[string]bool) []string {
	var found []string

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || allowed[fn.Name.Name] {
			continue
		}

		ast.Inspect(fn, func(n ast.Node) bool {
			found = append(found, stringReadsOf(fn.Name.Name, n)...)

			return true
		})
	}

	return found
}

// stringReadsOf returns the raw string reads that node is, for the function
// that has the given name.
func stringReadsOf(name string, node ast.Node) []string {
	switch typed := node.(type) {
	case *ast.TypeAssertExpr:
		if isStringIdent(typed.Type) {
			return []string{name + ": a type assertion to string"}
		}
	case *ast.TypeSwitchStmt:
		var found []string

		for _, clause := range typed.Body.List {
			cc, isClause := clause.(*ast.CaseClause)
			if !isClause {
				continue
			}

			if slices.ContainsFunc(cc.List, isStringIdent) {
				found = append(found, name+": a case string of a type switch")
			}
		}

		return found
	default:
	}

	return nil
}

// isStringIdent reports whether expression is the identifier string.
func isStringIdent(expression ast.Expr) bool {
	name, ok := expression.(*ast.Ident)

	return ok && name.Name == "string"
}

// TestRawStringReadScanFindsBothForms proves that the scan reports a type
// assertion and a case clause of a type switch, and that it skips an allowed
// function.
func TestRawStringReadScanFindsBothForms(t *testing.T) {
	t.Parallel()

	source := `package p

func assertion(v any) string { s, _ := v.(string); return s }

func switched(v any) string {
	switch s := v.(type) {
	case string:
		return s
	}

	return ""
}

func skipped(v any) string { s, _ := v.(string); return s }
`

	file, err := parser.ParseFile(token.NewFileSet(), "p.go", source, 0)
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}

	found := rawStringReads(file, map[string]bool{"skipped": true})
	want := []string{"assertion: a type assertion to string", "switched: a case string of a type switch"}

	if !slices.Equal(found, want) {
		t.Fatalf("rawStringReads() = %q, want %q", found, want)
	}
}

// TestPlanStringsAreReadOnlyByCheckedReaders parses each source file of the
// package, except the tests, and allows a read of a plan string as a string
// only in the functions that check the text or that echo it. A new raw read
// of a plan string fails this test.
func TestPlanStringsAreReadOnlyByCheckedReaders(t *testing.T) {
	t.Parallel()

	allowed := map[string]bool{
		"knownPlanFormat":      true, // compared with a fixed list
		"collectReferenceList": true, // length checked before use
		"optionalPlanString":   true, // the caller only compares the text with fixed values
		"textList":             true,
		"addressText":          true,
		"echoValue":            true,
		"instanceKeySuffix":    true,
		"copyTexts":            true, // only compared with the sensitive values, never shown
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}

	parsed := 0

	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s) error = %v", name, err)
		}

		parsed++

		for _, found := range rawStringReads(file, allowed) {
			t.Errorf("%s: %s; use a checked reader", name, found)
		}
	}

	if parsed == 0 {
		t.Fatal("no source file was parsed")
	}
}

// TestApplyOutputsRefusesAHostileName sends hostile output names straight to
// applyOutputs. The name check there is a defense-in-depth layer: it does not
// rely on the key checks of the decoder above it or on the graph checks below.
func TestApplyOutputsRefusesAHostileName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"a b", "a\u200bb", "a\nb", "", strings.Repeat("a", maxReferenceLength+1)} {
		b := newPlanBuilder()

		err := b.applyOutputs("", map[string]any{name: map[string]any{}})
		if !errors.Is(err, ErrPlanFormat) {
			t.Fatalf("applyOutputs(%q) = %v, want ErrPlanFormat", name, err)
		}
	}
}

// TestApplyProviderReadsAtItsPrefix sends a provider of a module straight to
// applyProvider. The reference of the provider must resolve inside the module,
// so the edge goes to the resource of the module and not to a resource of the
// root module.
func TestApplyProviderReadsAtItsPrefix(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()
	b.addInstance("module.child.aws_instance.a")
	b.addInstance("aws_instance.a")

	provider := map[string]any{"expressions": map[string]any{
		"region": map[string]any{"references": []any{"aws_instance.a"}},
	}}

	b.applyProvider("module.child.provider.aws", "module.child", provider)

	want := reviewrequest.Edge{From: "module.child.provider.aws", To: "module.child.aws_instance.a"}
	if _, ok := b.edges[want]; !ok {
		t.Fatalf("edges = %v, want %v", b.edges, want)
	}

	if len(b.edges) != 1 {
		t.Fatalf("edges = %v, want one edge", b.edges)
	}
}

// TestProviderAddressRefusesAMismatch sends a module key and a module address
// that differ straight to providerAddress.
func TestProviderAddressRefusesAMismatch(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	_, err := b.providerAddress("module.a:aws", "module.b")
	if !errors.Is(err, ErrPlanFormat) {
		t.Fatalf("err = %v, want ErrPlanFormat", err)
	}

	ref, err := b.providerAddress("module.a:aws", "module.a")
	if err != nil || ref.prefix != "module.a" {
		t.Fatalf("prefix = %q, err = %v, want module.a and nil", ref.prefix, err)
	}
}

// TestChangeOperationEchoesFewActions sends a long list of unknown actions
// straight to registerChangeOperation. The error must name only the first
// actions, so a hostile list cannot grow the message.
func TestChangeOperationEchoesFewActions(t *testing.T) {
	t.Parallel()

	actions := []any{"a1", "a2", "a3", "a4", "a5", "a6"}
	change := map[string]any{"change": map[string]any{"actions": actions}}

	err := newPlanBuilder().registerChangeOperation("aws_instance.a", change)
	if err == nil || !errors.Is(err, ErrPlanFormat) {
		t.Fatalf("err = %v, want ErrPlanFormat", err)
	}

	if !strings.Contains(err.Error(), "a4") || strings.Contains(err.Error(), "a5") {
		t.Fatalf("err = %q, want the first %d actions only", err, maxEchoedActions)
	}
}

// TestStateListRefusesATokenThatIsNotAnAddress sends an entry that the token
// grammar accepts and the address grammar refuses straight to
// addStateResourceEdges, once for each of the three state lists. The check of
// each list is a defense-in-depth layer: it does not rely on the graph checks
// that run after the decoder.
func TestStateListRefusesATokenThatIsNotAnAddress(t *testing.T) {
	t.Parallel()

	for _, entry := range []string{"a:b", "x/y"} {
		rows := map[string]map[string]any{
			"dependencies": {"address": "aws_instance.a", "dependencies": []any{entry}},
			"depends_on":   {"address": "aws_instance.a", "depends_on": []any{entry}},
			"instance": {
				"address":   "aws_instance.a",
				"instances": []any{map[string]any{"dependencies": []any{entry}}},
			},
		}

		for name, resource := range rows {
			err := newPlanBuilder().addStateResourceEdges("", resource)
			if !errors.Is(err, ErrPlanFormat) {
				t.Fatalf("%s entry %q: err = %v, want ErrPlanFormat", name, entry, err)
			}
		}
	}
}
