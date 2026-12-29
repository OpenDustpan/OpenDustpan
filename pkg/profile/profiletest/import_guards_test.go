package profiletest_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestOpenReadsThePinnedRevision opens a root whose import names a revision.
// The open must read that revision, not the newest one.
func TestOpenReadsThePinnedRevision(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		item string
		want string
	}{
		"no pin":              {"base", "new"},
		"the tag latest":      {"base@latest", "new"},
		"a number":            {"base@1", "old"},
		"a number in a map":   {"{ profile: base, at: 1 }", "old"},
		"two pins, last wins": {"base@2, base@1", "old"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  v: old\n")
			storeOpenRevision(t, fx, "base", "schemaVersion: 1\nvalues:\n  v: new\n")
			createOpenProfile(t, fx, "root", "schemaVersion: 1\nvalues:\n  x: 1\n")
			storeOpenRevision(t, fx, "root",
				"schemaVersion: 1\nimports: ["+tc.item+"]\nvalues:\n  x: 1\n", "base")

			_, data := openRef(t, fx)

			if got := data.Values["v"]; got != tc.want {
				t.Errorf("values[v] = %v, want %s", got, tc.want)
			}
		})
	}
}

// TestOpenRefusesAnImportThatItCannotRead opens a root whose import names a
// revision that does not exist, or asks for no merge. The open must fail: a
// silent use of another revision or a merge would give a wrong value.
func TestOpenRefusesAnImportThatItCannotRead(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		item string
		want error
	}{
		"unknown number": {"base@9", profile.ErrNotFound},
		"unknown tag":    {"base@stable", profile.ErrNotFound},
		"no merge":       {"{ profile: base, merge: false }", profile.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  v: old\n")
			createOpenProfile(t, fx, "root", "schemaVersion: 1\nvalues:\n  x: 1\n")
			storeOpenRevision(t, fx, "root",
				"schemaVersion: 1\nimports: ["+tc.item+"]\nvalues:\n  x: 1\n", "base")

			if _, err := openRoot(t, fx); !errors.Is(err, tc.want) {
				t.Errorf("open error = %v, want %v", err, tc.want)
			}

			wantNoSession(t, fx)
		})
	}
}

// TestSaveRefusesAnImportWithNoMerge saves a document that the open cannot
// run. The save must refuse it and name the import, so that no profile saves
// and then never opens.
func TestSaveRefusesAnImportWithNoMerge(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  v: old\n")
	createOpenProfile(t, fx, "merged",
		"schemaVersion: 1\nimports: [{ profile: base, merge: true }]\nvalues:\n  x: 1\n")
	createOpenProfile(t, fx, "upper",
		"schemaVersion: 1\nimports: [{ profile: base, merge: True }]\nvalues:\n  x: 1\n")

	for _, value := range []string{"false", "no", "~", "[]", "\"\""} {
		_, _, err := fx.svc.Create(t.Context(), openActor("admin"), fx.ns, profile.NewProfile{
			Name: "root", Reason: "",
			Document: []byte("schemaVersion: 1\nimports: [{ profile: base, merge: " + value + " }]\n"),
		})
		if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), "the import base has merge: false") {
			t.Errorf("merge: %s: create = %v, want ErrInvalid that names the import", value, err)
		}
	}
}

// TestOpenNullOfAnImportRemoves opens a root whose second import holds a null
// for a value of the first one. The value must be gone.
func TestOpenNullOfAnImportRemoves(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "first", "schemaVersion: 1\nvalues:\n  gone: x\n  kept: y\n")
	createOpenProfile(t, fx, "second", "schemaVersion: 1\nvalues:\n  gone: null\n")
	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [first, second]\nvalues:\n  x: 1\n")

	_, data := openRef(t, fx)

	if _, ok := data.Values["gone"]; ok || data.Values["kept"] != "y" {
		t.Errorf("values = %v, want kept and no gone", data.Values)
	}
}

// TestOpenRefusesANullInAComputedMap opens a root that removes a part of a
// computed map. The value must not stay in the answer with no notice.
func TestOpenRefusesANullInAComputedMap(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "first", docWithSecret()+"  m: ${values.db}\n")
	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [first]\nvalues:\n  m: { password: null }\n")

	if _, err := openRoot(t, fx); !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), "m.password") {
		t.Errorf("open = %v, want ErrInvalid that names the path", err)
	}

	wantNoSession(t, fx)
}

// TestOpenFinalNullReachedTwice reaches one final null through two imports.
func TestOpenFinalNullReachedTwice(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"null", "'${ nil }'"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  f: { $value: "+value+", $final: true }\n")
			createOpenProfile(t, fx, "left", "schemaVersion: 1\nimports: [base]\nvalues:\n  l: 1\n")
			createOpenProfile(t, fx, "right", "schemaVersion: 1\nimports: [base]\nvalues:\n  r: 1\n")
			createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [left, right]\nvalues:\n  x: 1\n")

			if _, err := openRoot(t, fx); err != nil {
				t.Errorf("open = %v, want no error", err)
			}
		})
	}
}

// TestOpenFinalReachedTwice opens a root that reaches one final value through
// two imports. The value does not replace itself, so the open works.
func TestOpenFinalReachedTwice(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  f: { $value: x, $final: true }\n")
	createOpenProfile(t, fx, "left", "schemaVersion: 1\nimports: [base]\nvalues:\n  l: 1\n")
	createOpenProfile(t, fx, "right", "schemaVersion: 1\nimports: [base]\nvalues:\n  r: 1\n")
	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [left, right]\nvalues:\n  x: 1\n")

	_, data := openRef(t, fx)

	if data.Values["f"] != "x" {
		t.Errorf("values = %v, want f = x", data.Values)
	}
}

// TestOpenFinalOfAnotherRevision imports two revisions of one profile, each with
// its own final value. The second value must not replace the first one: only the
// same leaf of the same revision is the same source.
func TestOpenFinalOfAnotherRevision(t *testing.T) {
	t.Parallel()

	for name, second := range map[string]string{"a value": "new", "a null": "null"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  f: { $value: old, $final: true }\n")
			storeOpenRevision(t, fx, "base",
				"schemaVersion: 1\nvalues:\n  f: { $value: "+second+", $final: true }\n")
			createOpenProfile(t, fx, "root", "schemaVersion: 1\nvalues:\n  x: 1\n")
			storeOpenRevision(t, fx, "root",
				"schemaVersion: 1\nimports: [base@1, base@2]\nvalues:\n  x: 1\n", "base")

			if _, err := openRoot(t, fx); !errors.Is(err, profile.ErrFinal) {
				t.Errorf("open = %v, want ErrFinal", err)
			}
		})
	}
}

// TestOpenRemovedPathIsNotAValue asks for a path that a null removed, and reads
// it in an expression. Both must fail: a removed path is not a null value.
func TestOpenRemovedPathIsNotAValue(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		own   string
		paths []string
	}{
		"asked path":     {own: "  x: 1\n", paths: []string{"gone"}},
		"expression":     {own: "  x: ${values.gone}\n", paths: nil},
		"in a long text": {own: "  x: a-${values.gone}\n", paths: nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "first", "schemaVersion: 1\nvalues:\n  gone: x\n")
			createOpenProfile(t, fx, "root",
				"schemaVersion: 1\nimports: [first]\nvalues:\n  gone: null\n"+tc.own)

			opened, err := openAs(t, fx, "admin", openSpec{
				ref: profile.RefByName("root"), paths: tc.paths, consumer: profile.OpenConsumerAPI, duration: 0,
			})
			if err == nil || opened.SessionID != "" {
				t.Errorf("open = %+v, %v, want an error", opened, err)
			}
		})
	}
}
