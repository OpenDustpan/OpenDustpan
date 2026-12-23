package outputshare_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/outputshare"
)

// manyNames returns n different names.
func manyNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("output_%d", i)
	}

	return names
}

func TestSelectionRefusesNames(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		"empty":              {""},
		"too long":           {strings.Repeat("a", outputshare.MaxOutputNameBytes+1)},
		"line break":         {"vpc\nid"},
		"NUL":                {"vpc\x00id"},
		"zero-width space":   {"vpc\u200bid"},
		"direction override": {"vpc\u202eid"},
		"not UTF-8":          {"vpc\xffid"},
		"two times":          {"zone", "vpc_id", "zone"},
		"too many":           manyNames(outputshare.MaxOutputNames + 1),
	}
	for name, names := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := outputshare.EachPlain(names); !errors.Is(err, outputshare.ErrInvalid) {
				t.Errorf("EachPlain: error = %v, want ErrInvalid", err)
			}

			if _, err := outputshare.OnlyNamed(names, nil); !errors.Is(err, outputshare.ErrInvalid) {
				t.Errorf("OnlyNamed with plain names: error = %v, want ErrInvalid", err)
			}

			if _, err := outputshare.OnlyNamed(nil, names); !errors.Is(err, outputshare.ErrInvalid) {
				t.Errorf("OnlyNamed with secret names: error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestSelectionRefusesLists(t *testing.T) {
	t.Parallel()

	if _, err := outputshare.OnlyNamed(nil, nil); !errors.Is(err, outputshare.ErrInvalid) {
		t.Errorf("no name: error = %v, want ErrInvalid", err)
	}

	both := []string{"token"}
	if _, err := outputshare.OnlyNamed(both, both); !errors.Is(err, outputshare.ErrInvalid) {
		t.Errorf("a name in both lists: error = %v, want ErrInvalid", err)
	}
}

func TestSelectionAcceptsTheLimits(t *testing.T) {
	t.Parallel()

	names := manyNames(outputshare.MaxOutputNames - 1)
	names = append(names, strings.Repeat("a", outputshare.MaxOutputNameBytes))

	if _, err := outputshare.OnlyNamed(names, nil); err != nil {
		t.Errorf("names at both limits: %v", err)
	}
}

func TestSelectionShares(t *testing.T) {
	t.Parallel()

	each, err := outputshare.EachPlain([]string{"db_password"})
	if err != nil {
		t.Fatal(err)
	}

	only, err := outputshare.OnlyNamed([]string{"vpc_id"}, []string{"db_password"})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		selection outputshare.Selection
		output    string
		secret    bool
		want      bool
	}{
		{"each plain, plain output", each, "zone", false, true},
		{"each plain, unnamed secret", each, "token", true, false},
		{"each plain, named secret", each, "db_password", true, true},
		{"list, named plain", only, "vpc_id", false, true},
		{"list, named plain that turned secret", only, "vpc_id", true, false},
		{"list, unnamed plain", only, "zone", false, false},
		{"list, unnamed secret", only, "token", true, false},
		{"list, named secret", only, "db_password", true, true},
		{"list, named secret that turned plain", only, "db_password", false, true},
		{"zero, plain", outputshare.Selection{}, "vpc_id", false, false},
		{"zero, secret", outputshare.Selection{}, "vpc_id", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.selection.Shares(outputshare.OutputName{Name: tt.output, Secret: tt.secret}); got != tt.want {
				t.Errorf("Shares(%q, %t) = %t, want %t", tt.output, tt.secret, got, tt.want)
			}
		})
	}
}

// TestSelectionKeepsItsNames proves that no caller can change a selection
// after its checks.
func TestSelectionKeepsItsNames(t *testing.T) {
	t.Parallel()

	in := []string{"zone", "vpc_id"}

	s, err := outputshare.OnlyNamed(in, []string{"token"})
	if err != nil {
		t.Fatal(err)
	}

	in[0] = "other"
	s.Plain()[0] = "other"
	s.Secret()[0] = "other"

	if got, want := s.Plain(), []string{"vpc_id", "zone"}; !slices.Equal(got, want) {
		t.Errorf("Plain() = %q, want %q", got, want)
	}

	if got, want := s.Secret(), []string{"token"}; !slices.Equal(got, want) {
		t.Errorf("Secret() = %q, want %q", got, want)
	}
}

func TestSelectionValidate(t *testing.T) {
	t.Parallel()

	if err := (outputshare.Selection{}).Validate(); !errors.Is(err, outputshare.ErrInvalid) {
		t.Errorf("the zero selection: error = %v, want ErrInvalid", err)
	}

	all := outputshare.AllPlain()
	if err := all.Validate(); err != nil || !all.SharesEachPlain() || len(all.Secret()) != 0 {
		t.Errorf("AllPlain = %+v, %v, want each plain output and no secret one", all, err)
	}
}
