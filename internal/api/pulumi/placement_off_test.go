package pulumi_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPlacementOffRefusalIsAudited proves that a handler with no Placer
// refuses a stack create, makes no stack and writes one denied entry that
// gives the reason.
func TestPlacementOffRefusalIsAudited(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	h, stores := newPlacingHandler(t, selectiveAuthorizer{deny: nil}, log,
		stategate.Off("the test keeps no gates"), nil)

	rec := postStack(t, h, "web", unknownStackName)
	if rec.Code == http.StatusOK || rec.Code == http.StatusCreated {
		t.Fatalf("create with no placer answers %d, want a refusal", rec.Code)
	}

	entries, err := log.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil || len(entries.Entries) != 1 {
		t.Fatalf("refusal audit has %d entries, %v, want 1", len(entries.Entries), err)
	}

	e := entries.Entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionCollectionCreateUnit) ||
		e.Namespace != "acme" || !strings.HasPrefix(e.Reason, "placement is not configured") {
		t.Errorf("refusal audit = %+v, want a denied entry with the reason %q", e, "placement is not configured")
	}

	if len(stores.created) != 0 {
		t.Fatal("a refused placement created a stack")
	}
}
