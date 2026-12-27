package server

import (
	"context"
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

var (
	errCauseStore   = errors.New("store down")
	errCauseNotUsed = errors.New("not used")
)

// causeAuthorizer allows each "action object" pair in allowed, denies every
// other check except the read of prn-off, and answers fail for each check when fail is set.
type causeAuthorizer struct {
	allowed map[string]bool
	fail    error
}

func (a causeAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.fail != nil {
		return a.fail
	}

	off := action == identity.ActionServerReadPrincipals && obj == identity.PrincipalObject("prn-off")
	if off || a.allowed[string(action)+" "+obj.String()] {
		return nil
	}

	return &identity.DeniedError{Subject: "", Action: action, Object: obj}
}

func (causeAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errCauseNotUsed
}

// failingSecretRead allows what its causeAuthorizer allows, and fails the read
// of the disabled principal prn-secret.
type failingSecretRead struct{ causeAuthorizer }

func (a failingSecretRead) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if obj == identity.PrincipalObject("prn-secret") {
		return errCauseStore
	}

	return a.causeAuthorizer.Authorize(ctx, p, action, obj)
}

// causeCase is one case of TestReadableProtectionHidesACauseTheCallerMayNotRead.
type causeCase struct {
	name      string
	authz     identity.Authorizer
	in        protection
	wantCause bool
	wantErr   bool
}

// serverCause returns a protected flag with a cause of server:manage-access on
// the installation through the act-as path actAs.
func serverCause(actAs ...string) protection {
	if actAs == nil {
		actAs = []string{}
	}

	server := identity.ServerObject()

	return protection{protected: true, object: server, cause: &protectionCauseResponse{
		GrantID: "grt-a", Action: string(identity.ActionServerManageAccess), Object: server.String(), ActAs: actAs,
		DisabledPrincipals: []string{"prn-off", "prn-secret"},
	}}
}

// TestReadableProtectionHidesACauseTheCallerMayNotRead gives the filter of
// the cause of a protected group a caller that may not read one part of the
// cause. The answer keeps the protected flag and leaves the cause out, and
// a failed check answers its error, never the cause.
func TestReadableProtectionHidesACauseTheCallerMayNotRead(t *testing.T) {
	t.Parallel()

	readAccess := string(identity.ActionServerReadAccess) + " " + identity.ServerObject().String()
	readBot := string(identity.ActionServerReadPrincipals) + " " + identity.PrincipalObject("prn-bot").String()
	unknownKind := serverCause()
	unknownKind.object = identity.Object{}

	cases := []causeCase{
		{
			"the caller may read the grant",
			causeAuthorizer{map[string]bool{readAccess: true}, nil},
			serverCause(),
			true,
			false,
		},
		{"the caller may not read the grant", causeAuthorizer{map[string]bool{}, nil}, serverCause(), false, false},
		{
			"the caller may read the grant and the act-as path",
			causeAuthorizer{map[string]bool{readAccess: true, readBot: true}, nil},
			serverCause("prn-bot"), true, false,
		},
		{
			"the caller may not read a principal of the act-as path",
			causeAuthorizer{map[string]bool{readAccess: true}, nil},
			serverCause("prn-bot"), false, false,
		},
		{"no authorizer", nil, serverCause(), false, false},
		{"the check fails", causeAuthorizer{nil, errCauseStore}, serverCause(), false, true},
		{
			"the check of a disabled principal fails",
			failingSecretRead{causeAuthorizer{map[string]bool{readAccess: true}, nil}},
			serverCause(), false, true,
		},
		{
			"an object of an unknown kind",
			causeAuthorizer{map[string]bool{readAccess: true}, nil},
			unknownKind,
			false,
			false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkCauseCase(t, tc)
		})
	}
}

// checkCauseCase runs one case of TestReadableProtectionHidesACauseTheCallerMayNotRead.
func checkCauseCase(t *testing.T, tc causeCase) {
	t.Helper()

	h := new(Handler)
	h.authz = tc.authz

	var caller identity.Principal

	got, err := h.readableProtection(t.Context(), caller, tc.in)
	if tc.wantErr {
		if !errors.Is(err, errCauseStore) || got.cause != nil {
			t.Fatalf("readable protection = %+v, %v; want the error and no cause", got, err)
		}

		return
	}

	if err != nil {
		t.Fatalf("readable protection: %v", err)
	}

	if !got.protected {
		t.Fatal("the filter cleared the protected flag")
	}

	if (got.cause != nil) != tc.wantCause {
		t.Fatalf("cause = %+v, want shown %v", got.cause, tc.wantCause)
	}

	// Each authorizer that allows a read allows the read of prn-off only.
	if tc.wantCause && !slices.Equal(got.cause.DisabledPrincipals, []string{"prn-off"}) {
		t.Fatalf("disabled principals = %v, want [prn-off]", got.cause.DisabledPrincipals)
	}

	if len(tc.in.cause.DisabledPrincipals) != 2 {
		t.Fatal("the filter changed the cause that the batch shares")
	}
}
