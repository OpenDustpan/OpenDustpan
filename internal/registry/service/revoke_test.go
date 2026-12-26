package service_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/registry"
)

func TestRegistryRevokeBlocksDownload(t *testing.T) {
	t.Parallel()
	e, rel := lifecycleProvider(t)
	ctx := t.Context()
	move := registry.Move{Address: rel.Address, Version: rel.Version, Target: registry.Revoked}
	if err := e.svc.ChangeState(ctx, e.caller, move, "unsafe"); err != nil {
		t.Fatal(err)
	}
	_, body, err := e.svc.Open(ctx, acme, rel.Address.Name, rel.Version, rel.Archives[0].SHA256)
	if body != nil {
		closeQuietly(body)
		t.Fatal("revoked file opened")
	}
	if !errors.Is(err, registry.ErrRevoked) {
		t.Fatalf("revoked file: %v", err)
	}
}

func TestRegistryRevokeAfterPluginResolve(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindPlugin, []byte("plugin"))
	ctx := t.Context()
	ref, err := e.svc.ResolvePluginArchive(ctx, e.caller, dlRequest(acme))
	if err != nil {
		t.Fatal(err)
	}
	move := registry.Move{Address: rel.Address, Version: rel.Version, Target: registry.Revoked}
	if err = e.svc.ChangeState(ctx, e.caller, move, "unsafe"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.StreamPluginArchive(ctx, e.caller, ref); !errors.Is(err, registry.ErrRevoked) {
		t.Fatalf("stream after revoke: %v", err)
	}
}

func TestRegistryModuleLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false)
	rel, err := e.publishModule("1.0.0", plainZip(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, state := range []registry.State{registry.Deprecated, registry.Revoked} {
		move := registry.Move{Address: rel.Address, Version: rel.Version, Target: state}
		if err = e.svc.ChangeState(ctx, e.caller, move, "unsafe"); err != nil {
			t.Fatal(err)
		}
		_, indexErr := e.svc.IndexedModuleReleases(ctx, rel.Address, "")
		if (state == registry.Deprecated) != (indexErr == nil) {
			t.Fatalf("module index after %s: %v", state, indexErr)
		}
		// The management list keeps every state, as the provider list does.
		all, listErr := e.svc.ModuleReleases(ctx, rel.Address)
		if listErr != nil || len(all) != 1 || all[0].State != state {
			t.Fatalf("management module list = %v, %v", all, listErr)
		}
		_, body, openErr := e.svc.OpenModuleFile(ctx, rel.Address, rel.Version, rel.Archives[0].SHA256)
		if state == registry.Deprecated {
			if openErr != nil {
				t.Fatal(openErr)
			}
			closeQuietly(body)
		} else if !errors.Is(openErr, registry.ErrRevoked) {
			t.Fatalf("module download: %v", openErr)
		}
	}
}
