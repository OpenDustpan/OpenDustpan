package identity_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestNoPhaseGivesAnAccessAction proves that the lists of the phases hold none of
// the actions that a job token never gets.
func TestNoPhaseGivesAnAccessAction(t *testing.T) {
	t.Parallel()

	never := identity.JobTokenNeverActions()

	for _, a := range slices.Concat(identity.JobTokenPlanActions(), identity.JobTokenApplyActions()) {
		if slices.Contains(never, a) {
			t.Errorf("a phase gives %s, which a job token never gets", a)
		}
	}

	for _, a := range never {
		if !slices.Contains(identity.Actions(), a) {
			t.Errorf("%s is not an action of the server", a)
		}
	}
}

// otherManageActions returns the actions with "manage" in the name that change no
// access. The value says what they change.
func otherManageActions() map[identity.Action]string {
	return map[identity.Action]string{
		identity.ActionUnitManage:                    "the unit itself",
		identity.ActionProfileManage:                 "a profile",
		identity.ActionRegistryManage:                "a package of the registry",
		identity.ActionNamespaceManageAgentRuns:      "a run of the agent",
		identity.ActionNamespaceManageFreezes:        "a freeze",
		identity.ActionNamespaceManageNotifications:  "a destination of notifications",
		identity.ActionNamespaceManagePlacementRules: "the collection of a new unit",
		identity.ActionNamespaceManageSweeps:         "a sweep",
		identity.ActionCallerManageAgentOptIns:       "an own choice about the agent",
		identity.ActionCallerManagePreferences:       "an own preference",
	}
}

// TestEachManageActionHasADecision fails for a new action that manages something
// until a change puts it in one of the two lists.
func TestEachManageActionHasADecision(t *testing.T) {
	t.Parallel()

	never, other := identity.JobTokenNeverActions(), otherManageActions()

	for _, a := range identity.Actions() {
		manages := strings.Contains(string(a), ":manage")
		if manages && !slices.Contains(never, a) && other[a] == "" {
			t.Errorf("%s has no decision: put it in JobTokenNeverActions, or say here what it changes", a)
		}

		if slices.Contains(never, a) && other[a] != "" {
			t.Errorf("%s is in both lists", a)
		}
	}
}

// TestRefuseJobAction asks for an access action, for another action that no phase
// has and for a read with each mark of a job token, and as a person.
func TestRefuseJobAction(t *testing.T) {
	t.Parallel()

	var person identity.Principal

	person.Subject = "ada"

	both, onlyJob, onlyCredential := person, person, person
	both.JobID, both.Credential = "job-1", identity.CredentialJobToken
	onlyJob.JobID = "job-1"
	onlyCredential.Credential = identity.CredentialJobToken

	for name, tc := range map[string]struct {
		p      identity.Principal
		action identity.Action
		refuse bool
	}{
		"job token":            {both, identity.ActionUnitManageAccess, true},
		"job ID only":          {onlyJob, identity.ActionUnitManageAccess, true},
		"credential only":      {onlyCredential, identity.ActionUnitManageAccess, true},
		"job token, delete":    {both, identity.ActionUnitManage, true},
		"job ID only, cancel":  {onlyJob, identity.ActionJobCancel, true},
		"credential, profile":  {onlyCredential, identity.ActionProfileManage, true},
		"job token, unknown":   {both, "unit:unknown", true},
		"job token that reads": {both, identity.ActionUnitRead, false},
		"person":               {person, identity.ActionUnitManageAccess, false},
	} {
		err := identity.RefuseJobAction(&tc.p, tc.action, identity.ServerObject())
		if tc.refuse != errors.Is(err, identity.ErrJobTokenPhase) || !tc.refuse && err != nil {
			t.Errorf("%s: RefuseJobAction = %v, want a refusal: %t", name, err, tc.refuse)
		}

		if err := identity.RefuseJobChange("", &tc.p); (err != nil) != tc.p.ClaimsJob() {
			t.Errorf("%s: RefuseJobChange = %v, want a refusal: %t", name, err, tc.p.ClaimsJob())
		}
	}

	if err := identity.RefuseJobChange("job-1", &person); !errors.Is(err, identity.ErrJobTokenPhase) {
		t.Errorf("RefuseJobChange with the job of the entry = %v, want ErrJobTokenPhase", err)
	}
}
