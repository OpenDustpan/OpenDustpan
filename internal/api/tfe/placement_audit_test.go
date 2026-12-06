package tfe_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPlacementAudit proves that the audit entry of a rule placement names
// the unit, the collection and the rule. The store appends the entry in the
// transaction that makes the workspace, so a failed create writes no entry.
// A refusal writes its denied entry, as TestWorkspaceProjectPlacement proves
// for the refusal that names the unit.
func TestPlacementAudit(t *testing.T) {
	t.Parallel()

	rules, collections := projectRules()
	workspaces := newRecordingWorkspaces()
	h := newPlacedHandler(t, projectPlacer(rules, collections), workspaces)

	if rec := postWorkspaceWithProject(t, h, "web-prod", ""); rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
	}

	e := workspaces.placements[0].Entry
	if e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		t.Fatalf("entry = %+v, want a change of outcome success", e)
	}

	if e.Action != string(identity.ActionCollectionCreateUnit) || e.Subject != "tester" ||
		e.Object != "opentofu:acme/web-prod" {
		t.Fatalf("entry = %+v, want the action, the subject and the unit", e)
	}

	for _, want := range []string{"to=col-rules", "rule=rule-1"} {
		if !strings.Contains(e.Version, want) {
			t.Fatalf("version %q does not hold %q", e.Version, want)
		}
	}
}

// TestPlacementAuditProject proves that the audit entry of a project
// placement names the project and no rule.
func TestPlacementAuditProject(t *testing.T) {
	t.Parallel()

	rules, collections := projectRules()
	workspaces := newRecordingWorkspaces()
	h := newPlacedHandler(t, projectPlacer(rules, collections), workspaces)

	if rec := postWorkspaceWithProject(t, h, "payments-web", "payments"); rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
	}

	e := workspaces.placements[0].Entry
	if e.Outcome != audit.OutcomeSuccess {
		t.Fatalf("entry = %+v, want outcome success", e)
	}

	for _, want := range []string{"to=col-pay", "project=payments"} {
		if !strings.Contains(e.Version, want) {
			t.Fatalf("version %q does not hold %q", e.Version, want)
		}
	}

	if strings.Contains(e.Version, "rule=") {
		t.Fatalf("version %q names a rule, want the project only", e.Version)
	}
}
