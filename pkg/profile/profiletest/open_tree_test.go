package profiletest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// mergeCase holds the values of two imports and of the root that imports them.
// want is the JSON of the session, or empty when the open fails with wantErr.
type mergeCase struct {
	base, mid, root string
	want            string
	wantErr         error
}

// TestOpenMergesEachShape merges the values of two imports and a root whose
// leaves are above or under each other.
func TestOpenMergesEachShape(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]mergeCase{
		"final value above the new leaf": {
			base:    "  a: { $value: x, $final: true }\n",
			mid:     "",
			root:    "  a:\n    b: 1\n",
			want:    "",
			wantErr: profile.ErrFinal,
		},
		"final list above the new leaf": {
			base:    "  a: { $value: [1], $final: true }\n",
			mid:     "",
			root:    "  a:\n    b: 1\n",
			want:    "",
			wantErr: profile.ErrFinal,
		},
		"final value above a null": {
			base:    "  a: { $value: x, $final: true }\n",
			mid:     "",
			root:    "  a:\n    b: null\n",
			want:    "",
			wantErr: profile.ErrFinal,
		},
		"final value under the new leaf": {
			base:    "  a:\n    b: { $value: x, $final: true }\n",
			mid:     "",
			root:    "  a: 1\n",
			want:    "",
			wantErr: profile.ErrFinal,
		},
		"final value deep under a null": {
			base:    "  a:\n    b:\n      c: { $value: x, $final: true }\n",
			mid:     "",
			root:    "  a: null\n",
			want:    "",
			wantErr: profile.ErrFinal,
		},
		"scalar replaces a map with its secret": {
			base:    "  a:\n    b: 1\n    pw: { $secret: old }\n",
			mid:     "",
			root:    "  a: 2\n",
			want:    `{"a":2}`,
			wantErr: nil,
		},
		"null removes a map with its secret": {
			base:    "  a:\n    b: 1\n    pw: { $secret: old }\n  k: 1\n",
			mid:     "",
			root:    "  a: null\n",
			want:    `{"k":1}`,
			wantErr: nil,
		},
		"a replaced map does not come back": {
			base:    "  a:\n    b: 1\n",
			mid:     "  a: 2\n",
			root:    "  a:\n    c: 3\n",
			want:    `{"a.c":3}`,
			wantErr: nil,
		},
		"map replaces a scalar": {
			base:    "  a: 1\n",
			mid:     "",
			root:    "  a:\n    b: 2\n",
			want:    `{"a.b":2}`,
			wantErr: nil,
		},
		"null under a scalar keeps the scalar": {
			base:    "  a: 1\n",
			mid:     "",
			root:    "  a:\n    b: null\n",
			want:    `{"a":1}`,
			wantErr: nil,
		},
		"missing path under a path that is also read": {
			base:    "  db:\n    host: h\n",
			mid:     "",
			root:    "  x: '${ [values.db, values.db.missing] }'\n",
			want:    "",
			wantErr: profile.ErrReference,
		},
		"path under a path that is also read": {
			base:    "  db:\n    host: h\n",
			mid:     "",
			root:    "  x: '${ [values.db.host, values.db] }'\n",
			want:    `{"db.host":"h","x":["h",{"host":"h"}]}`,
			wantErr: nil,
		},
		"read of a map whose parts are all removed": {
			base:    "  db:\n    host: h\n",
			mid:     "  db:\n    host: null\n",
			root:    "  x: '${ values.db }'\n",
			want:    "",
			wantErr: profile.ErrReference,
		},
		"read of all of an empty tree": {
			base:    "  a: 1\n",
			mid:     "  a: null\n",
			root:    "  n: '${ len(values) }'\n",
			want:    `{"n":0}`,
			wantErr: nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkMergeCase(t, tc)
		})
	}
}

// checkMergeCase opens the root of tc, which imports base and, when tc has one,
// mid.
func checkMergeCase(t *testing.T, tc mergeCase) {
	t.Helper()

	fx := newOpenFixture(t)
	imports := "[base]"

	createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n"+tc.base)

	if tc.mid != "" {
		imports = "[base, mid]"

		createOpenProfile(t, fx, "mid", "schemaVersion: 1\nvalues:\n"+tc.mid)
	}

	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: "+imports+"\nvalues:\n"+tc.root)

	if tc.wantErr != nil {
		if _, err := openRoot(t, fx); !errors.Is(err, tc.wantErr) {
			t.Fatalf("open error = %v, want %v", err, tc.wantErr)
		}

		return
	}

	_, data := openRef(t, fx)

	got, err := json.Marshal(data.Values)
	if err != nil {
		t.Fatalf("encode the values: %v", err)
	}

	if string(got) != tc.want {
		t.Errorf("values = %s, want %s", got, tc.want)
	}
}

// TestOpenLimitsTheStoredPaths opens a chain of imports. Each profile of the
// chain stores all paths of the first one again, so small documents could else
// take gigabytes of memory.
func TestOpenLimitsTheStoredPaths(t *testing.T) {
	t.Parallel()

	const leaves = 4000

	nested := func(depth int) string {
		var doc strings.Builder

		doc.WriteString("schemaVersion: 1\nvalues:\n")

		for n := range leaves {
			fmt.Fprintf(&doc, "  k%d: %s1%s\n", n, strings.Repeat("{a: ", depth-1), strings.Repeat("}", depth-1))
		}

		return doc.String()
	}

	for name, tc := range map[string]struct {
		depth int
		want  error
	}{
		"paths above the limit": {10, profile.ErrLimit},
		"paths below the limit": {2, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "p0", nested(tc.depth))

			for n := 1; n < profile.MaxOpenDepth; n++ {
				createOpenProfile(t, fx, fmt.Sprintf("p%d", n),
					fmt.Sprintf("schemaVersion: 1\nimports: [p%d]\n", n-1))
			}

			createOpenProfile(t, fx, "root",
				fmt.Sprintf("schemaVersion: 1\nimports: [p%d]\n", profile.MaxOpenDepth-1))

			_, err := openRoot(t, fx)
			if !errors.Is(err, tc.want) {
				t.Fatalf("open error = %v, want %v", err, tc.want)
			}

			if tc.want != nil && !strings.Contains(err.Error(), "500000 paths") {
				t.Errorf("open error = %v, want the limit of the paths", err)
			}
		})
	}
}

// TestOpenLimitsTheTextOfThePaths opens twenty imports whose leaves share one long
// key. Each path is within the limit of a document, but together they take more
// memory than an open can have.
func TestOpenLimitsTheTextOfThePaths(t *testing.T) {
	t.Parallel()

	const (
		imports = 20
		leaves  = 4000
	)

	fx := newOpenFixture(t)
	names := make([]string, 0, imports)

	for i := range imports {
		var doc strings.Builder

		doc.WriteString("schemaVersion: 1\nvalues:\n  " + strings.Repeat("k", 500) + ":\n")

		for n := range leaves {
			fmt.Fprintf(&doc, "    a%d: 1\n", n)
		}

		name := fmt.Sprintf("imp%d", i)
		createOpenProfile(t, fx, name, doc.String())
		names = append(names, name)
	}

	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: ["+strings.Join(names, ", ")+"]\n")

	_, err := openRoot(t, fx)
	if !errors.Is(err, profile.ErrLimit) || !strings.Contains(err.Error(), "33554432 bytes") {
		t.Fatalf("open error = %v, want ErrLimit for the bytes of the paths", err)
	}
}
