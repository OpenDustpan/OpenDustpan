package storetest

import (
	"encoding/json"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type authorizedWorkspaceStore interface {
	holdCommitStore
	changeholdsvc.CommitStore
	audit.Store
}

// Exercise the same sealer, blob store and database through both services.
func testAuthorizedWorkspaceRelease(t *testing.T, world ChangeHoldWorld) {
	t.Helper()
	s, ok := world.Workspaces.(authorizedWorkspaceStore)
	if !ok {
		t.Fatalf("no authorized release store on %T", world.Workspaces)
	}
	cfg := workspaceConfigOver(t, s)
	svc, configErr := workspace.NewService(cfg)
	if configErr != nil {
		t.Fatal(configErr)
	}
	ctx := t.Context()
	ns, w := holdWorkspace(t, world)
	if _, err := svc.Lock(ctx, w.ID, "alice", "apply"); err != nil {
		t.Fatal(err)
	}
	cur := pushThrough(t, svc, w.ID, 1, `{"version":4,"lineage":"l1","serial":1,"marker":"original"}`)
	if _, err := svc.Unlock(ctx, w.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	world.Exec(t, openHoldOfJob(w.ID.String(), lostJob))
	world.Exec(
		t,
		"UPDATE change_holds SET tool = 'opentofu', namespace_id = (SELECT id FROM namespaces WHERE name = 'acme')",
	)

	var in changehold.Release
	in.Unit = releaseTarget(t, w.Ref, w.ID, workspace.InventoryTool)
	in.Fence = ns.Fence()
	in.Principal.Kind, in.Principal.Subject, in.Principal.Admin = identity.KindPerson, "admin", true
	in.By.Channel = audit.ChannelAPI
	in.Request = changehold.ReleaseRequest{Jobs: []string{lostJob}, Reason: releaseReason}
	service := changeholdsvc.NewReleaseService(
		changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s},
		&cfg,
		s,
	)
	if err := service.Release(ctx, &in); err != nil {
		t.Fatalf("authorized workspace release: %v", err)
	}
	if err := service.Release(ctx, &in); !errors.Is(err, changehold.ErrNone) {
		t.Fatalf("replayed release: %v", err)
	}
	after, err := s.CurrentStateVersion(ctx, w.ID)
	if err != nil || after.ID == cur.ID || after.Lineage == cur.Lineage || !after.Sealed || after.FenceBy != "admin" {
		t.Fatalf("expected a sealed fence by the checked person: %v", err)
	}
	checkSealedHoldState(t, svc, cur)
	checkSealedHoldState(t, svc, after)
}

func checkSealedHoldState(t *testing.T, svc *workspace.Service, sv workspace.StateVersion) {
	t.Helper()
	r, err := svc.Open(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Lineage string `json:"lineage"`
		Marker  string `json:"marker"`
	}
	decodeErr := json.NewDecoder(r).Decode(&body)
	closeErr := r.Close()
	if decodeErr != nil || closeErr != nil || body.Lineage != sv.Lineage || body.Marker != "original" {
		t.Fatalf("fence lost state or disagrees with metadata: %v, %v", decodeErr, closeErr)
	}
}
