package storetest

import (
	"encoding/json"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type authorizedWorkspaceStore interface {
	holdCommitStore
	changeholdsvc.CommitStore
	changeholdsvc.PreviewStore
	audit.Store
}

// Exercise the same sealer, blob store and database through both services.
func testAuthorizedWorkspaceRelease(t *testing.T, world ChangeHoldWorld, want changehold.OpenCode) {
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
	if want == changehold.PreviewUnknown {
		world.Exec(t, "UPDATE change_holds SET open_code = 'future-code'")
	}
	checkReleasePreview(t, s, ns.ID, &in, want)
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
	checkReleasedState(t, s, svc, w.ID, cur)
}

func checkReleasedState(
	t *testing.T,
	s authorizedWorkspaceStore,
	svc *workspace.Service,
	id workspace.ID,
	cur workspace.StateVersion,
) {
	t.Helper()
	after, err := s.CurrentStateVersion(t.Context(), id)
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

func checkReleasePreview(
	t *testing.T,
	s authorizedWorkspaceStore,
	owner namespace.ID,
	in *changehold.Release,
	want changehold.OpenCode,
) {
	t.Helper()
	ctx := t.Context()
	var zero changeholdsvc.PreviewTarget
	if _, err := s.ReleaseOpenings(ctx, zero); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("unissued preview target: %v", err)
	}
	guard := changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s}
	if rows, err := guard.Preview(ctx, s, namespace.NewID(), in); err != nil || len(rows) != 0 {
		t.Fatalf("stale owner: %d rows, %v", len(rows), err)
	}
	stale := *in
	stale.Fence.FailoverVersion++
	if rows, err := guard.Preview(ctx, s, owner, &stale); err != nil || len(rows) != 0 {
		t.Fatalf("stale fence: %d rows, %v", len(rows), err)
	}
	rows, err := guard.Preview(ctx, s, owner, in)
	if err != nil || len(rows) != 1 || rows[0].Job != lostJob || rows[0].Reason != want {
		t.Fatalf("release preview: %d rows, %v", len(rows), err)
	}
	in.Request.Jobs = []string{rows[0].Job}
}
