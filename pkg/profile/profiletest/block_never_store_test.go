package profiletest_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestBlockNeverStoreIsRefused sends each document to a create and to a save. No
// open reads the key on a block, so a save must not accept it.
func TestBlockNeverStoreIsRefused(t *testing.T) {
	t.Parallel()

	const notYet = ".neverStore is not supported on this block yet"

	for name, tc := range map[string]struct{ doc, want string }{
		"a provider":           {"providers: { v: { use: login/vault, neverStore: true } }", "providers.v" + notYet},
		"a rotator":            {"rotators: { r: { use: rotate/key, neverStore: true } }", "rotators.r" + notYet},
		"the second block":     {"providers: { a: { use: x/y }, b: { use: x/y, neverStore: true } }", "providers.b" + notYet},
		"false":                {"providers: { v: { use: login/vault, neverStore: false } }", "providers.v" + notYet},
		"text":                 {`providers: { v: { use: login/vault, neverStore: "yes" } }`, "providers.v" + notYet},
		"null":                 {"providers: { v: { use: login/vault, neverStore: null } }", "providers.v" + notYet},
		"a key in quotes":      {`providers: { v: { use: login/vault, "never\x53tore": true } }`, "providers.v" + notYet},
		"a line end in a name": {`rotators: { "a\nb": { use: rotate/key, neverStore: true } }`, `rotators."a\nb"` + notYet},
		"no key":               {"providers: { v: { use: login/vault } }\nrotators: { r: { use: rotate/key } }", ""},
		"an input of a block":  {"providers: { v: { use: login/vault, with: { neverStore: true } } }", ""},
		"a value":              {"values: { neverStore: true, k: { $secret: abc, $neverStore: true } }", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, doc := newFixture(t), "schemaVersion: 1\n"+tc.doc+"\n"

			_, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput("blocks", doc, ""))
			checkUnitOutputsError(t, "create", err, tc.want)

			p := f.create(t)
			_, _, err = f.svc.Save(t.Context(), actor("admin"), f.target(profile.RefByID(p.ID)),
				profile.Change{Base: 1, Document: []byte(doc), Reason: ""})
			checkUnitOutputsError(t, "save", err, tc.want)
		})
	}
}

// TestStoredTextThatBreaksARule starts with a revision that a create refuses, as a
// server without the rule stored it. A read works, a save can correct the text, and a
// rollback cannot bring it back. The refusal of the rollback names no part of it.
func TestStoredTextThatBreaksARule(t *testing.T) {
	t.Parallel()

	const good = "schemaVersion: 1\nproviders: { hidden: { use: login/vault } }\n"

	for name, bad := range map[string]string{
		"neverStore": "schemaVersion: 1\nproviders: { hidden: { use: login/vault, neverStore: true } }\n",
		"neverStore and an import that is gone": "schemaVersion: 1\nimports: [hidden-base]\n" +
			"providers: { hidden: { use: login/vault, neverStore: true } }\n",
		"unit": "schemaVersion: 1\nproviders:\n  hidden: { use: outputs/opendustpan, " +
			"with: { units: { core: { unit: \"pulumi:hidden/app/prod\", outputs: [a] } } } }\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			p, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput("blocks", good, ""))
			if err != nil {
				t.Fatal(err)
			}

			f.m.profiles[p.ID].revisions[0].Document = []byte(bad)
			target := f.target(profile.RefByID(p.ID))

			v, err := f.svc.Read(t.Context(), actor("reader"), target,
				profile.ReadOptions{Fresh: nil, Revision: 1, Tag: "", Reveal: false})
			if err != nil || string(v.Revision.Document) != bad {
				t.Errorf("read of the stored revision = %q, %v", v.Revision.Document, err)
			}

			_, _, err = f.svc.Save(t.Context(), actor("admin"), target,
				profile.Change{Base: 1, Document: []byte(good), Reason: ""})
			checkUnitOutputsError(t, "save of a good text", err, "")

			_, _, err = f.svc.Rollback(t.Context(), actor("admin"), target, 2, 1)
			checkUnitOutputsError(t, "rollback", err, "the document of revision 1 breaks a rule for new documents")

			if err != nil && strings.Contains(err.Error(), "hidden") {
				t.Errorf("rollback = %v, want no part of the document", err)
			}

			if got := len(f.m.profiles[p.ID].revisions); got != 2 {
				t.Errorf("%d revisions, want 2: a refused rollback stores nothing", got)
			}
		})
	}
}
