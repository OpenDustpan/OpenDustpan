package profile

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestDigestTellsNodesApart gives pairs of texts that look the same when a tag has no
// length, or when each null counts as empty.
func TestDigestTellsNodesApart(t *testing.T) {
	t.Parallel()

	sum := func(source string) digest {
		head, err := decodeHead([]byte(source))
		if err != nil {
			t.Fatalf("decodeHead(%q): %v", source, err)
		}

		return newDigests(false).of(head.Content[0])
	}

	for _, pair := range [][2]string{
		{"a: !!null evil\n", "a: null\n"},
		{"a: !!null 'x'\n", "a: !!null 'y'\n"},
		{"a: !<x%0Ay> z\n", "a: !<x> z\n"},
		{"a: !<x%20y> z\n", "a: !<x> 'y z'\n"},
		{"a: 'null'\n", "a: ''\n"},
		{"a: '1'\n", "a: 1\n"},
		{"a: [x, y]\n", "a: [[x, y]]\n"},
		{"a: 1\nb: 2\n", "b: 2\na: 1\n"},
		{"null: x\n", "NULL: x\n"},
		{"a: { ~: x }\n", "a: { null: x }\n"},
		{"null: x\nNULL: y\n", "NULL: x\nnull: y\n"},
	} {
		if sum(pair[0]) == sum(pair[1]) {
			t.Errorf("%q and %q have one digest", pair[0], pair[1])
		}
	}

	for _, pair := range [][2]string{
		{"a: ~\nb: null\nc:\n", "a: null\nb:\nc: NULL\n"},
		{"a: x # beside\n", "# over\n'a': \"x\"\n"},
	} {
		if sum(pair[0]) != sum(pair[1]) {
			t.Errorf("%q and %q have two digests", pair[0], pair[1])
		}
	}

	if sum("a: 1\n") == newDigests(false).of(nil) {
		t.Error("a node has the digest of no node")
	}
}

// keyForms are texts of keys. Some of them give one key for a reader.
func keyForms() []string {
	return []string{
		"null",
		"Null",
		"NULL",
		"~",
		"'null'",
		"'~'",
		"1",
		"0x1",
		"01",
		"1.0",
		"0.0",
		"-0.0",
		"010",
		"8",
		"1.1",
		"1.10",
		"'1'",
		"true",
		"True",
		"TRUE",
		"'true'",
		"yes",
		"a",
		"'a'",
		"A",
		"!!str a",
		"!!str 1", "!!null x",
	}
}

// TestKeysOfValuesKeepTheirText writes keys that are one number into a map of values,
// where each key is a path.
func TestKeysOfValuesKeepTheirText(t *testing.T) {
	t.Parallel()

	entries := parsed(t, "values:\n  a: { 1.1: x, 1.10: x, 1: x, 1.0: x, 010: x, 8: x }\n").Entries()
	if len(entries) != 6 {
		t.Errorf("%d entries, want 6: %+v", len(entries), entries)
	}
}

// TestNoKeyReplacesAnother puts each pair of key forms into a map at each place that an
// open reads as one value. The parser refuses the pair, or the value holds both keys.
func TestNoKeyReplacesAnother(t *testing.T) {
	t.Parallel()

	refused := 0

	for _, a := range keyForms() {
		for _, b := range keyForms() {
			for _, place := range []string{"{ $value: { %s: 1, %s: 2 } }", "[ { %s: 1, %s: 2 } ]"} {
				switch n := keysIn(t, fmt.Sprintf(place, a, b)); n {
				case 0:
					refused++
				case pairSize:
				default:
					t.Errorf("the keys %s and %s give %d keys, want 2 or a refusal", a, b, n)
				}
			}
		}
	}

	if all := 2 * len(keyForms()) * len(keyForms()); refused == 0 || refused == all {
		t.Errorf("the parser refused %d of %d maps", refused, all)
	}
}

// keysIn returns the number of keys that an open sees in the map of text, or 0 when the
// parser refuses it.
func keysIn(t *testing.T, text string) int {
	t.Helper()

	d, err := ParseDocument([]byte("schemaVersion: 1\nvalues:\n  m: " + text + "\n"))
	if errors.Is(err, ErrInvalid) {
		return 0
	}

	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}

	value := d.Entries()[0].Value
	if list, ok := value.([]any); ok {
		value = list[0]
	}

	return reflect.ValueOf(value).Len()
}

// TestDigestTellsKeysApartAsTheReaderDoes compares each pair of forms of a key. Two
// forms can share a digest only when the reader of the values gives them one path.
func TestDigestTellsKeysApartAsTheReaderDoes(t *testing.T) {
	t.Parallel()

	keys := keyForms()
	path := func(key string) string {
		entries := parsed(t, "values:\n  "+key+": x\n").Entries()
		if len(entries) != 1 {
			t.Fatalf("the key %s gives %d entries, want 1", key, len(entries))
		}

		return entries[0].Path
	}

	for _, a := range keys {
		for _, b := range keys {
			one, two := parsed(t, "values:\n  "+a+": x\n"), parsed(t, "values:\n  "+b+": x\n")

			same := newDigests(false).of(one.root) == newDigests(false).of(two.root)
			if same && path(a) != path(b) {
				t.Errorf("the keys %s and %s have one digest and the paths %q and %q", a, b, path(a), path(b))
			}
		}
	}
}

// TestDigestIsComputedOnce changes a node after its digest. The digest that the walk of
// its parent kept is the answer.
func TestDigestIsComputedOnce(t *testing.T) {
	t.Parallel()

	doc := parsed(t, "values:\n  a: x\n")
	sums, child := newDigests(false), doc.nodeAt([]string{"a"})

	if child == nil {
		t.Fatal("the document has no node at a")
	}

	sums.of(doc.root)

	want := newDigests(false).of(child)
	child.Value = "y"

	if sums.of(child) != want {
		t.Error("the digest of a child is computed again")
	}
}

// TestPathHasALimit writes paths of the longest length and of one byte more, with one key
// and with keys in each other.
func TestPathHasALimit(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("k", MaxPathBytes)
	half := long[:MaxPathBytes/2]

	for text, want := range map[string]error{
		long + ": 1": nil, long + "k: 1": ErrLimit,
		half + ": { " + half[1:] + ": 1 }": nil, half + ": { " + half + ": 1 }": ErrLimit,
	} {
		_, err := ParseDocument([]byte("schemaVersion: 1\nvalues:\n  " + text + "\n"))
		if !errors.Is(err, want) {
			t.Errorf("a line of %d bytes: %v, want %v", len(text), err, want)
		}

		if err != nil && (!strings.Contains(err.Error(), `"`+long[:40]+`"`) || strings.Contains(err.Error(), half)) {
			t.Errorf("error %v, want the first 40 characters of the path", err)
		}
	}
}

// TestIndexFindsTheSameNodes compares a path in a large map with the search of the map.
func TestIndexFindsTheSameNodes(t *testing.T) {
	t.Parallel()

	var sb strings.Builder

	sb.WriteString("schemaVersion: 1\nvalues:\n")

	for i := range minIndexed {
		fmt.Fprintf(&sb, "  k%d: { a: %d, e: { $value: 1 } }\n", i, i)
	}

	doc, err := ParseDocument([]byte(sb.String()))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}

	if len(doc.index) != 1 {
		t.Fatalf("%d maps have an index, want 1", len(doc.index))
	}

	bare := *doc
	bare.index = nil

	for _, p := range [][]string{{}, {"k3"}, {"k3", "a"}, {"k3", "a", "b"}, {"k3", "e", "x"}, {"none"}, {"none", "x"}} {
		n, depth := doc.resolve(p)
		if want, wantDepth := bare.resolve(p); n != want || depth != wantDepth {
			t.Errorf("%v: node %p at depth %d, want %p at %d", p, n, depth, want, wantDepth)
		}
	}
}

// TestCompareOfALargeDocument compares documents near the limits. Each one took from 3
// to 80 seconds when a compare wrote each node again for each read, and takes less than
// 0.1 seconds now. The test asserts no time, because a loaded computer is slow.
func TestCompareOfALargeDocument(t *testing.T) {
	t.Parallel()

	repeat := func(n int, format string) string {
		var sb strings.Builder
		for i := range n {
			fmt.Fprintf(&sb, format, i)
		}

		return sb.String()
	}
	list := func(bytes int) string { return "[" + strings.Repeat("1,", bytes/2) + "1]" }
	rotator := func(read string) string {
		return "rotators:\n  r:\n    use: x/y\n    in:\n" + read
	}

	leaves, reads := repeat(4000, "    k%d: 1\n"), repeat(4000, "    - ${ values.a.k%d }\n")
	nested := strings.Repeat("{ a: ", 28) + list(200_000) + strings.Repeat(" }", 28)

	var levels strings.Builder
	for i := range 29 {
		levels.WriteString("    - ${ values.n" + strings.Repeat(".a", i) + " }\n")
	}

	for name, docs := range map[string][2]string{
		"a list before many leaves": {
			"values:\n  a: { $value: " + list(20_000) + " }\n", rotator(reads) + "values:\n  a:\n" + leaves,
		},
		"nested maps": {rotator(levels.String()), rotator(levels.String()) + "values:\n  n: " + nested + "\n"},
		"many reads into one map": {
			rotator(repeat(8000, "    - ${ values.a.k1%03d }\n")), "values:\n  a:\n" + repeat(14_000, "    k%d: {}\n"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			before, after := parsed(t, docs[0]), parsed(t, docs[1])

			got := RoutingChanges(before, after, func(source string) ([][]string, error) {
				return [][]string{strings.Split(strings.TrimSpace(source), ".")[1:]}, nil
			})
			if len(got) == 0 {
				t.Error("no changes, want some")
			}
		})
	}
}

func parsed(t *testing.T, text string) *Document {
	t.Helper()

	doc, err := ParseDocument([]byte("schemaVersion: 1\n" + text))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}

	return doc
}
