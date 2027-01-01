package tofuplan

import "testing"

// TestMaskAddressReadsEscapes masks texts in the source of an address: a mask covers each
// escape completely, and a sequence that is no escape stays as it is.
func TestMaskAddressReadsEscapes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ text, address, want string }{
		{"pass$", `r.a["pass$${x"]`, `r.a["[masked]{x"]`},
		{"$${a", `r.a["$$${a"]`, `r.a["[masked]"]`},
		{"%{ab", `r.a["%%{ab"]`, `r.a["[masked]"]`},
		{`a\nb`, `r.a["a\\nb"]`, `r.a["[masked]"]`},
		{`a\nb`, `r.a["a\nb"]`, `r.a["a\nb"]`},
		{"éé", `r.a["x\u00e9\u00e9y"]`, `r.a["x[masked]y"]`},
		{"new\u1c89", `r.a["new\u1c89"]`, `r.a["[masked]"]`},
		{"new\u1c89", "r.a[\"new\u1c89\"]", `r.a["[masked]"]`},
		{"text", `text\`, `[masked]\`},
		{"text", `text\u12`, `[masked]\u12`},
		{"text", `\uzzzztext`, `\uzzzz[masked]`},
		{"text", `\Uffffffff\qtext`, `\Uffffffff\q[masked]`},
	} {
		m := newTextMarker([][]byte{[]byte(tc.text)}, func() error { return nil })

		if got, err := m.maskAddress(tc.address); err != nil || got != tc.want {
			t.Errorf("maskAddress(%s) of %q = %s, %v, want %s", tc.address, tc.text, got, err, tc.want)
		}
	}
}
