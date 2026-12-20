//go:build e2e

package e2e_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// deletedProfilesBase is the list of the deleted profiles of the e2e
// namespace.
const deletedProfilesBase = contextNamespace + "/deleted-profiles"

// profileProtectAndDelete turns the deletion protection of the profile one
// on, checks that it stops a delete, turns it off and deletes the profile on
// the tag etag. It also checks that the delete of a profile that another
// profile imports is refused.
func profileProtectAndDelete(t *testing.T, env *e2e.Env, one, etag, imported string) {
	t.Helper()

	profileStep(t, env, profileRequest("a delete of an imported profile is refused",
		http.MethodDelete, profilesBase+"/"+imported, http.StatusConflict).
		checking(profileMasked("profile.in-use", "e2e-importer-")))
	profileStep(t, env, profileRequest("turn deletion protection on",
		http.MethodPatch, one+"/settings", http.StatusOK).withBody(`{"deletionProtection":true}`).
		checking(profileMasked(`"deletionProtection":true`)))
	profileStep(t, env, profileRequest("read the settings", http.MethodGet, one+"/settings", http.StatusOK).
		checking(profileMasked(`"deletionProtection":true`)))
	profileStep(t, env, profileRequest("a delete with deletion protection is refused",
		http.MethodDelete, one, http.StatusConflict).checking(profileMasked("profile.deletion-protected")))
	profileStep(t, env, profileRequest("turn deletion protection off",
		http.MethodPatch, one+"/settings", http.StatusOK).withBody(`{"deletionProtection":false}`).
		checking(profileMasked(`"deletionProtection":false`)))
	profileStep(t, env, profileRequest("delete the profile",
		http.MethodDelete, one, http.StatusNoContent).withTag(etag))
	profileStep(t, env, profileRequest("the deleted profile is not found", http.MethodGet, one, http.StatusNotFound))
}

// profileRestoreFlow lists the deleted profile id, restores it, reads and
// opens it, and deletes it again.
func profileRestoreFlow(t *testing.T, env *e2e.Env, id, tool string) {
	t.Helper()

	one := profilesBase + "/" + id

	profileStep(t, env, profileRequest("list the deleted profiles ("+tool+")",
		http.MethodGet, deletedProfilesBase, http.StatusOK).
		checking(profileMasked(`"id":"`+id+`"`, `"purgeAfter"`)))
	profileStep(t, env, profileRequest("a restore by the name is refused ("+tool+")",
		http.MethodPost, profilesBase+"/e2e-"+tool+"/restore", http.StatusBadRequest).
		checking(profileMasked("deleted-profiles")))
	profileStep(t, env, profileRequest("restore the profile ("+tool+")",
		http.MethodPost, one+"/restore", http.StatusOK).checking(profileMasked(`"name":"e2e-`+tool+`"`)))
	profileStep(t, env, profileRequest("read the restored profile", http.MethodGet, one, http.StatusOK).
		checking(profileMasked(`"revision":4`)))
	profileStep(t, env, profileRequest("open the restored profile",
		http.MethodPost, one+"/open", http.StatusCreated).withBody(`{"consumer":"api"}`).
		checking(profileMasked(`"expiresAt"`)))
	profileStep(t, env, profileRequest("delete the restored profile", http.MethodDelete, one, http.StatusNoContent))
}
