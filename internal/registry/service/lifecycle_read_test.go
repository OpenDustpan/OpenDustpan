package service_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

func TestRegistryReleaseListShow(t *testing.T) {
	t.Parallel()
	e, rel := lifecycleProvider(t)
	ctx := t.Context()
	for _, state := range []registry.State{registry.Deprecated, registry.Retracted, registry.Revoked} {
		move := registry.Move{Address: rel.Address, Version: rel.Version, Target: state}
		if err := e.svc.ChangeState(ctx, e.caller, move, "bad release"); err != nil {
			t.Fatal(err)
		}
		for _, include := range []bool{false, true} {
			got, err := e.svc.ListReleases(ctx, e.caller, acme, service.ListOptions{Include: include})
			if err != nil || (len(got) == 1) != (include || state == registry.Deprecated) {
				t.Fatalf("list %v include %t = %d, %v", state, include, len(got), err)
			}
		}
		got, err := e.svc.ShowRelease(ctx, e.caller, rel.Address, rel.Version)
		if err != nil || got.State != state || got.SumsSHA256 != rel.SumsSHA256 ||
			got.KeyFingerprint != rel.KeyFingerprint {
			t.Fatalf("show %v = %v, %v", state, got.State, err)
		}
	}
}

func TestRegistryKeysList(t *testing.T) {
	t.Parallel()
	e, rel := lifecycleProvider(t)
	keys, err := e.svc.ListKeys(t.Context(), e.caller, acme)
	if err != nil || len(keys) != 1 || keys[0].Key.Fingerprint != rel.KeyFingerprint {
		t.Fatalf("keys = %d, %v", len(keys), err)
	}
	denied := dlNewAuthz(t, nil, testAuthz{deny: map[string]bool{"denied": true}})
	if _, err = denied.svc.ListKeys(t.Context(), callerOf("denied"), acme); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("denied keys: %v", err)
	}
}
