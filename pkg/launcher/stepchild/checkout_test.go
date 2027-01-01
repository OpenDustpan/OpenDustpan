package stepchild_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// checkoutInput returns a valid input for a pack that is not valid.
func checkoutInput(dir string) stepchild.CheckoutInput {
	return stepchild.CheckoutInput{
		Commit: strings.Repeat("1", 40), Format: "sha1", PackSHA256: strings.Repeat("2", 64), PackSize: 4,
		Limits: stepchild.DefaultCheckoutLimits(), Millis: 60_000, Directory: dir, Code: "", Outputs: nil,
	}
}

// packFiles returns the files of the descriptors 3 and 4.
func packFiles(t *testing.T) map[uintptr]*os.File {
	t.Helper()

	files := map[uintptr]*os.File{}

	for fd, name := range map[uintptr]string{3: "pack", 4: "spool"} {
		f, err := os.CreateTemp(t.TempDir(), name)
		if err != nil {
			t.Fatalf("make %s: %v", name, err)
		}

		files[fd] = f
	}

	if _, err := files[3].WriteString("PACK"); err != nil {
		t.Fatalf("write the pack: %v", err)
	}

	return files
}

// TestCheckoutInput proves that the child refuses an input that is not valid before it
// touches a file, and that a valid one reaches the check of the pack.
func TestCheckoutInput(t *testing.T) {
	t.Parallel()

	encode := func(change func(in *stepchild.CheckoutInput)) func(dir string) string {
		return func(dir string) string {
			in := checkoutInput(dir)
			change(&in)

			raw, err := stepchild.EncodeCheckout(&in)
			if err != nil {
				t.Errorf("encode: %v", err)
			}

			return string(raw)
		}
	}
	valid := encode(func(*stepchild.CheckoutInput) {})

	for _, tc := range []struct {
		name   string
		input  func(dir string) string
		reason string
	}{
		{"valid", valid, "the source is corrupt"},
		{"empty", func(string) string { return "" }, "decode the document"},
		{"two documents", func(dir string) string { return valid(dir) + "{}" }, "text follows the document"},
		{
			"unknown field", func(dir string) string { return strings.Replace(valid(dir), "{", `{"uid":0,`, 1) },
			"unknown field",
		},
		{"too long", func(dir string) string { return valid(dir) + strings.Repeat(" ", 16<<10) }, "more than 16384 bytes"},
		{"no time", encode(func(in *stepchild.CheckoutInput) { in.Millis = 0 }), "the time is not"},
		{"a negative time", encode(func(in *stepchild.CheckoutInput) { in.Millis = -1 }), "the time is not"},
		{
			"a time above the limit",
			encode(func(in *stepchild.CheckoutInput) { in.Millis = stepchild.MaxCheckout.Milliseconds() + 1 }),
			"the time is not",
		},
		{
			"an output out of the code", encode(func(in *stepchild.CheckoutInput) { in.Outputs = []string{"plan", "../plan"} }),
			"not a clean local path",
		},
		{
			"an output that is not clean", encode(func(in *stepchild.CheckoutInput) { in.Outputs = []string{"a//plan"} }),
			"not a clean local path",
		},
		{
			"a relative directory", encode(func(in *stepchild.CheckoutInput) { in.Directory = "checkout" }),
			"not a clean absolute path",
		},
		{
			"a directory that is not clean", encode(func(in *stepchild.CheckoutInput) { in.Directory += "/../x" }),
			"not a clean absolute path",
		},
		{
			"a code location outside", encode(func(in *stepchild.CheckoutInput) { in.Code = "../x" }),
			"is not a local path",
		},
		{
			"an absolute code location", encode(func(in *stepchild.CheckoutInput) { in.Code = "/etc" }),
			"is not a local path",
		},
		{
			"a limit above the default", encode(func(in *stepchild.CheckoutInput) { in.Limits.Delta++ }),
			"a limit is not",
		},
		{"no limit", encode(func(in *stepchild.CheckoutInput) { in.Limits.Entries = 0 }), "a limit is not"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := &fake{unpacker: nil, hardened: 0, umasks: nil, kills: nil, killErr: nil, files: packFiles(t)}

			got := call(f, nil, tc.input(t.TempDir()), "checkout")
			if got.code != 1 || !strings.Contains(got.stderr, tc.reason) {
				t.Errorf("checkout = %+v, want the code 1 with %q", got, tc.reason)
			}

			if f.hardened != 1 {
				t.Errorf("the child hardened itself %d times, want 1", f.hardened)
			}

			if answered := got.out != ""; answered != (tc.name == "valid") {
				t.Errorf("the answer is %q", got.out)
			}
		})
	}
}

// TestCheckoutArguments proves that the operation has no argument and that a missing
// descriptor is refused.
func TestCheckoutArguments(t *testing.T) {
	t.Parallel()

	f := &fake{unpacker: nil, hardened: 0, umasks: nil, kills: nil, killErr: nil, files: nil}

	if got := call(f, nil, "", "checkout", "/x"); got.code != 1 || f.hardened != 0 {
		t.Errorf("checkout with an argument = %+v, want a refusal of the arguments", got)
	}

	in := checkoutInput(t.TempDir())

	raw, err := stepchild.EncodeCheckout(&in)
	if err != nil {
		t.Fatal(err)
	}

	if got := call(f, nil, string(raw), "checkout"); got.code != 1 || !strings.Contains(got.stderr, "descriptor") {
		t.Errorf("checkout with no descriptor = %+v, want a refusal", got)
	}
}

// TestCheckoutAnswerForm proves what the launcher accepts as an answer.
func TestCheckoutAnswerForm(t *testing.T) {
	t.Parallel()

	long, err := json.Marshal(
		stepchild.CheckoutAnswer{
			Result: "failed",
			Reason: "a\n\u202e\u0085\u2028" + strings.Repeat("é", 2000),
			Notes:  slices.Repeat([]string{"b\n"}, 100),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	got, err := stepchild.ReadCheckoutAnswer(long)
	if err != nil || len(got.Notes) != 52 || got.Notes[51] != "b?" || !strings.HasPrefix(got.Reason, "a????é") ||
		len(got.Reason) > stepchild.MaxCheckoutReason ||
		len(got.Reason) < stepchild.MaxCheckoutReason-1 ||
		!utf8.ValidString(got.Reason) {
		t.Errorf(
			"answer = %d bytes, %v; want one line of at most %d",
			len(got.Reason),
			err,
			stepchild.MaxCheckoutReason,
		)
	}

	spaces := bytes.Repeat([]byte(" "), stepchild.MaxCheckoutAnswer)

	for name, raw := range map[string]string{
		"empty": "", "an unknown result": `{"result":"fine"}`, "no result": `{}`, "an unknown field": `{"result":"ok","a":1}`,
		"two documents": `{"result":"ok"}{"result":"ok"}`, "too long": `{"result":"ok"}` + string(spaces),
	} {
		if got, err := stepchild.ReadCheckoutAnswer([]byte(raw)); !errors.Is(err, stepchild.ErrCheckout) {
			t.Errorf("%s: answer = %+v, %v; want ErrCheckout", name, got, err)
		}
	}
}

// TestRunLimit proves that only the checkout has the long time.
func TestRunLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		args []string
		want time.Duration
	}{
		{nil, stepchild.MaxRun},
		{[]string{"read", "checkout"}, stepchild.MaxRun},
		{[]string{"checkout"}, stepchild.MaxCheckout + stepchild.MaxRun},
	} {
		if got := stepchild.RunLimit(tc.args); got != tc.want {
			t.Errorf("RunLimit(%q) = %s, want %s", tc.args, got, tc.want)
		}
	}
}

// TestWriteCheckoutRefusesALink proves that the files never go to the target of a link.
func TestWriteCheckoutRefusesALink(t *testing.T) {
	t.Parallel()

	link := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatalf("make the link: %v", err)
	}

	in, files := checkoutInput(link), packFiles(t)

	_, err := stepchild.WriteCheckout(t.Context(), &in, files[3], files[4])
	if err == nil || !strings.Contains(err.Error(), "open the directory") {
		t.Errorf("checkout in a link = %v, want a refusal of the directory", err)
	}
}

// TestCheckoutChildEndsItself proves that the child has a time limit of its own. The hash
// of the pack, a file with a hole of 512 MiB, takes much longer than one millisecond.
func TestCheckoutChildEndsItself(t *testing.T) {
	t.Parallel()

	in, files := checkoutInput(t.TempDir()), packFiles(t)
	in.Millis, in.PackSize = 1, 512<<20

	if err := files[3].Truncate(in.PackSize); err != nil {
		t.Fatalf("make the pack: %v", err)
	}

	raw, err := stepchild.EncodeCheckout(&in)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	f := &fake{unpacker: nil, hardened: 0, umasks: nil, kills: nil, killErr: nil, files: files}
	if got := call(f, nil, string(raw), "checkout"); !strings.Contains(got.out, "context deadline exceeded") {
		t.Errorf("answer = %q, want the end of the time", got.out)
	}
}
