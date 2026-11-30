package service

import (
	"errors"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// verifyPluginInput returns a service and a plugin publish of files with the
// given roles. Each staged file holds data. The request check does not run,
// so the input reaches verifyPlugin as if that check failed to refuse it.
func verifyPluginInput(t *testing.T, data []byte, roles ...FileRole) (*Service, publishing) {
	t.Helper()

	s := internalService(t, internalBlobs{Store: nil, data: data, gets: new(atomic.Int32)}, internalAudit{fail: false})
	rec := internalNamespace(namespace.Name("acme"))

	staged := make([]StagedFile, 0, len(roles))

	for _, role := range roles {
		token, err := newToken()
		if err != nil {
			t.Fatalf("new token: %v", err)
		}

		staged = append(staged, StagedFile{Role: role, Name: "file-" + string(role), Token: token})
	}

	files, err := stagedKeys(rec.ID, staged)
	if err != nil {
		t.Fatalf("staged keys: %v", err)
	}

	view, err := s.scope(rec)
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: "aws-extra", System: ""}
	req := PublishRequest{Namespace: rec.Name, Name: "aws-extra", Version: "1.0.0", Protocols: nil, Files: staged}

	return s, publishing{view: view, req: req, addr: addr, files: files, rec: rec}
}

// TestVerifyPlugin_refusesWithoutTheRequestCheck sends input that the request
// check refuses directly to verifyPlugin. verifyPlugin must refuse it alone
// with ErrBadRequest, before the signature check. It fails when the check of
// a missing checksums file or signature, or the check of a manifest file, is
// removed from verifyPlugin.
func TestVerifyPlugin_refusesWithoutTheRequestCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		roles []FileRole
	}{
		{name: "no signature", roles: []FileRole{RoleSums}},
		{name: "no checksums file", roles: []FileRole{RoleSignature}},
		{name: "a manifest file", roles: []FileRole{RoleSums, RoleSignature, RoleManifest}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, p := verifyPluginInput(t, []byte("{}\n"), tc.roles...)

			_, err := s.verifyPlugin(t.Context(), internalCaller(), p)
			if !errors.Is(err, ErrBadRequest) {
				t.Fatalf("verifyPlugin = %v, want %v", err, ErrBadRequest)
			}
		})
	}
}
