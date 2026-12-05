package server_test

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// denyHousekeepingGuard is a principal.Guard that refuses a change of a
// principal of the housekeeping family, as the access guard does for a caller
// without manage-access. The grant check itself is tested in pkg/access.
type denyHousekeepingGuard struct{ allowAllGuard }

func (denyHousekeepingGuard) CheckPrincipalGrants(_ context.Context, _ identity.Principal, id string) error {
	if strings.HasPrefix(id, "prn-housekeeping-") {
		return identity.ErrDenied
	}

	return nil
}

// TestRefusedDisableOfAHousekeepingPrincipalWritesTheDenial proves that the
// route of the disable and of the enable answers 403 for a guard refusal,
// leaves the principal as it was, and writes one failure entry on the object
// of the principal in the audit log of @server.
func TestRefusedDisableOfAHousekeepingPrincipalWritesTheDenial(t *testing.T) {
	t.Parallel()

	st := openServerTemplateStore(t, filepath.Join(t.TempDir(), "dustpan.db"))

	svc, err := principal.NewService(principal.Config{
		Store:      st,
		Guard:      denyHousekeepingGuard{allowAllGuard: allowAllGuard{}},
		GroupReach: allowAllReach{},
		Namespaces: nil,
		Tokens:     nil,
		TempAdmins: nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	principalSessions.Store(svc, newStoreSessions(t, st))

	h := newAuditedPrincipalHandler(t, svc, st)
	id := principal.HousekeepingPurposes()[0].ID()

	for _, verb := range []string{"disable", "enable"} {
		mustCall(t, h, apiCall{
			http.MethodPost, "/api/server/principals/" + id + "/" + verb, "", http.StatusForbidden,
		}, nil)
	}

	p, err := st.GetPrincipal(t.Context(), id)
	if err != nil || !p.DisabledAt.IsZero() {
		t.Fatalf("principal %s after the refusals = %+v, %v; want it enabled", id, p, err)
	}

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	var failures int

	for _, e := range listing.Entries {
		if e.Action == "server:manage-principals" && e.Object == "principal:"+id && e.Outcome == audit.OutcomeFailure {
			failures++
		}
	}

	if failures != 2 {
		t.Fatalf(
			"failure entries on principal:%s = %d, want 2 (one for each refusal): %+v",
			id,
			failures,
			listing.Entries,
		)
	}
}
