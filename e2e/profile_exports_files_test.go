//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestProfileExportsFiles(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)

			profileExportsFiles(t, e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func profileExportsFiles(t *testing.T, env *e2e.Env) {
	t.Helper()

	body := func(variable string) string {
		t.Helper()

		doc := "schemaVersion: 1\nvalues:\n  gcp:\n    key: { $secret: " + profileSecret + " }\n" +
			"exports:\n  files:\n    gcp-key.json:\n      variable: " + variable + "\n      content: ${ values.gcp.key }\n"

		data, err := json.Marshal(map[string]string{"name": "e2e-files", "document": doc})
		if err != nil {
			t.Fatalf("encode profile: %v", err)
		}

		return string(data)
	}

	profileStep(t, env, profileRequest("refuse a file variable that changes the loader",
		http.MethodPost, profilesBase, http.StatusBadRequest).withBody(body("LD_PRELOAD")).
		checking(profileMasked("profile.invalid", "gcp-key.json", "LD_PRELOAD")))

	var tag profileTag

	profileStep(t, env, profileRequest("save a profile with a credential file",
		http.MethodPost, profilesBase, http.StatusCreated).withBody(body("GOOGLE_APPLICATION_CREDENTIALS")).
		checking(tag.remember))

	if tag.id == "" {
		t.Fatal("the create answer holds no profile ID")
	}

	one := profilesBase + "/" + tag.id
	profileStep(t, env, profileRequest("read the file export with its secret sealed",
		http.MethodGet, one+"/revisions/1", http.StatusOK).
		checking(profileMasked("gcp-key.json", "GOOGLE_APPLICATION_CREDENTIALS", "values.gcp.key", "$sealed")))
	profileStep(t, env, profileRequest("delete the profile with a file export",
		http.MethodDelete, one, http.StatusNoContent).withTag(tag.etag))
}
