package outputshare

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

const (
	// MaxOutputNames is the largest number of names in each list of a
	// Selection.
	MaxOutputNames = 100
	// MaxOutputNameBytes is the largest length of the name of an output in a
	// Selection, in bytes.
	MaxOutputNameBytes = 256
)

// OutputName is the name of a loaded output with the secret mark that it has in
// the state. It holds no value.
type OutputName struct {
	Name   string
	Secret bool
}

// Selection says which root outputs a rule shares. EachPlain and OnlyNamed
// make it. The zero value shares nothing.
//
// The secret outputs have a list of their own. So a plain output that turns
// secret stops being shared at once, until a person puts its name in that
// list.
type Selection struct {
	plain     []string
	secret    []string
	eachPlain bool
}

// EachPlain returns the selection that shares each output that is not secret,
// and the secret outputs with the names in secret. It returns an error that
// wraps ErrInvalid for a name that is empty, too long, not valid UTF-8 or has
// a hidden character, for a name that is there two times, and for more than
// MaxOutputNames names.
func EachPlain(secret []string) (Selection, error) {
	names, err := outputNames("secretOutputs", secret)
	if err != nil {
		return Selection{}, err
	}

	return Selection{plain: nil, secret: names, eachPlain: true}, nil
}

// AllPlain returns the selection that shares each output that is not secret, and
// no secret output.
func AllPlain() Selection {
	return Selection{plain: nil, secret: nil, eachPlain: true}
}

// OnlyNamed returns the selection that shares the plain outputs with the names
// in plain and the secret outputs with the names in secret. It returns the
// errors of EachPlain, and an error that wraps ErrInvalid for a name in both
// lists and for two empty lists.
func OnlyNamed(plain, secret []string) (Selection, error) {
	p, err := outputNames("outputs", plain)
	if err != nil {
		return Selection{}, err
	}

	s, err := outputNames("secretOutputs", secret)
	if err != nil {
		return Selection{}, err
	}

	if len(p)+len(s) == 0 {
		return Selection{}, fmt.Errorf("%w: the rule shares no output", ErrInvalid)
	}

	for _, name := range s {
		if _, both := slices.BinarySearch(p, name); both {
			return Selection{}, fmt.Errorf("%w: output %q is in outputs and in secretOutputs", ErrInvalid, name)
		}
	}

	return Selection{plain: p, secret: s, eachPlain: false}, nil
}

// outputNames checks the names of list and returns them sorted, in a new
// slice.
func outputNames(list string, names []string) ([]string, error) {
	if len(names) > MaxOutputNames {
		return nil, fmt.Errorf("%w: %s has %d names, and the limit is %d", ErrInvalid, list, len(names), MaxOutputNames)
	}

	for i, name := range names {
		switch {
		case name == "":
			return nil, fmt.Errorf("%w: name %d of %s is empty", ErrInvalid, i+1, list)
		case len(name) > MaxOutputNameBytes:
			return nil, fmt.Errorf(
				"%w: name %d of %s has more than %d bytes",
				ErrInvalid,
				i+1,
				list,
				MaxOutputNameBytes,
			)
		case !utf8.ValidString(name), slices.ContainsFunc([]rune(name), ident.IsHiddenRune):
			return nil, fmt.Errorf("%w: name %d of %s has a character that is not valid", ErrInvalid, i+1, list)
		}
	}

	sorted := slices.Sorted(slices.Values(names))
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			return nil, fmt.Errorf("%w: output %q is in %s two times", ErrInvalid, sorted[i], list)
		}
	}

	return sorted, nil
}

// Validate returns an error that wraps ErrInvalid for a selection that shares
// nothing, as the zero value.
func (s Selection) Validate() error {
	if !s.eachPlain && len(s.plain)+len(s.secret) == 0 {
		return fmt.Errorf("%w: the rule shares no output", ErrInvalid)
	}

	return nil
}

// SharesEachPlain reports whether s shares each output that is not secret.
func (s Selection) SharesEachPlain() bool { return s.eachPlain }

// Plain returns the names of the plain outputs, sorted. It is empty when s
// shares each plain output.
func (s Selection) Plain() []string { return slices.Clone(s.plain) }

// Secret returns the names of the secret outputs, sorted.
func (s Selection) Secret() []string { return slices.Clone(s.secret) }

// Shares reports whether s shares the output o. A name in the list of secret
// outputs also shares a plain output. A name in the list of plain outputs
// never shares a secret one.
func (s Selection) Shares(o OutputName) bool {
	if _, named := slices.BinarySearch(s.secret, o.Name); named {
		return true
	}

	if o.Secret {
		return false
	}

	_, named := slices.BinarySearch(s.plain, o.Name)

	return s.eachPlain || named
}
