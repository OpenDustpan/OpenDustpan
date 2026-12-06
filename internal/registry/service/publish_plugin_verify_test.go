package service_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
)

// TestVerifyPlugin_refusesWithoutTheRequestCheck sends input that the request
// check refuses directly to verifyPlugin, through VerifyPluginRoles.
// verifyPlugin must refuse it alone with ErrBadRequest, before the signature
// check. It fails when the check of a missing checksums file or signature, or
// the check of a manifest file, is removed from verifyPlugin.
func TestVerifyPlugin_refusesWithoutTheRequestCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		roles []service.FileRole
	}{
		{name: "no signature", roles: []service.FileRole{service.RoleSums}},
		{name: "no checksums file", roles: []service.FileRole{service.RoleSignature}},
		{
			name:  "a manifest file",
			roles: []service.FileRole{service.RoleSums, service.RoleSignature, service.RoleManifest},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newRefEnv(t, []byte("{}\n"), nil)

			err := service.VerifyPluginRoles(t.Context(), e.svc, callerOf(subject), refNamespace(acme), tc.roles...)
			if !errors.Is(err, service.ErrBadRequest) {
				t.Fatalf("verifyPlugin = %v, want %v", err, service.ErrBadRequest)
			}
		})
	}
}
