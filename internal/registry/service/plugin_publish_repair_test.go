package service_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/registry"
)

// TestPluginPublish_RepeatDoesNotRepairDamagedBlob records what a repeat
// publish of the same version does to a stored archive that is damaged: it
// returns the first release and leaves the damaged bytes in place, because a
// content key that exists is kept. The documentation and the 403 text of the
// download route therefore name a new version as the fix. It fails when a
// repeat publish starts to replace a damaged blob.
func TestPluginPublish_RepeatDoesNotRepairDamagedBlob(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	set := pubBuildSet(t, sg, pubLinux)

	rel, err := pubPublish(t, e, set)
	if err != nil {
		t.Fatalf("first publish = %v", err)
	}

	view, err := blob.NewScoped(e.blobs, e.ids[acme])
	if err != nil {
		t.Fatalf("scope the blob store: %v", err)
	}

	key, err := registry.BlobKey(e.ids[acme], rel.Archives[0].SHA256)
	if err != nil {
		t.Fatalf("content key: %v", err)
	}

	damaged := []byte("damaged bytes")
	if err = view.Delete(context.Background(), key); err != nil {
		t.Fatalf("delete the blob: %v", err)
	}

	if err = view.Put(context.Background(), key, bytes.NewReader(damaged)); err != nil {
		t.Fatalf("put the damaged blob: %v", err)
	}

	if _, err = pubPublish(t, e, set); err != nil {
		t.Fatalf("repeat publish = %v, want the first release", err)
	}

	r, err := view.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("open the blob: %v", err)
	}

	defer func() {
		if closeErr := r.Close(); closeErr != nil {
			t.Errorf("close the blob: %v", closeErr)
		}
	}()

	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read the blob: %v", err)
	}

	if !bytes.Equal(got, damaged) {
		t.Fatal("a repeat publish replaced the damaged blob: the page and the 403 text name another fix")
	}
}
