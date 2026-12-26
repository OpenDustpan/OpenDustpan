package run

import (
	"errors"
	"strings"
	"testing"
)

// TestCountAddresses is the table of the lists that a tool can write. A list that is not
// a list of addresses gives an error, never 0.
func TestCountAddresses(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		list string
		want int64
		bad  bool
	}{
		"an empty state":              {"", 0, false},
		"one resource":                {"terraform_data.a\n", 1, false},
		"no line end":                 {"terraform_data.a", 1, false},
		"instances":                   {"a_b.c[0]\na_b.c[1]\na_b.d[\"x\"]\n", 3, false},
		"a module":                    {"module.m[\"k\"].module.n.a_b.c\n", 1, false},
		"a data source":               {"data.http.x\ndata.http.y[0]\n", 0, false},
		"a data source in a module":   {"module.m.data.http.x\n", 0, false},
		"a data source in the key":    {"module.m[\"data.a.b\"].a_b.c[\"module.x.data.y.z\"]\n", 1, false},
		"a key with an escaped quote": {`a_b.c["x\"].data.y.z"]` + "\n", 1, false},
		"a resource named data":       {"a_b.data\n", 1, false},
		"a message":                   {"No state file was found!\n", 0, true},
		"a message after a resource":  {"a_b.c\nError: refused\n", 0, true},
		"an empty line":               {"a_b.c\n\n", 0, true},
		"a color code":                {"\x1b[1ma_b.c\n", 0, true},
		"one word":                    {"a_b\n", 0, true},
		"three words":                 {"a_b.c.d\n", 0, true},
		"a key that is open":          {"a_b.c[\"x\n", 0, true},
		"a line above the limit":      {"a_b." + strings.Repeat("c", maxResourceLine) + "\n", 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			n, err := countAddresses(strings.NewReader(tc.list))
			if n != tc.want || errors.Is(err, errResourceList) != tc.bad {
				t.Fatalf("countAddresses = %d, %v; want %d, bad = %t", n, err, tc.want, tc.bad)
			}
		})
	}
}
