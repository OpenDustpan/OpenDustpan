//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// attachmentsBase is the attachment list of the e2e namespace.
const attachmentsBase = contextNamespace + "/profile-attachments"

// profileAttachments attaches the profile id to a collection as a service
// account, lists and re-authorizes the attachment, proves that the attached
// profile cannot be deleted, and detaches it. A token with no principal cannot
// attach.
func profileAttachments(t *testing.T, env *e2e.Env, tool, id, etag string) {
	t.Helper()

	ctx := t.Context()

	var coll struct {
		ID string `json:"id"`
	}

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, contextNamespace + "/collections", `{"name":"profiles-` + tool + `"}`, http.StatusCreated,
	}, &coll)

	body, err := json.Marshal(map[string]any{
		"profile": id, "object": map[string]string{"kind": "collection", "id": coll.ID}, "position": 1,
		"reason": "e2e",
	})
	if err != nil {
		t.Fatalf("encode the attach body: %v", err)
	}

	profileStep(t, env, profileRequest("a token with no principal cannot attach ("+tool+")",
		http.MethodPost, attachmentsBase, http.StatusForbidden).withBody(string(body)).
		checking(profileMasked("profile.attachment-authority")))

	first, second := attachOwner(t, env, "first-"+tool), attachOwner(t, env, "second-"+tool)

	var att profileTag

	step := func(o e2eServiceOwner, c profileCall) {
		t.Helper()

		headers := map[string]string{}
		if c.ifMatch != "" {
			headers["If-Match"] = c.ifMatch
		}

		env.APIStepWithHeadersAs(ctx, t, o.token.Secret, e2e.APIStepSpec{
			UserAgent: profileAgent, Name: c.name + " (" + tool + ")", Method: c.method, Path: c.path, Body: c.body,
			Want: c.want, Check: c.check, Scheme: "token",
		}, headers)
	}

	step(first, profileRequest("attach the profile to a collection", http.MethodPost, attachmentsBase,
		http.StatusCreated).withBody(string(body)).checking(att.rememberAttachment(first.principal.ID)))

	one := attachmentsBase + "/" + att.id

	step(first, profileRequest("list the attachments of the profile", http.MethodGet,
		attachmentsBase+"?profile="+id, http.StatusOK).checking(profileMasked(att.id, coll.ID)))
	step(first, profileRequest("read the attachment", http.MethodGet, one, http.StatusOK).
		checking(profileMasked(id)))
	profileStep(t, env, profileRequest("an attached profile cannot be deleted ("+tool+")",
		http.MethodDelete, profilesBase+"/"+id, http.StatusConflict).withTag(etag).
		checking(profileMasked("profile.in-use")))
	step(second, profileRequest("a re-authorize without If-Match is refused", http.MethodPost, one+"/reauthorize",
		http.StatusPreconditionRequired))

	stale := att.etag

	step(second, profileRequest("another account becomes the authority", http.MethodPost, one+"/reauthorize",
		http.StatusOK).withTag(att.etag).checking(att.rememberAttachment(second.principal.ID)))
	step(second, profileRequest("a detach with a stale tag is refused", http.MethodDelete, one,
		http.StatusPreconditionFailed).withTag(stale))
	step(second, profileRequest("detach the profile", http.MethodDelete, one, http.StatusNoContent).
		withTag(att.etag))
	step(second, profileRequest("the attachment is gone", http.MethodGet, one, http.StatusNotFound))
}

// attachOwner makes a service account with the role admin on the e2e
// namespace, and its token.
func attachOwner(t *testing.T, env *e2e.Env, name string) e2eServiceOwner {
	t.Helper()

	return serviceWithRole(t, env, "attach-"+name, "admin")
}

// serviceWithRole makes a service account with the subject and one role on the
// namespace.
func serviceWithRole(t *testing.T, env *e2e.Env, subject, role string) e2eServiceOwner {
	t.Helper()

	var o e2eServiceOwner

	ctx := t.Context()

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals", `{"subject":"` + subject + `","kind":"service"}`,
		http.StatusCreated,
	}, &o.principal)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/service-tokens", `{"principalID":"` + o.principal.ID + `","name":"ci"}`,
		http.StatusCreated,
	}, &o.token)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + o.principal.ID + `","role":"` + role + `"}`, http.StatusCreated,
	}, nil)

	return o
}

// e2eServiceOwner is a service account and its token.
type e2eServiceOwner struct {
	principal e2ePrincipal
	token     e2eToken
}

// rememberAttachment returns a check that reads the ID and the ETag of an
// attachment and compares its authority.
func (p *profileTag) rememberAttachment(authority string) func(string) error {
	return func(body string) error {
		var got struct {
			ID        string `json:"id"`
			ETag      string `json:"etag"`
			Authority string `json:"authority"`
		}

		if err := json.Unmarshal([]byte(body), &got); err != nil {
			return fmt.Errorf("decode %s: %w", body, err)
		}

		if got.Authority != authority {
			return fmt.Errorf("%w: the authority is %q, want %q", errAnswerLacksFragment, got.Authority, authority)
		}

		p.id, p.etag = got.ID, got.ETag

		return nil
	}
}
