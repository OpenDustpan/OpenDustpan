package job_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestStartRecordsTheCredential proves that a job names the kind of the
// credential of its start. A request with no kind counts as an access token.
func TestStartRecordsTheCredential(t *testing.T) {
	t.Parallel()

	for given, want := range map[identity.Credential]identity.Credential{
		"":                            identity.CredentialAccessToken,
		identity.CredentialSession:    identity.CredentialSession,
		identity.CredentialTrustToken: identity.CredentialTrustToken,
	} {
		r := newRig(t)
		a := actorOf("ada")
		a.Principal.Credential = given

		j, _, err := r.svc.StartOnce(t.Context(), a, r.plan(""))
		if err != nil {
			t.Fatalf("StartOnce with %q = %v", given, err)
		}

		stored, err := r.store.Get(t.Context(), j.ID)
		if err != nil || stored.StartedWith != want {
			t.Fatalf("StartedWith = %q, %v; want %q", stored.StartedWith, err, want)
		}
	}
}
