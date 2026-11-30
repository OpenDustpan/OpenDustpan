package service_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPluginPublish_RefusesAnonymousCaller checks the caller guard of
// PublishPlugin (c.check): a nil caller and a caller with no subject are
// refused with identity.ErrUnauthenticated, store no release and remove no
// staged file. It fails when the guard is removed.
func TestPluginPublish_RefusesAnonymousCaller(t *testing.T) {
	t.Parallel()

	callers := map[string]*service.Caller{"nil caller": nil, "caller with no subject": callerOf("")}

	for name, c := range callers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			req := pubStage(t, e, pubBuildSet(t, sg, pubLinux))
			staged := len(e.listing(t, e.ids[acme], "staging"))

			rel, err := e.svc.PublishPlugin(context.Background(), c, req)
			if !errors.Is(err, identity.ErrUnauthenticated) {
				t.Fatalf("PublishPlugin = %v, want ErrUnauthenticated", err)
			}

			if rel.Version != "" || len(rel.Archives) != 0 {
				t.Fatalf("a refused publish returned a release: %+v", rel)
			}

			pubAssertNothingStored(t, e, pubName)

			got := e.aud.serverEntries()
			if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied || got[0].Reason != "unauthenticated" ||
				got[0].Action != string(identity.ActionRegistryPublish) || got[0].Namespace != audit.ServerScope ||
				got[0].Subject != "anonymous" {
				t.Fatalf("installation entries = %+v, want one denied publish entry of the anonymous caller", got)
			}

			if n := len(e.listing(t, e.ids[acme], "staging")); n != staged {
				t.Fatalf("staged files = %d, want %d: the refusal came before any staged file was touched", n, staged)
			}
		})
	}
}

// TestPluginPublish_RefusesManifest checks the manifest refusal of the request
// check of PublishPlugin alone. verifyPlugin refuses a manifest too, so the
// request check is called direct, as if verifyPlugin accepted the set. It fails
// when the refusal is removed from the request check.
func TestPluginPublish_RefusesManifest(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	req := pubStage(t, e, pubBuildSet(t, sg, pubLinux))

	if err := service.CheckPluginPublishRequest(req); err != nil {
		t.Fatalf("request check without a manifest = %v, want nil", err)
	}

	req.Files = append(req.Files, service.StagedFile{Role: service.RoleManifest, Name: "manifest.json", Token: "t4"})

	if err := service.CheckPluginPublishRequest(req); !errors.Is(err, service.ErrBadRequest) {
		t.Fatalf("request check with a manifest = %v, want ErrBadRequest", err)
	}
}
