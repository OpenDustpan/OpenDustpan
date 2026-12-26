package outputsdigest_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsdigest"
)

func key() []byte { return bytes.Repeat([]byte{7}, outputsdigest.MinKeyBytes) }

func unit() outputsdigest.Unit {
	return outputsdigest.Unit{NamespaceID: "ns-1", Tool: "opentofu", UnitID: "ws-1"}
}

func output(name, value string) outputsdigest.Output {
	return outputsdigest.Output{Name: name, Secret: false, Type: nil, Value: []byte(value)}
}

func mustNew(t *testing.T, k []byte, u outputsdigest.Unit, outputs ...outputsdigest.Output) outputsdigest.Digest {
	t.Helper()

	d, err := outputsdigest.New(k, u, outputs)
	if err != nil {
		t.Fatal(err)
	}

	return d
}

func TestEqualOutputsHaveOneDigest(t *testing.T) {
	t.Parallel()

	typed := outputsdigest.Output{
		Name:   "net",
		Secret: false,
		Type:   []byte(`["object",{"a":"string"}]`),
		Value:  []byte(`{"a":"x","b":1}`),
	}
	spaced := outputsdigest.Output{
		Name:   "net",
		Secret: false,
		Type:   []byte(`[ "object", {"a": "string"} ]`),
		Value:  []byte("{\"b\": 1,\n \"a\": \"\\u0078\"}"),
	}

	a := mustNew(t, key(), unit(), output("ip", `"10.0.0.1"`), typed)
	b := mustNew(t, key(), unit(), spaced, output("ip", ` "10.0.0.1" `))

	if !a.Unchanged(b) || !b.Unchanged(a) {
		t.Fatal("the order, the white space and the order of members changed the digest")
	}

	if none := mustNew(t, key(), unit()); !none.Unchanged(mustNew(t, key(), unit())) {
		t.Fatal("two states with no output differ")
	}
}

func TestEachInputChangesTheDigest(t *testing.T) {
	t.Parallel()

	base := mustNew(t, key(), unit(), output("ip", `"1"`))
	secret := output("ip", `"1"`)
	secret.Secret = true
	typed := output("ip", `"1"`)
	typed.Type = []byte(`"string"`)

	otherKey := key()
	otherKey[0]++

	with := func(edit func(*outputsdigest.Unit)) outputsdigest.Unit {
		u := unit()
		edit(&u)

		return u
	}

	for name, d := range map[string]outputsdigest.Digest{
		"value":       mustNew(t, key(), unit(), output("ip", `"2"`)),
		"value kind":  mustNew(t, key(), unit(), output("ip", `1`)),
		"name":        mustNew(t, key(), unit(), output("ip2", `"1"`)),
		"secret mark": mustNew(t, key(), unit(), secret),
		"type":        mustNew(t, key(), unit(), typed),
		"new output":  mustNew(t, key(), unit(), output("ip", `"1"`), output("z", `null`)),
		"no output":   mustNew(t, key(), unit()),
		"key":         mustNew(t, otherKey, unit(), output("ip", `"1"`)),
		"namespace":   mustNew(t, key(), with(func(u *outputsdigest.Unit) { u.NamespaceID = "ns-2" }), output("ip", `"1"`)),
		"tool":        mustNew(t, key(), with(func(u *outputsdigest.Unit) { u.Tool = "pulumi" }), output("ip", `"1"`)),
		"unit":        mustNew(t, key(), with(func(u *outputsdigest.Unit) { u.UnitID = "ws-2" }), output("ip", `"1"`)),
		"moved bytes": mustNew(
			t, key(), with(func(u *outputsdigest.Unit) { u.NamespaceID, u.Tool = "ns-1o", "pentofu" }), output("ip", `"1"`),
		),
	} {
		if d.Unchanged(base) {
			t.Errorf("a change of the %s keeps the digest", name)
		}
	}
}

func TestLargeNumbersKeepTheirText(t *testing.T) {
	t.Parallel()

	// Both numbers round to one float64.
	a := mustNew(t, key(), unit(), output("n", `9007199254740992`))
	if a.Unchanged(mustNew(t, key(), unit(), output("n", `9007199254740993`))) {
		t.Fatal("two integers that round to one float have one digest")
	}

	f := mustNew(t, key(), unit(), output("n", `0.1`))
	if f.Unchanged(mustNew(t, key(), unit(), output("n", `0.1000000000000000001`))) {
		t.Fatal("two numbers that round to one float have one digest")
	}
}

func TestUnknownDigestCountsAsAChange(t *testing.T) {
	t.Parallel()

	var zero outputsdigest.Digest

	d := mustNew(t, key(), unit())
	if zero.Unchanged(zero) || d.Unchanged(zero) || zero.Unchanged(d) {
		t.Fatal("a digest that is not known counts as unchanged")
	}

	if zero.Bytes() != nil {
		t.Fatal("the zero digest has stored bytes")
	}
}

func TestParse(t *testing.T) {
	t.Parallel()

	d := mustNew(t, key(), unit(), output("ip", `"1"`))

	got, err := outputsdigest.Parse(d.Bytes())
	if err != nil || !got.Unchanged(d) {
		t.Fatalf("Parse(Bytes()) = %v, %v, want the same digest", got, err)
	}

	empty, err := outputsdigest.Parse(nil)
	if err != nil || empty.Unchanged(empty) {
		t.Fatalf("Parse(nil) = %v, want a digest that is not known", err)
	}

	for _, n := range []int{1, 31, 33} {
		if _, err = outputsdigest.Parse(make([]byte, n)); !errors.Is(err, outputsdigest.ErrInvalid) {
			t.Errorf("Parse(%d bytes) = %v, want ErrInvalid", n, err)
		}
	}
}

func TestHostileInput(t *testing.T) {
	t.Parallel()

	const leak = "hunter2"

	many := make([]outputsdigest.Output, outputsdigest.MaxOutputs+1)
	for i := range many {
		many[i] = output(fmt.Sprintf("o%d", i), `1`)
	}

	badType := output("a", `1`)
	badType.Type = []byte(`{`)

	cases := map[string]struct {
		key     []byte
		unit    outputsdigest.Unit
		outputs []outputsdigest.Output
		want    error
	}{
		"no key":    {key: nil, unit: unit(), outputs: nil, want: outputsdigest.ErrInvalid},
		"short key": {key: key()[1:], unit: unit(), outputs: nil, want: outputsdigest.ErrInvalid},
		"no namespace": {
			key:  key(),
			unit: outputsdigest.Unit{NamespaceID: "", Tool: "t", UnitID: "u"}, outputs: nil,
			want: outputsdigest.ErrInvalid,
		},
		"no tool": {
			key:  key(),
			unit: outputsdigest.Unit{NamespaceID: "n", Tool: "", UnitID: "u"}, outputs: nil,
			want: outputsdigest.ErrInvalid,
		},
		"no unit": {
			key:  key(),
			unit: outputsdigest.Unit{NamespaceID: "n", Tool: "t", UnitID: ""}, outputs: nil,
			want: outputsdigest.ErrInvalid,
		},
		"no name": {
			key:     key(),
			unit:    unit(),
			outputs: []outputsdigest.Output{output("", `1`)},
			want:    outputsdigest.ErrInvalid,
		},
		"name not text": {
			key:     key(),
			unit:    unit(),
			outputs: []outputsdigest.Output{output("\xff", `1`)},
			want:    outputsdigest.ErrInvalid,
		},
		"name twice": {
			key: key(), unit: unit(), outputs: []outputsdigest.Output{output("a", `1`), output("a", `2`)},
			want: outputsdigest.ErrInvalid,
		},
		"no value": {
			key:     key(),
			unit:    unit(),
			outputs: []outputsdigest.Output{output("a", ``)},
			want:    outputsdigest.ErrInvalid,
		},
		"not JSON": {
			key:     key(),
			unit:    unit(),
			outputs: []outputsdigest.Output{output("a", leak)},
			want:    outputsdigest.ErrInvalid,
		},
		"two values": {
			key:     key(),
			unit:    unit(),
			outputs: []outputsdigest.Output{output("a", `"`+leak+`" 2`)},
			want:    outputsdigest.ErrInvalid,
		},
		"member twice": {
			key: key(), unit: unit(), outputs: []outputsdigest.Output{output("a", `{"`+leak+`":1,"`+leak+`":2}`)},
			want: outputsdigest.ErrInvalid,
		},
		"value not text": {
			key:     key(),
			unit:    unit(),
			outputs: []outputsdigest.Output{output("a", "\"\xff\"")},
			want:    outputsdigest.ErrInvalid,
		},
		"type not JSON": {
			key:     key(),
			unit:    unit(),
			outputs: []outputsdigest.Output{badType},
			want:    outputsdigest.ErrInvalid,
		},
		"too deep": {
			key:  key(),
			unit: unit(),
			outputs: []outputsdigest.Output{
				output("a", nested(outputsdigest.MaxDepth+1)),
			},
			want: outputsdigest.ErrTooLarge,
		},
		"too deep and not closed": {
			key: key(), unit: unit(), outputs: []outputsdigest.Output{output("a", strings.Repeat("[", 1<<20))},
			want: outputsdigest.ErrTooLarge,
		},
		"too many outputs": {key: key(), unit: unit(), outputs: many, want: outputsdigest.ErrTooLarge},
		"too many bytes": {
			key: key(), unit: unit(),
			outputs: []outputsdigest.Output{output(strings.Repeat("a", outputsdigest.MaxTotalBytes), `1`)},
			want:    outputsdigest.ErrTooLarge,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d, err := outputsdigest.New(tc.key, tc.unit, tc.outputs)
			if !errors.Is(err, tc.want) || d.Bytes() != nil {
				t.Fatalf("New() = %v, want %v and no digest", err, tc.want)
			}

			if strings.Contains(err.Error(), leak) {
				t.Fatal("the error holds a part of an output")
			}
		})
	}
}

func TestNothingIsPrinted(t *testing.T) {
	t.Parallel()

	type exported struct{ Field any }

	for want, v := range map[string]any{
		"[outputs digest]": mustNew(t, key(), unit()),
		"[output]":         output("name", `"secret"`),
	} {
		for _, form := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%o", "%c", "%U"} {
			if got := fmt.Sprintf(form, v); got != want {
				t.Errorf("Sprintf(%s) = %q, want %q", form, got, want)
			}
		}

		if got := fmt.Sprintf("%+v", exported{Field: v}); got != "{Field:"+want+"}" {
			t.Errorf("Sprintf of a struct = %q", got)
		}
	}
}

func TestJSONAndEqualityGiveNothing(t *testing.T) {
	t.Parallel()

	d := mustNew(t, key(), unit())
	for want, v := range map[string]any{`"[outputs digest]"`: d, `"[output]"`: output("name", `"secret"`)} {
		if got, err := json.Marshal(map[string]any{"v": v}); err != nil || string(got) != `{"v":`+want+`}` {
			t.Errorf("Marshal() = %s, %v, want %s", got, err, want)
		}
	}

	// An == of two digests is not a comparison in constant time.
	if reflect.TypeOf(d).Comparable() {
		t.Error("the digest is comparable with ==")
	}
}

// TestFormatIsFixed pins the input form. A stored digest of an older form would
// make each unit look changed once, so a new form needs a new domain.
func TestFormatIsFixed(t *testing.T) {
	t.Parallel()

	secret := outputsdigest.Output{
		Name: "db", Secret: true, Type: []byte(`"string"`), Value: []byte(`{"z":1,"a":"x"}`),
	}
	got := hex.EncodeToString(mustNew(t, key(), unit(), secret, output("ip", `"1"`)).Bytes())

	const want = "b5add2c610acceb871601630514aa9c3e602fe7f0ef4e33a836f891862be8d7e"
	if got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
}

func TestInputAndStoredBytesStay(t *testing.T) {
	t.Parallel()

	outputs := []outputsdigest.Output{output("z", `{"b":1,"a":2}`), output("a", `1`)}
	d := mustNew(t, key(), unit(), outputs...)

	if outputs[0].Name != "z" || string(outputs[0].Value) != `{"b":1,"a":2}` {
		t.Fatal("New changed its input")
	}

	stored := d.Bytes()
	for i := range stored {
		stored[i]++
	}

	if bytes.Equal(d.Bytes(), stored) {
		t.Fatal("a write into the stored bytes changed the digest")
	}
}

func TestLimitsAreInclusive(t *testing.T) {
	t.Parallel()

	most := make([]outputsdigest.Output, outputsdigest.MaxOutputs)
	for i := range most {
		most[i] = output(fmt.Sprintf("o%d", i), `1`)
	}

	mustNew(t, key(), unit(), most...)
	mustNew(t, key(), unit(), output("deep", nested(outputsdigest.MaxDepth)))
}

// nested returns an object with depth levels.
func nested(depth int) string {
	return strings.Repeat(`{"b":1,"a":`, depth-1) + `{}` + strings.Repeat(`}`, depth-1)
}
