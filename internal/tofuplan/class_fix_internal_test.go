package tofuplan

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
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

	if address, err := b.providerAddress("aws"); err != nil || address != "provider.aws" || b.work != 1 {
		t.Fatalf("providerAddress(aws) = %q, %v, work = %d, want provider.aws, nil and 1", address, err, b.work)
	}

	long := strings.Repeat("a", maxAddressLength)
	b = newPlanBuilder()

	if _, err := b.providerAddress(long); err != nil || b.work != 1+maxAddressLength/addressBytesPerUnit {
		t.Fatalf("providerAddress(long): error = %v, work = %d, want nil and %d",
			err, b.work, 1+maxAddressLength/addressBytesPerUnit)
	}

	if _, err := b.providerAddress(long + "a"); !errors.Is(err, ErrPlanFormat) {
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

// TestPlanStringsAreReadOnlyByCheckedReaders parses the source of the decoder
// and allows a type assertion to string only in the functions that check the
// text or that echo it. A new raw read of a plan string fails this test.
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
	}

	file, err := parser.ParseFile(token.NewFileSet(), "decode.go", nil, 0)
	if err != nil {
		t.Fatalf("ParseFile() error = %v", err)
	}

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}

		ast.Inspect(fn, func(n ast.Node) bool {
			assertion, ok := n.(*ast.TypeAssertExpr)
			if !ok || assertion.Type == nil {
				return true
			}

			if ident, ok := assertion.Type.(*ast.Ident); ok && ident.Name == "string" && !allowed[fn.Name.Name] {
				t.Errorf("%s reads a plan string with a type assertion; use a checked reader", fn.Name.Name)
			}

			return true
		})
	}
}
