package storetest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/registry"
)

// testBlobHoldRestore proves that a restore ends the hold of a publish that
// started before it. The restore can bring back a state in which the sweep
// deleted a blob of that publish, so its release must not be stored.
func testBlobHoldRestore(t *testing.T, newRig StoredBlobBackupFactory) {
	t.Helper()

	ctx := t.Context()
	in := newStoredBlobInput(t)
	rig := newRig(t, in)
	ns := newNamespace(t, rig.Keys, "acme")
	makeDataKey(t, rig, ns, in.Key)

	hash := strings.Repeat("d", registry.SHA256Length)

	hold, err := registry.NewBlobHold([]string{hash})
	if err != nil {
		t.Fatalf("new hold: %v", err)
	}

	if err = rig.Registry.HoldBlobs(ctx, hold, ns.Fence()); err != nil {
		t.Fatalf("hold the blob: %v", err)
	}

	id := backup.ID(ident.NewID("bkp-"))
	if _, err = rig.Backups.Run(ctx, id); err != nil {
		t.Fatalf("run backup: %v", err)
	}

	req := restoreRequest(id)
	req.Force = true
	restoreID := backup.RestoreID(ident.NewID("rst-"))

	if err = rig.Restores.Start(ctx, restoreID, req); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitItemKeyRestore(t, rig.Restores, restoreID)

	after, err := rig.Keys.GetNamespace(ctx, ns.Name)
	if err != nil {
		t.Fatalf("get the restored namespace: %v", err)
	}

	rel := registry.Release{
		State: registry.Published, PublishedAt: now(), PublishedBy: "al", Version: "1.0.0",
		Address:  registry.Address{Namespace: ns.Name, Kind: registry.KindModule, Name: "net", System: "aws"},
		SumsFile: "", SumsSHA256: "", SignatureFile: "", SignatureSHA256: "", KeyFingerprint: "", Protocols: nil,
		Archives: []registry.Archive{{Platform: "", FileName: "net.zip", SHA256: hash, Size: 1, H1: ""}},
		Files:    nil,
	}

	err = rig.Registry.Publish(ctx, rel, hold, after.Fence(), gateEntry(ns.Name, "registry:publish"))
	if !errors.Is(err, registry.ErrHoldEnded) {
		t.Fatalf("Publish with a hold from before the restore = %v, want ErrHoldEnded", err)
	}
}
