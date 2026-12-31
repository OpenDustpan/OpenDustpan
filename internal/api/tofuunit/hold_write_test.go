//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package tofuunit_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/identity/identitytest"
)

// A grant on a sibling unit cannot complete the reads of the held unit.
// Neither mark of a job token may disclose another job, even with all grants.
func TestHoldRefusalReadScopes(t *testing.T) {
	t.Parallel()
	_, obj, person := fixture(t)
	unit := obj.WithUnitID("ws-web")
	held := &changehold.HeldError{
		Noun: "Workspace", Namespace: "acme", Name: "web", UnitID: unit.UnitID(), Job: "job-private", Running: false,
	}
	const sibling = "opentofu:acme/db"
	for name, tc := range map[string]struct {
		namespaceRead, unitRead, jobRead string
		credential                       identity.Credential
		jobID                            string
		showCommand, showJob             bool
	}{
		"all reads":       {"acme", unit.String(), unit.String(), identity.CredentialAccessToken, "", true, true},
		"other namespace": {"other", unit.String(), unit.String(), identity.CredentialAccessToken, "", true, false},
		"other unit":      {"acme", sibling, unit.String(), identity.CredentialAccessToken, "", false, false},
		"other jobs":      {"acme", unit.String(), sibling, identity.CredentialAccessToken, "", true, false},
		"job token":       {"acme", "acme", "acme", identity.CredentialJobToken, "job-reader", true, false},
		"credential only": {"acme", "acme", "acme", identity.CredentialJobToken, "", true, false},
		"job ID only":     {"acme", "acme", "acme", identity.CredentialAccessToken, "job-reader", true, false},
	} {
		p := person
		p.Credential, p.JobID = tc.credential, tc.jobID
		var r tofuunit.Rules
		r.Authz = identitytest.NewPolicyAuthorizer(p.Subject, map[identity.Action][]string{
			identity.ActionNamespaceRead: {tc.namespaceRead},
			identity.ActionUnitRead:      {tc.unitRead},
			identity.ActionJobRead:       {tc.jobRead},
		})
		detail, ok := r.HoldRefusal(t.Context(), p, unit, held)
		if !ok || strings.Contains(detail, held.Job) != tc.showJob ||
			strings.Contains(detail, held.ReleaseCommand()) != tc.showCommand ||
			strings.Contains(detail, unit.UnitID()) != tc.showCommand {
			t.Errorf("%s: got %q, held %t", name, detail, ok)
		}
	}
}
