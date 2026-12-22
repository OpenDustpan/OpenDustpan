package principal_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

func TestValidateName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		want error
		name string
	}{
		{name: "ci-deploy", want: nil},
		{name: "0", want: nil},
		{name: "ci.deploy_1@acme+prod", want: nil},
		{name: strings.Repeat("a", 128), want: nil},
		{name: "", want: principal.ErrInvalid},
		{name: strings.Repeat("a", 129), want: principal.ErrInvalid},
		{name: "-ci", want: principal.ErrInvalid},
		{name: ".ci", want: principal.ErrInvalid},
		{name: "ci deploy", want: principal.ErrInvalid},
		{name: "ci/deploy", want: principal.ErrInvalid},
		{name: "../acme", want: principal.ErrInvalid},
		{name: "ci\n", want: principal.ErrInvalid},
		{name: "ci\x00", want: principal.ErrInvalid},
		{name: "ci\u200bdeploy", want: principal.ErrInvalid},
		{name: "c\u0456", want: principal.ErrInvalid},
		{name: "ci\xff", want: principal.ErrInvalid},
		{name: principal.NamespaceSubjectPrefix + "prn-1", want: principal.ErrInvalid},
		{name: "housekeeping:token-sweep", want: principal.ErrInvalid},
		{name: "dev:alice", want: principal.ErrInvalid},
		{name: "principal:prn-1", want: principal.ErrInvalid},
		{name: "admin", want: principal.ErrReservedSubject},
		{name: "admin-2", want: principal.ErrReservedSubject},
	} {
		if err := principal.ValidateName(tc.name); !errors.Is(err, tc.want) {
			t.Errorf("ValidateName(%q) = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestNamespaceSubjectIsReserved sends the subject of an existing service
// principal of a namespace to each way that names a principal of the
// installation. No way makes or finds a principal with it, in any letter case.
func TestNamespaceSubjectIsReserved(t *testing.T) {
	t.Parallel()

	svc, st := openPrincipalService(t, nil)
	putNamespacePrincipal(t, st, "prn-existing")

	ctx := t.Context()

	for _, subject := range []string{
		"namespace-principal:prn-existing",
		"Namespace-Principal:prn-existing",
		"NAMESPACE-PRINCIPAL:prn-existing",
		"namespace-principal:prn-other",
		"namespace-principal:",
	} {
		if err := principal.ValidateSubject(subject); !errors.Is(err, principal.ErrReservedSubject) {
			t.Errorf("ValidateSubject(%q) = %v, want ErrReservedSubject", subject, err)
		}

		for _, kind := range []principal.Kind{principal.KindPerson, principal.KindService, principal.KindWorkload} {
			_, err := svc.CreatePrincipal(ctx, testEntry(),
				principal.Input{Subject: subject, DisplayName: "", Kind: kind})
			if !errors.Is(err, principal.ErrReservedSubject) {
				t.Errorf("create the %s %q = %v, want ErrReservedSubject", kind, subject, err)
			}
		}

		for _, create := range []bool{false, true} {
			_, made, err := svc.SignInPrincipal(ctx, testEntry(), signIn(subject, create))
			if made || !errors.Is(err, principal.ErrReservedSubject) {
				t.Errorf("sign in as %q with create %t = made %t, %v; want ErrReservedSubject",
					subject, create, made, err)
			}
		}
	}
}
