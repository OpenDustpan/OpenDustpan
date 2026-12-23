package profiletest_test

import (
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
