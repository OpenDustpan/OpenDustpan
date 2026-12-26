package backup

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestCheckNamespaceName sends hostile names straight to the check of the
// namespaces table. Each refusal is ErrCorrupt, is short and holds no line
// break.
func TestCheckNamespaceName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		value any
		ok    bool
	}{
		{name: "a name", value: "acme", ok: true},
		{name: "a name with each allowed sign", value: "Acme-1_b.c", ok: true},
		{name: "the longest name", value: strings.Repeat("a", namespace.MaxNameLength), ok: true},
		{name: "a name that is too long", value: strings.Repeat("a", namespace.MaxNameLength+1), ok: false},
		{name: "a name of 200000 bytes", value: strings.Repeat("a", 200_000), ok: false},
		{name: "no name", value: "", ok: false},
		{name: "a line break", value: "acme\nroot", ok: false},
		{name: "a carriage return", value: "acme\rroot", ok: false},
		{name: "an escape sequence", value: "acme\x1b[2J", ok: false},
		{name: "a zero byte", value: "acme\x00", ok: false},
		{name: "a right-to-left override", value: "acme" + string(rune(0x202e)), ok: false},
		{name: "the scope of the server", value: "@server", ok: false},
		{name: "a parent directory", value: "../acme", ok: false},
		{name: "a slash", value: "acme/root", ok: false},
		{name: "a space", value: "acme root", ok: false},
		{name: "text that is not UTF-8", value: "acme\xff", ok: false},
		{name: "null", value: nil, ok: false},
		{name: "a number", value: int64(7), ok: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkPortableValue(portTableNamespaces, "name", tc.value)
			if tc.ok != (err == nil) {
				t.Fatalf("check = %v, want no error %t", err, tc.ok)
			}

			if err != nil {
				checkNameRefusal(t, err)
			}
		})
	}
}

// checkNameRefusal checks that err is the refusal of a name, in one short line.
func checkNameRefusal(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, ErrCorrupt) || !errors.Is(err, namespace.ErrInvalidName) {
		t.Errorf("check = %v, want ErrCorrupt and namespace.ErrInvalidName", err)
	}

	const longest = 1000
	if text := err.Error(); len(text) > longest || strings.ContainsAny(text, "\r\n\x00\x1b") {
		t.Errorf("error text = %.200q with %d bytes, want one short line", text, len(text))
	}
}
