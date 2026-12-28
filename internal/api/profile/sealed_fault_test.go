package profile_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/secret"
)

// sealedText returns a document with the $sealed value raw.
func sealedText(raw string) string {
	return "schemaVersion: 1\nvalues:\n  a: { $sealed: " + base64.StdEncoding.EncodeToString([]byte(raw)) + " }\n"
}

// TestHostileSealedValueIsARefusal sends $sealed values that name a key to a profile
// that has a data key. Each one is a refusal with 400, in a save and in a rollback to a
// stored text. Only the rollback has an entry, because the caller of the save sent the
// text.
func TestHostileSealedValueIsARefusal(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"the ID of another key": "builtin-0123456789abcdef",
		"a long text":           "\x01" + strings.Repeat("builtin-0123456789abcdef", 10),
		"an error text":         secret.ErrWrapperMismatch.Error(),
		"one byte":              "\x01",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newRefusalFixture(t)
			p := f.stored(t, "app", secretDoc, minimalDoc)
			path := base + "/" + p.ID

			save := send(everything(), http.MethodPost, path+"/revisions",
				jsonString(t, map[string]string{"document": sealedText(raw)}))
			f.wantForeignSealed(t, "save", save.withHeader("If-Match", p.ETag), 0)

			f.edited.edit = func(n int, text string) string {
				if n == 1 {
					return sealedText(raw)
				}

				return text
			}

			rollback := send(everything(), http.MethodPost, path+"/rollback", `{"revision":1}`)
			f.wantForeignSealed(t, "rollback", rollback.withHeader("If-Match", p.ETag), 1)
		})
	}
}

// wantForeignSealed sends r and checks the refusal of a $sealed value that is not of
// the profile, and the number of entries of refused writes after it.
func (f refusalFixture) wantForeignSealed(t *testing.T, name string, r request, entries int) {
	t.Helper()

	got := f.do(t, r)
	if got.code != http.StatusBadRequest || !strings.Contains(got.body, "does not belong to this profile") {
		t.Errorf("%s = %d %s, want 400", name, got.code, got.body)
	}

	if n := len(f.refusedEntries(t)); n != entries {
		t.Errorf("entries after the %s = %d, want %d", name, n, entries)
	}
}

// TestLostKeyIsAFault rolls back to a good sealed value on a server that has no
// key-encryption key, and on one that has another key. The answer is 500 with no
// detail, and no entry says that the server refused the document.
func TestLostKeyIsAFault(t *testing.T) {
	t.Parallel()

	another, err := secret.NewBuiltinWrapper([]byte("abcdef0123456789abcdef0123456789"))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	for name, wrapper := range map[string]secret.Wrapper{"no key": nil, "another key": another} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			parts := newFixtureParts(t)
			p := newRefusalFixtureOn(t, parts).stored(t, "app", secretDoc, minimalDoc)

			lost, err := secret.NewService(secret.Config{
				Keys: parts.store, Wrapper: wrapper, Namespaces: parts.namespaces, Now: nil, MaxBatchBytes: 0,
			})
			if err != nil {
				t.Fatalf("secret service: %v", err)
			}

			parts.secrets = lost
			f := newRefusalFixtureOn(t, parts)

			got := f.do(t, send(everything(), http.MethodPost, base+"/"+p.ID+"/rollback", `{"revision":1}`).
				withHeader("If-Match", p.ETag))
			if got.code != http.StatusInternalServerError || !strings.Contains(got.body, errcode.ServerInternal) ||
				strings.Contains(got.body, "DUSTPAN_") || strings.Contains(got.body, "wrapped") {
				t.Errorf("rollback = %d %s, want 500 with no detail", got.code, got.body)
			}

			if n := len(f.refusedEntries(t)); n != 0 {
				t.Errorf("entries = %d, want none", n)
			}
		})
	}
}
