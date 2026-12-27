//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// profileAgent is the User-Agent of the profile requests. The route coverage
// check counts requests that do not carry the harness agent.
const profileAgent = "opendustpan-e2e-profiles"

// profilesBase is the profile list of the e2e namespace.
const profilesBase = contextNamespace + "/profiles"

// profileSecret is the plain text of the secret that the scenario stores. No
// answer of a read without a reveal may hold it.
//
//nolint:gosec // A value for a test, not a credential.
const profileSecret = "e2e-profile-secret-9f3a"

// profileCall is one profile request of a scenario step.
type profileCall struct {
	check   func(string) error
	name    string
	method  string
	path    string
	body    string
	ifMatch string
	key     string
	want    int
}

// profileRequest returns a request with no body, no check and no tag.
func profileRequest(name, method, path string, want int) profileCall {
	return profileCall{check: nil, name: name, method: method, path: path, body: "", ifMatch: "", key: "", want: want}
}

// withBody returns c with a body.
func (c profileCall) withBody(body string) profileCall {
	c.body = body

	return c
}

// withTag returns c with the If-Match tag.
func (c profileCall) withTag(tag string) profileCall {
	c.ifMatch = tag

	return c
}

// withKey returns c with the Idempotency-Key header.
func (c profileCall) withKey(key string) profileCall {
	c.key = key

	return c
}

// checking returns c with a check of the answer.
func (c profileCall) checking(check func(string) error) profileCall {
	c.check = check

	return c
}

// profileStep runs one profile request as principal A.
func profileStep(t *testing.T, env *e2e.Env, c profileCall) {
	t.Helper()

	headers := map[string]string{}

	if c.ifMatch != "" {
		headers["If-Match"] = c.ifMatch
	}

	if c.key != "" {
		headers["Idempotency-Key"] = c.key
	}

	// A change of the settings is a JSON Merge Patch.
	if c.method == http.MethodPatch {
		headers["Content-Type"] = "application/merge-patch+json"
	}

	env.APIStepWithHeaders(t.Context(), t, e2e.APIStepSpec{
		UserAgent: profileAgent,
		Name:      c.name,
		Method:    c.method,
		Path:      c.path,
		Body:      c.body,
		Want:      c.want,
		Check:     c.check,
		Scheme:    "token",
	}, headers)
}

// profileMasked checks that an answer holds every fragment and holds no
// plain text of the secret.
func profileMasked(fragments ...string) func(string) error {
	return func(body string) error {
		if strings.Contains(body, profileSecret) {
			return fmt.Errorf("%w: the answer holds the plain text of the secret: %s", errAnswerLacksFragment, body)
		}

		for _, f := range fragments {
			if !strings.Contains(body, f) {
				return fmt.Errorf("%w: %q is not in %s", errAnswerLacksFragment, f, body)
			}
		}

		return nil
	}
}

// profileRevealed checks that an answer holds the plain text of the secret.
func profileRevealed(body string) error {
	if !strings.Contains(body, `"value":"`+profileSecret+`"`) {
		return fmt.Errorf("%w: the reveal holds no value: %s", errAnswerLacksFragment, body)
	}

	return nil
}

// profileTag holds the ID and the ETag of the profile of a scenario, and
// updates them from each answer that carries them.
type profileTag struct {
	id   string
	etag string
}

// remember reads the ID and the ETag from the answer of a write, and checks
// that the answer holds no plain text.
func (p *profileTag) remember(body string) error {
	var got struct {
		ID   string `json:"id"`
		ETag string `json:"etag"`
	}

	if err := json.Unmarshal([]byte(body), &got); err != nil {
		return fmt.Errorf("decode %s: %w", body, err)
	}

	p.id, p.etag = got.ID, got.ETag

	return profileMasked(`"revision"`)(body)
}

// profileScenario drives the profile routes of the e2e namespace over the
// API as the platform engineer, principal A. It creates a profile with a
// secret entry, reads it back masked, saves two revisions and deletes the
// profile. tool names the scenario, so the scenarios of the two
// tools use two names.
func profileScenario(t *testing.T, env *e2e.Env, tool string) {
	t.Helper()

	var tag profileTag

	doc := "schemaVersion: 1\nvalues:\n  region: eu-west-1\n  db:\n    password: { $secret: " + profileSecret + " }\n"

	create, err := json.Marshal(map[string]string{"name": "e2e-" + tool, "document": doc})
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	profileStep(t, env, profileRequest("create a profile with a secret entry ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).withBody(string(create)).checking(tag.remember))

	if tag.id == "" {
		t.Fatal("the create answer holds no profile ID")
	}

	one := profilesBase + "/" + tag.id

	profileReads(t, env, one, tool)
	profileGrantOnOne(t, env, tool, tag.id)
	profileOpenFlow(t, env, one, tool)
	profileWrites(t, env, one, &tag)
	profileTags(t, env, one)
	profileLabels(t, env, one, tool)
	profileRollbackAndRetract(t, env, one, &tag)
	profileDiff(t, env, one)
	profileKeyedCreate(t, env, tool)
	profileProxyExport(t, env, tool)
	profileFlags(t, env, tool)
	imported := profileImportChecks(t, env, tool)
	profileAttachments(t, env, tool, tag.id, tag.etag)

	profileStep(t, env, profileRequest("a write with a stale tag is refused",
		http.MethodDelete, one, http.StatusPreconditionFailed).withTag(`"`+tag.id+`.1"`))
	profileStep(t, env, profileRequest("a profile that does not exist is not found",
		http.MethodGet, profilesBase+"/absent", http.StatusNotFound))
	profileProtectAndDelete(t, env, one, tag.etag, imported)
	profileRestoreFlow(t, env, tag.id, tool)
}

// profileImportChecks saves imports: the save refuses an import of a profile
// that does not exist, and an import that makes a cycle. It returns the ID of
// the imported profile.
func profileImportChecks(t *testing.T, env *e2e.Env, tool string) string {
	t.Helper()

	var base profileTag

	baseName, importer := "e2e-base-"+tool, "e2e-importer-"+tool
	plain := "schemaVersion: 1\nvalues:\n  region: eu-west-1\n"

	profileStep(t, env, profileRequest("create a profile to import ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).
		withBody(profileJSON(t, map[string]string{"name": baseName, "document": plain})).checking(base.remember))
	profileStep(t, env, profileRequest("create a profile that imports it ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).
		withBody(profileJSON(t, map[string]string{
			"name": importer, "document": "schemaVersion: 1\nimports: [" + baseName + "]\n",
		})))
	profileStep(t, env, profileRequest("an import of a profile that does not exist is refused ("+tool+")",
		http.MethodPost, profilesBase, http.StatusBadRequest).
		withBody(profileJSON(t, map[string]string{
			"name": "e2e-orphan-" + tool, "document": "schemaVersion: 1\nimports: [e2e-absent]\n",
		})).checking(profileMasked("e2e-absent")))
	profileStep(t, env, profileRequest("an import that makes a cycle is refused ("+tool+")",
		http.MethodPost, profilesBase+"/"+base.id+"/revisions", http.StatusUnprocessableEntity).
		withTag(base.etag).
		withBody(profileJSON(t, map[string]string{"document": "schemaVersion: 1\nimports: [" + importer + "]\n"})).
		checking(profileMasked("profile.import-cycle")))

	return base.id
}

// profileJSON encodes body as JSON.
func profileJSON(t *testing.T, body map[string]string) string {
	t.Helper()

	out, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	return string(out)
}

// profileGrantOnOne gives a service principal the role viewer on the one
// profile id, keyed by its ID, and proves that its token reads that profile,
// by the ID and by the name, and gets 403 on another profile of the namespace
// and on the list.
func profileGrantOnOne(t *testing.T, env *e2e.Env, tool, id string) {
	t.Helper()

	ctx := t.Context()

	other, err := json.Marshal(map[string]string{"name": "e2e-" + tool + "-other", "document": "schemaVersion: 1\n"})
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	profileStep(t, env, profileRequest("create another profile ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).withBody(string(other)))

	var reader e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals", `{"subject":"profile-reader-` + tool + `","kind":"service"}`,
		http.StatusCreated,
	}, &reader)

	var token e2eToken
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/service-tokens", `{"principalID":"` + reader.ID + `","name":"ci"}`,
		http.StatusCreated,
	}, &token)

	grants := "/api/server/namespaces/" + e2e.Namespace + "/profiles/" + id + "/grants"
	body := `{"subject":"principal:` + reader.ID + `","role":"viewer"}`

	var g e2eGrant
	principalCall(ctx, t, env, principalStep{http.MethodPost, grants, body, http.StatusCreated}, &g)

	if want := "profile/" + e2e.Namespace + "/" + id; g.Object != want {
		t.Fatalf("grant object = %q, want %q", g.Object, want)
	}

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/profiles/e2e-" + tool + "/grants", body,
		http.StatusBadRequest,
	}, nil)

	for _, step := range []struct {
		name, path string
		want       int
	}{
		{"the granted profile by its ID", profilesBase + "/" + id, http.StatusOK},
		{"the granted profile by its name", profilesBase + "/e2e-" + tool, http.StatusOK},
		{"another profile", profilesBase + "/e2e-" + tool + "-other", http.StatusForbidden},
		{"the list", profilesBase, http.StatusForbidden},
	} {
		env.APIStep(ctx, t, token.Secret, e2e.APIStepSpec{
			UserAgent: profileAgent, Name: "a grant on one profile reads " + step.name + " (" + tool + ")",
			Method: http.MethodGet, Path: step.path, Body: "", Want: step.want, Check: nil, Scheme: "token",
		})
	}
}

// profileFlags creates a profile with a flag as the platform engineer. A principal
// that can only write the profile saves a new value, and cannot clear the flag.
func profileFlags(t *testing.T, env *e2e.Env, tool string) {
	t.Helper()

	ctx := t.Context()

	body, err := json.Marshal(
		map[string]string{"name": "e2e-" + tool + "-flags", "document": "schemaVersion: 1\nvalues:\n" +
			"  a: { $secret: " + profileSecret + ", $access: read, $allowUntrustedPreviews: true }\n"},
	)
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	var tag profileTag

	profileStep(t, env, profileRequest("create a profile with a flag ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).withBody(string(body)).checking(tag.remember))

	one := profilesBase + "/" + tag.id
	stored := ""

	profileStep(t, env, profileRequest("the read shows the flag ("+tool+")",
		http.MethodGet, one+"/revisions/latest", http.StatusOK).checking(func(answer string) error {
		var got struct {
			Document string `json:"document"`
		}

		if decodeErr := json.Unmarshal([]byte(answer), &got); decodeErr != nil {
			return fmt.Errorf("decode %s: %w", answer, decodeErr)
		}

		stored = got.Document

		return profileMasked(`"allowUntrustedPreviews":true`)(answer)
	}))

	token := profileWriter(t, env, tool, tag.id)

	for _, step := range []struct {
		name, document string
		want           int
		check          func(string) error
	}{
		{
			"cannot clear the flag", strings.Replace(stored, ", $allowUntrustedPreviews: true", "", 1),
			http.StatusForbidden, profileMasked(`profile.flag-change-needs-manage`, `values.a`),
		},
		{"adds a value", stored + "  b: 1\n", http.StatusCreated, profileMasked(`"revision":2`)},
	} {
		text, encodeErr := json.Marshal(map[string]string{"document": step.document})
		if encodeErr != nil {
			t.Fatalf("encode profile body: %v", encodeErr)
		}

		env.APIStepWithHeadersAs(ctx, t, token, e2e.APIStepSpec{
			UserAgent: profileAgent, Name: "a writer of the profile " + step.name + " (" + tool + ")",
			Method: http.MethodPost, Path: one + "/revisions", Body: string(text), Want: step.want, Check: step.check,
			Scheme: "token",
		}, map[string]string{"If-Match": tag.etag})
	}
}

// profileWriter returns the token of a principal that can only read and write the
// profile id.
func profileWriter(t *testing.T, env *e2e.Env, tool, id string) string {
	t.Helper()

	var writer e2ePrincipal
	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/principals", `{"subject":"profile-writer-` + tool + `","kind":"service"}`,
		http.StatusCreated,
	}, &writer)

	var token e2eToken
	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/service-tokens", `{"principalID":"` + writer.ID + `","name":"ci"}`,
		http.StatusCreated,
	}, &token)

	var role e2eRole
	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/roles",
		`{"name":"profile-writer-` + tool + `","actions":["profile:read","profile:write"]}`, http.StatusCreated,
	}, &role)

	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/profiles/" + id + "/grants",
		`{"subject":"principal:` + writer.ID + `","role":"` + role.ID + `"}`, http.StatusCreated,
	}, nil)

	return token.Secret
}

// profileReads reads the profile in each way, and checks that no read holds
// the plain text of the secret, except the reveal. The step turns
// freshAuthEnabled on first: with the default off, the access token reveals.
func profileReads(t *testing.T, env *e2e.Env, one, tool string) {
	t.Helper()

	restoreFreshAuth := env.EnableFreshAuth(t.Context(), t)
	defer restoreFreshAuth()

	profileStep(t, env, profileRequest("read the profile", http.MethodGet, one, http.StatusOK).
		checking(profileMasked(`"name":"e2e-`+tool+`"`)))
	profileStep(t, env, profileRequest("list the profiles", http.MethodGet, profilesBase, http.StatusOK).
		checking(profileMasked(`"e2e-`+tool+`"`)))
	profileStep(t, env, profileRequest("the stored revision holds the secret sealed",
		http.MethodGet, one+"/revisions/1", http.StatusOK).checking(profileMasked(`$sealed`)))
	profileStep(t, env, profileRequest("the entries of a revision answer the secret masked",
		http.MethodGet, one+"/revisions/1", http.StatusOK).
		checking(profileMasked(`"path":"db.password","secret":true`, `"path":"region"`)))
	profileStep(t, env, profileRequest("a reveal with an access token needs a fresh authentication",
		http.MethodGet, one+"/revisions/1?showSecrets=true", http.StatusForbidden).
		checking(profileMasked(`mfa.fresh-step-required`)))

	if !env.HasSignIn() {
		return
	}

	// A reveal needs a console session with a recent sign-in.
	status, body := env.FreshAdminAPIStatus(t.Context(), t, e2e.SessionRequest{
		Method: http.MethodGet, Path: one + "/revisions/1?showSecrets=true", Body: "",
	})
	if status != http.StatusOK {
		t.Fatalf("a reveal by an administrator with a fresh session answers %d %s, want 200", status, body)
	}

	if err := profileRevealed(body); err != nil {
		t.Fatalf("a reveal by an administrator with a fresh session: %v", err)
	}
}

// profileWrites saves two revisions, each on the tag of the step before.
func profileWrites(t *testing.T, env *e2e.Env, one string, tag *profileTag) {
	t.Helper()

	withEntries, err := json.Marshal(map[string]string{"document": "schemaVersion: 1\nvalues:\n  region: eu-west-1\n" +
		"  tags:\n    team: payments\n  db:\n    password: { $secret: " + profileSecret + ", $neverStore: true, $access: read }\n"})
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	profileStep(t, env, profileRequest("save a revision with a plain entry and a never-store secret",
		http.MethodPost, one+"/revisions", http.StatusCreated).
		withBody(string(withEntries)).withTag(tag.etag).checking(tag.remember))
	profileStep(t, env, profileRequest("the read shows the access and the ID of an entry",
		http.MethodGet, one+"/revisions/latest", http.StatusOK).
		checking(profileMasked(`"access":"read"`, `"id":"ent-`)))
	profileStep(t, env, profileRequest("an open of all paths names the never-store path",
		http.MethodPost, one+"/open", http.StatusUnprocessableEntity).withBody(`{"consumer":"api"}`).
		checking(profileMasked(`profile.never-store`, `db.password`)))
	profileStep(t, env, profileRequest("an open that lists the other paths",
		http.MethodPost, one+"/open", http.StatusCreated).withBody(`{"consumer":"api","paths":["region"]}`).
		checking(profileMasked(`"expiresAt"`)))
	profileStep(t, env, profileRequest("save an ID that the caller made",
		http.MethodPost, one+"/revisions", http.StatusBadRequest).
		withBody(`{"document":"schemaVersion: 1\nvalues:\n  a: { $value: 1, $id: ent-aaaaaaaaaaaaaaaaaaaaaaaaaa }\n"}`).
		withTag(tag.etag))
	profileStep(t, env, profileRequest("save a revision",
		http.MethodPost, one+"/revisions", http.StatusCreated).
		withBody(`{"document":"schemaVersion: 1\nvalues:\n  region: eu-central-1\n","reason":"e2e"}`).
		withTag(tag.etag).checking(tag.remember))
	profileStep(
		t,
		env,
		profileRequest("the revisions list newest first", http.MethodGet, one+"/revisions", http.StatusOK).
			checking(profileMasked(`"revision":3`, `"reason":"e2e"`)),
	)
}

// profileTags names revision 1 with a tag, reads the revision by the tag,
// moves the tag, and deletes it. Nobody moves latest.
func profileTags(t *testing.T, env *e2e.Env, one string) {
	t.Helper()

	profileStep(t, env, profileRequest("tag revision 1 as stable", http.MethodPut, one+"/tags/stable",
		http.StatusOK).withBody(`{"revision":1,"reason":"e2e"}`).
		checking(profileMasked(`"name":"stable"`, `"revision":1`)))
	profileStep(t, env, profileRequest("the tags list latest first", http.MethodGet, one+"/tags", http.StatusOK).
		checking(profileMasked(`"name":"latest","revision":3`, `"name":"stable","revision":1`)))
	profileStep(t, env, profileRequest("read the revision of the tag", http.MethodGet, one+"/revisions/stable",
		http.StatusOK).checking(profileMasked(`"revision":1`, `$sealed`)))
	profileStep(t, env, profileRequest("move the tag stable to revision 2", http.MethodPut, one+"/tags/stable",
		http.StatusOK).withBody(`{"revision":2}`))
	profileStep(t, env, profileRequest("read the tag stable", http.MethodGet, one+"/tags/stable", http.StatusOK).
		checking(profileMasked(`"revision":2`)))
	profileStep(t, env, profileRequest("nobody moves latest", http.MethodPut, one+"/tags/latest",
		http.StatusBadRequest).withBody(`{"revision":1}`).checking(profileMasked(`profile.invalid`)))
	profileStep(t, env, profileRequest("delete the tag stable", http.MethodDelete, one+"/tags/stable?reason=e2e",
		http.StatusNoContent))
}

// profileLabels sets two labels, reads them and the label keys of the
// namespace, and deletes one label with a JSON Merge Patch.
func profileLabels(t *testing.T, env *e2e.Env, one, tool string) {
	t.Helper()

	profileStep(t, env, profileRequest("label the profile ("+tool+")", http.MethodPatch, one+"/labels?reason=e2e",
		http.StatusOK).withBody(`{"labels":{"team":"payments","tool":"`+tool+`"}}`).
		checking(profileMasked(`"team":"payments"`, `"tool":"`+tool+`"`)))
	profileStep(t, env, profileRequest("read the labels ("+tool+")", http.MethodGet, one+"/labels",
		http.StatusOK).checking(profileMasked(`"team":"payments"`)))
	profileStep(t, env, profileRequest("the label keys of the namespace hold the label ("+tool+")",
		http.MethodGet, contextNamespace+"/profile-labels", http.StatusOK).
		checking(profileMasked(`"key":"team"`, `"payments"`)))
	profileStep(t, env, profileRequest("delete a label with null ("+tool+")", http.MethodPatch, one+"/labels",
		http.StatusOK).withBody(`{"labels":{"team":null}}`).checking(func(body string) error {
		if strings.Contains(body, "team") {
			return fmt.Errorf("%w: the label team is still there: %s", errAnswerLacksFragment, body)
		}

		return nil
	}))
}

// profileRollbackAndRetract rolls back to revision 1, which makes revision 4,
// retracts revision 2, and checks that a rollback to the retracted revision
// is refused.
func profileRollbackAndRetract(t *testing.T, env *e2e.Env, one string, tag *profileTag) {
	t.Helper()

	profileStep(t, env, profileRequest("roll back to revision 1", http.MethodPost, one+"/rollback",
		http.StatusCreated).withBody(`{"revision":1,"reason":"e2e"}`).withTag(tag.etag).checking(tag.remember))
	profileStep(t, env, profileRequest("the rollback made revision 4", http.MethodGet, one+"/revisions/4",
		http.StatusOK).checking(profileMasked(`"revision":4`, `$sealed`)))
	profileStep(t, env, profileRequest("a retract of the newest revision is refused", http.MethodPost,
		one+"/revisions/4/retract", http.StatusBadRequest).withBody(`{"reason":"e2e"}`).
		checking(profileMasked(`profile.invalid`)))
	profileStep(t, env, profileRequest("retract revision 2", http.MethodPost, one+"/revisions/2/retract",
		http.StatusOK).withBody(`{"replacement":4,"reason":"e2e"}`).
		checking(profileMasked(`"retracted":{"replacement":4`)))
	profileStep(t, env, profileRequest("a rollback to a retracted revision is refused", http.MethodPost,
		one+"/rollback", http.StatusBadRequest).withBody(`{"revision":2}`).withTag(tag.etag).
		checking(profileMasked(`retracted`)))
}

// profileDiff compares revision 1 with the newest revision: the answer
// names the changed lines and the change of each secret path, with no value.
func profileDiff(t *testing.T, env *e2e.Env, one string) {
	t.Helper()

	profileStep(t, env, profileRequest("diff revision 1 and the newest revision", http.MethodGet,
		one+"/diff?from=1&to=latest", http.StatusOK).
		checking(profileMasked(`"revision":1`, `"revision":4`, `"path":"db.password","change":"unchanged"`)))
	profileStep(t, env, profileRequest("diff revision 2 and revision 3", http.MethodGet,
		one+"/diff?from=2&to=3", http.StatusOK).
		checking(profileMasked(`"path":"db.password","change":"removed"`, `+  region: eu-central-1`)))
	profileStep(t, env, profileRequest("a diff with no from is refused", http.MethodGet, one+"/diff",
		http.StatusBadRequest))
}

// profileKeyedCreate sends one create with an Idempotency-Key two times. The
// second answer is the first answer and the server writes one profile. The
// same key with another body is refused.
func profileKeyedCreate(t *testing.T, env *e2e.Env, tool string) {
	t.Helper()

	name := "e2e-" + tool + "-keyed"
	key := "e2e-key-" + tool

	body, err := json.Marshal(map[string]string{"name": name, "document": "schemaVersion: 1\n"})
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	other, err := json.Marshal(map[string]string{"name": name + "-other", "document": "schemaVersion: 1\n"})
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	var (
		first string
		tag   profileTag
	)

	profileStep(t, env, profileRequest("create a profile with an idempotency key ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).withBody(string(body)).withKey(key).
		checking(func(answer string) error {
			first = answer

			return tag.remember(answer)
		}))
	profileStep(t, env, profileRequest("the same create with the same key answers the first answer ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).withBody(string(body)).withKey(key).
		checking(func(answer string) error {
			if answer != first {
				return fmt.Errorf(
					"%w: replay %s differs from the first answer %s",
					errAnswerLacksFragment,
					answer,
					first,
				)
			}

			return nil
		}))
	profileStep(t, env, profileRequest("the same key with another body is refused ("+tool+")",
		http.MethodPost, profilesBase, http.StatusUnprocessableEntity).withBody(string(other)).withKey(key).
		checking(profileMasked(`request.idempotency-key-reused`)))
	profileStep(t, env, profileRequest("the two creates made one profile ("+tool+")",
		http.MethodGet, profilesBase, http.StatusOK).checking(func(answer string) error {
		if n := strings.Count(answer, `"name":"`+name+`"`); n != 1 {
			return fmt.Errorf(
				"%w: the list holds %d profiles named %s, want 1: %s",
				errAnswerLacksFragment,
				n,
				name,
				answer,
			)
		}

		return nil
	}))
	profileStep(t, env, profileRequest("delete the profile of the key ("+tool+")",
		http.MethodDelete, profilesBase+"/"+tag.id, http.StatusNoContent))
}

// profileProxyExport saves a profile with a header credential in
// exports.proxy (proxy_export_saved), reads it back, and checks that no read
// holds the plain text of the secret that the credential reads.
func profileProxyExport(t *testing.T, env *e2e.Env, tool string) {
	t.Helper()

	doc := "schemaVersion: 1\nvalues:\n  grafana:\n    token: { $secret: " + profileSecret + " }\n" +
		"exports:\n  proxy:\n    grafana-admin:\n      type: header\n      name: Authorization\n" +
		"      value: ${ values.grafana.token }\n"

	body, err := json.Marshal(map[string]string{"name": "e2e-" + tool + "-proxy", "document": doc})
	if err != nil {
		t.Fatalf("encode profile body: %v", err)
	}

	var tag profileTag

	profileStep(t, env, profileRequest("proxy_export_saved: create a profile with an exports.proxy header ("+tool+")",
		http.MethodPost, profilesBase, http.StatusCreated).withBody(string(body)).checking(tag.remember))

	if tag.id == "" {
		t.Fatal("the create answer holds no profile ID")
	}

	one := profilesBase + "/" + tag.id

	profileStep(t, env, profileRequest("proxy_export_saved: read the profile ("+tool+")",
		http.MethodGet, one, http.StatusOK).checking(profileMasked(`"name":"e2e-`+tool+`-proxy"`)))
	profileStep(t, env, profileRequest("proxy_export_saved: the revision holds the credential and the secret sealed ("+
		tool+")", http.MethodGet, one+"/revisions/1", http.StatusOK).
		checking(profileMasked(`grafana-admin`, `$sealed`, `"path":"grafana.token","secret":true`)))
	profileStep(t, env, profileRequest("proxy_export_saved: a literal secret in exports.proxy is refused ("+tool+")",
		http.MethodPost, one+"/revisions", http.StatusBadRequest).withTag(tag.etag).
		withBody(`{"document":"schemaVersion: 1\nexports:\n  proxy:\n    g: { type: header, name: A, value: abc }\n"}`).
		checking(profileMasked(`profile.invalid`)))
	profileStep(t, env, profileRequest("proxy_export_saved: delete the profile ("+tool+")",
		http.MethodDelete, one, http.StatusNoContent).withTag(tag.etag))
}
