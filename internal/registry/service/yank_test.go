package service_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/registry"
)

func lifecycleProvider(t *testing.T) (*env, registry.Release) {
	t.Helper()
	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)
	rel, err := e.publish(t, acme, buildSet(t, sg, "payments", "1.0.0", "linux_amd64"))
	if err != nil {
		t.Fatal(err)
	}
	return e, rel
}

// TestRegistryYankKeepsDownload yanks a plugin version: the default list
// leaves it out, and a pinned download still works.
func TestRegistryYankKeepsDownload(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindPlugin, []byte("plugin"))
	ctx := t.Context()
	move := registry.Move{Address: rel.Address, Version: rel.Version, Target: registry.Retracted}
	if err := e.svc.ChangeState(ctx, e.caller, move, "bad default"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.ListReleases(ctx, e.caller, acme, service.ListOptions{Include: false}); err != nil ||
		len(got) != 0 {
		t.Fatalf("default list after yank = %d, %v", len(got), err)
	}
	ref, err := e.svc.ResolvePluginArchive(ctx, e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("pinned download after yank: %v", err)
	}
	archive, err := e.svc.StreamPluginArchive(ctx, e.caller, ref)
	if err != nil {
		t.Fatalf("stream after yank: %v", err)
	}
	closeQuietly(archive)
}

// TestRegistryYankRefusedForOpenTofu checks that a yank of a provider or a
// module version answers registry.ErrYankUnsupported, keeps the state and
// writes one denied entry in the namespace. It fails when the check of the
// service is removed: the store fake of these tests applies every move.
func TestRegistryYankRefusedForOpenTofu(t *testing.T) {
	t.Parallel()
	for _, kind := range []registry.Kind{registry.KindProvider, registry.KindModule} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			e, rel := refusedMoveRelease(t, kind)
			move := registry.Move{Address: rel.Address, Version: rel.Version, Target: registry.Retracted}
			err := e.svc.ChangeState(t.Context(), e.caller, move, "bad default")
			if !errors.Is(err, registry.ErrYankUnsupported) {
				t.Fatalf("yank of a %s: %v", kind, err)
			}
			got, getErr := e.store.Get(t.Context(), rel.Address, rel.Version)
			if getErr != nil || got.State != registry.Published {
				t.Fatalf("state after the refused yank = %v, %v", got.State, getErr)
			}
			checkRefusedMove(t, e.aud, 1, registry.Retracted, "yank unsupported for this kind")
		})
	}
}
