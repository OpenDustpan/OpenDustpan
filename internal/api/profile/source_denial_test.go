package profile_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	profileapi "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/profile"
)

// sourceRefusalError is the refusal of the source at the place "p" with a cause.
type sourceRefusalError struct{ causes []error }

func (sourceRefusalError) Error() string { return "refused" }

func (s sourceRefusalError) Unwrap() []error {
	return append([]error{&profile.SourceError{Path: "p"}}, s.causes...)
}

// TestSourceRefusalKeepsItsCause gives each cause of a 403 to the refusal of a
// source. Only a missing action has the place and the action. Every other cause
// keeps its own code.
func TestSourceRefusalKeepsItsCause(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "hidden-name")
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	missing := &identity.DeniedError{Subject: "al", Action: identity.ActionUnitReadOutputs, Object: unit}

	for name, tc := range map[string]struct {
		causes []error
		want   string
	}{
		"a missing action": {
			[]error{missing},
			`{"message":"p: you need the action unit:read-outputs on this stack or workspace","code":403,` +
				`"errorCode":"access.denied","errorArgs":{"action":"unit:read-outputs","objectKind":"unit"}}`,
		},
		"a refused flag too": {
			[]error{&profile.FlagError{Changes: []string{"values.a"}}, missing},
			`{"message":"p: you need the action unit:read-outputs on this stack or workspace","code":403,` +
				`"errorCode":"access.denied","errorArgs":{"action":"unit:read-outputs","objectKind":"unit"}}`,
		},
		"a refused routing too": {
			[]error{&profile.RoutingError{Changes: []string{"backend"}, MissingIDs: nil}, missing},
			`{"message":"p: you need the action unit:read-outputs on this stack or workspace","code":403,` +
				`"errorCode":"access.denied","errorArgs":{"action":"unit:read-outputs","objectKind":"unit"}}`,
		},
		"an address": {
			[]error{missing, ipallow.ErrAddressNotAllowed},
			`{"message":"forbidden","code":403,"errorCode":"access.ip-not-allowed"}`,
		},
		"an access limit": {
			[]error{missing, gate.ErrLimited},
			`{"message":"forbidden","code":403,"errorCode":"gate.limited"}`,
		},
		"a denial with no action": {
			[]error{identity.ErrDenied},
			`{"message":"forbidden","code":403,"errorCode":"access.denied"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			profileapi.WriteError(t.Context(), rec, sourceRefusalError{causes: tc.causes})

			if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusForbidden || got != tc.want {
				t.Errorf("answer = %d %s, want 403 %s", rec.Code, got, tc.want)
			}
		})
	}
}
