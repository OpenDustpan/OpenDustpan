package provider

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Limits of the outputs that a DynamicOutputs declares.
const (
	// MaxDynamicOutputs is the largest number of outputs of one block.
	MaxDynamicOutputs = 2000
	// MaxOutputDepth is the largest number of parts of a path.
	MaxOutputDepth = 8
	// MaxOutputNameBytes is the longest part of a path.
	MaxOutputNameBytes = 256
)

// DynamicOutputs is optional. An adapter whose outputs depend on the inputs of the
// block implements it. Run then checks the result against the answer, and not
// against Spec.Outputs.
type DynamicOutputs interface {
	// Outputs answers the outputs of a block with the inputs in. It calls no network
	// and returns without blocking, as Provider.Check. It refuses each input that
	// Check refuses. profile.ErrInvalid names the bad input.
	Outputs(in Value) ([]Output, error)
}

// Output is one output that an adapter declares for one block. It can hold a list or
// a map. No other output is at its path or below it.
type Output struct {
	// Path is where the output is in the result. The first part is the name of the
	// leaf in Result.Value, and each other part is a key of the map above it.
	Path []string
	// Secret says that the leaf has the secret mark. A leaf has one mark, so all
	// outputs of one leaf have the same value.
	Secret bool
}

// CheckDeclared validates the outputs that an adapter of the kind k declares for one
// block: 1 to MaxDynamicOutputs outputs, each with a path of 1 to MaxOutputDepth
// names, no output at or below the path of another one, and one secret mark for each
// leaf. A login adapter declares a secret output. The errors wrap profile.ErrInvalid.
func CheckDeclared(k Kind, outs []Output) error {
	if len(outs) == 0 || len(outs) > MaxDynamicOutputs {
		return fmt.Errorf("%w: a block has 1 to %d outputs", profile.ErrInvalid, MaxDynamicOutputs)
	}

	for i := range outs {
		if err := checkPath(outs[i].Path); err != nil {
			return fmt.Errorf("output %d: %w", i, err)
		}
	}

	if k == KindLogin && !slices.ContainsFunc(outs, func(o Output) bool { return o.Secret }) {
		return fmt.Errorf("%w: a login block needs a secret output", profile.ErrInvalid)
	}

	// In this order, the outputs below a path follow it directly, and the outputs of
	// one leaf are together. So each conflict is between two neighbors.
	sorted := slices.Clone(outs)
	slices.SortFunc(sorted, func(a, b Output) int { return slices.Compare(a.Path, b.Path) })

	for i := 1; i < len(sorted); i++ {
		above, o := &sorted[i-1], &sorted[i]

		if len(o.Path) >= len(above.Path) && slices.Equal(above.Path, o.Path[:len(above.Path)]) {
			return fmt.Errorf("%w: the output %s repeats or has an output below it", profile.ErrInvalid,
				pathText(above.Path))
		}

		if above.Path[0] == o.Path[0] && above.Secret != o.Secret {
			return fmt.Errorf("%w: the outputs of %s have different secret marks", profile.ErrInvalid,
				pathText(o.Path[:1]))
		}
	}

	return nil
}

func checkPath(path []string) error {
	if len(path) == 0 || len(path) > MaxOutputDepth {
		return fmt.Errorf("%w: a path has 1 to %d names", profile.ErrInvalid, MaxOutputDepth)
	}

	for _, name := range path {
		if name == "" || len(name) > MaxOutputNameBytes {
			return fmt.Errorf("%w: a name in a path has 1 to %d bytes", profile.ErrInvalid, MaxOutputNameBytes)
		}

		if !utf8.ValidString(name) || ident.HasHidden(name) {
			return fmt.Errorf("%w: a name in a path has a character that is not permitted", profile.ErrInvalid)
		}
	}

	return nil
}

// CheckDynamicResult validates the result of one block against the outputs that its
// adapter declared, in place of CheckResult. The result has each declared output and
// no other value, and each leaf has exactly the declared secret mark. The check does
// not look below the path of a declared output. The limits of CheckResult apply. The
// errors are those of CheckResult, and name no output that is not declared.
func CheckDynamicResult(k Kind, outs []Output, res *Result, now time.Time) error {
	// Defense in depth: Run checks the declaration before it opens a block. This check
	// stays, so that a caller with a declaration that is not valid gets no value.
	if err := CheckDeclared(k, outs); err != nil {
		return fmt.Errorf("%w: the declared outputs are not valid", ErrAdapter)
	}

	root := newOutputTree(outs)

	for name, leaf := range res.Value {
		n, ok := root.below[name]
		if !ok {
			return errUndeclared(nil)
		}

		if leaf.Secret != n.secret {
			return fmt.Errorf("%w: the secret mark of the output %s is not the declared one", ErrAdapter,
				pathText([]string{name}))
		}

		if CheckTree(leaf.Value) != nil {
			return fmt.Errorf("%w: the output %s holds a value of a type that a result cannot hold", ErrAdapter,
				pathText([]string{name}))
		}

		if err := n.check([]string{name}, leaf.Value); err != nil {
			return err
		}
	}

	if err := root.missing(nil, func(name string) bool { _, ok := res.Value[name]; return ok }); err != nil {
		return err
	}

	return checkResultLimits(k, res, now)
}

// outputTree holds the declared outputs by the parts of their paths. A node with
// nothing below it is a declared output.
type outputTree struct {
	below  map[string]*outputTree
	secret bool
}

func newOutputTree(outs []Output) *outputTree {
	root := &outputTree{below: make(map[string]*outputTree), secret: false}

	for i := range outs {
		n := root

		for _, name := range outs[i].Path {
			next, ok := n.below[name]
			if !ok {
				next = &outputTree{below: make(map[string]*outputTree), secret: outs[i].Secret}
				n.below[name] = next
			}

			n = next
		}
	}

	return root
}

// check compares the value v at path with the outputs that are declared there.
func (n *outputTree) check(path []string, v any) error {
	if len(n.below) == 0 {
		return nil
	}

	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: the output %s is not a map", ErrAdapter, pathText(path))
	}

	for name, value := range m {
		next, ok := n.below[name]
		if !ok {
			return errUndeclared(path)
		}

		if err := next.check(append(slices.Clone(path), name), value); err != nil {
			return err
		}
	}

	return n.missing(path, func(name string) bool { _, ok := m[name]; return ok })
}

// missing returns an error for the first name below path that has reports as absent.
func (n *outputTree) missing(path []string, has func(name string) bool) error {
	for name := range n.below {
		if !has(name) {
			return fmt.Errorf("%w: the result has no output %s", ErrAdapter,
				pathText(append(slices.Clone(path), name)))
		}
	}

	return nil
}

// errUndeclared reports a value below path that no output declares. Its name comes
// from the remote system, so the message does not hold it.
func errUndeclared(path []string) error {
	if len(path) == 0 {
		return fmt.Errorf("%w: the result has an output that the adapter did not declare", ErrAdapter)
	}

	return fmt.Errorf("%w: the output %s has a value that the adapter did not declare", ErrAdapter, pathText(path))
}

func pathText(path []string) string { return strings.Join(path, ".") }
