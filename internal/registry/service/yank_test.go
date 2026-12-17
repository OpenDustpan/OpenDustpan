package service_test

import (
	"errors"
	"testing"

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

func TestRegistryYankKeepsDownload(t *testing.T) {
	t.Parallel()
	e, rel := lifecycleProvider(t)
	ctx := t.Context()
	move := registry.Move{Address: rel.Address, Version: rel.Version, Target: registry.Retracted}
	if err := e.svc.ChangeState(ctx, e.caller, move, "bad default"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.MirrorIndex(ctx, acme, rel.Address.Name); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("index after yank: %v", err)
	}
	_, body, err := e.svc.Open(ctx, acme, rel.Address.Name, rel.Version, rel.Archives[0].SHA256)
	if err != nil {
		t.Fatal(err)
	}
	closeQuietly(body)
}
