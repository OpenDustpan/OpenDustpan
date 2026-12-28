package principal_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestHousekeepingPrincipalCannotAuthenticate proves the layer of the
// authenticator: a credential that resolves to the subject of a housekeeping
// principal, or to a subject with its reserved prefix in any case,
// authenticates nothing, and the guard returns no principal. Any other
// principal passes.
func TestHousekeepingPrincipalCannotAuthenticate(t *testing.T) {
	t.Parallel()

	admin := personWith("housekeeping:artifact-sweep")
	admin.Admin = true

	service := personWith("housekeeping:token-sweep")
	service.Kind = identity.KindService

	tests := []struct {
		name string
		p    identity.Principal
		want error
	}{
		{"artifact sweep", personWith("housekeeping:artifact-sweep"), principal.ErrHousekeepingPrincipal},
		{"service kind", service, principal.ErrHousekeepingPrincipal},
		{"with the admin flag", admin, principal.ErrHousekeepingPrincipal},
		{"upper case", personWith("HOUSEKEEPING:artifact-sweep"), principal.ErrHousekeepingPrincipal},
		{"unknown purpose", personWith("housekeeping:x"), principal.ErrHousekeepingPrincipal},
		{"holder of the lock of a restore", personWith("housekeeping:restore"), principal.ErrHousekeepingPrincipal},
		{"prefix only", personWith("housekeeping:"), principal.ErrHousekeepingPrincipal},
		{"other person", personWith("alice"), nil},
		{"similar subject", personWith("x-housekeeping:artifact-sweep"), nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			guard := principal.RefuseNamespaceServiceSubjects(fixedAuthenticator{p: tt.p, err: nil})

			p, err := guard.AuthenticateToken(t.Context(), "token")
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}

			if tt.want == nil {
				return
			}

			if !errors.Is(err, identity.ErrUnauthenticated) {
				t.Fatalf("error = %v, want ErrUnauthenticated too", err)
			}

			if p.Subject != "" || p.Admin {
				t.Fatalf("a refused credential returned the principal %+v", p)
			}
		})
	}
}

// TestRefuseHousekeepingCredential proves the shared rule of the layers: a
// housekeeping ID, a housekeeping subject and the source builtin each refuse
// alone, in any case; every other principal passes.
func TestRefuseHousekeepingCredential(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		id      string
		subject string
		source  principal.Source
		refused bool
	}{
		{"built-in row", "prn-housekeeping-token-sweep", "housekeeping:token-sweep", principal.SourceBuiltin, true},
		{"ID alone", "prn-housekeeping-token-sweep", "alice", principal.SourceLocal, true},
		{"ID in upper case", "PRN-HOUSEKEEPING-x", "alice", principal.SourceLocal, true},
		{"subject alone", "prn-alice", "housekeeping:token-sweep", principal.SourceLocal, true},
		{"source alone", "prn-alice", "alice", principal.SourceBuiltin, true},
		{"subject with no ID", "", "Housekeeping:x", "", true},
		{"person", "prn-alice", "alice", principal.SourceLocal, false},
		{"similar ID", "prn-housekeepin-x", "alice", principal.SourceOIDC, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := principal.RefuseHousekeepingCredential(tt.id, tt.subject, tt.source)
			if errors.Is(err, principal.ErrHousekeepingPrincipal) != tt.refused {
				t.Fatalf("error = %v, want refused %v", err, tt.refused)
			}

			if principal.IsHousekeepingPrincipal(tt.id, tt.subject, tt.source) != tt.refused {
				t.Fatalf("IsHousekeepingPrincipal = %v, want %v", !tt.refused, tt.refused)
			}
		})
	}
}
