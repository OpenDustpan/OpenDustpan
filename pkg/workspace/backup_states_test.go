package workspace_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// readAll reads and closes r.
func readAll(t *testing.T, r io.ReadCloser) ([]byte, error) {
	t.Helper()

	got, readErr := io.ReadAll(r)
	if closeErr := r.Close(); closeErr != nil {
		t.Errorf("close: %v", closeErr)
	}

	if readErr != nil {
		return got, fmt.Errorf("read: %w", readErr)
	}

	return got, nil
}

// TestStateBlobPageOpensWithoutSingleReads proves that a page opens each
// sealed blob it loaded with the bytes of a single open, and that the open of
// the page reads no state version and no workspace on its own.
func TestStateBlobPageOpensWithoutSingleReads(t *testing.T) {
	t.Parallel()

	f := newSealedFixture(t)
	contents := []string{
		`{"version":4,"outputs":{"a":{"sensitive":true,"value":"state-a"}}}`,
		`{"version":4,"outputs":{"b":{"sensitive":true,"value":"state-b"}}}`,
		`{"version":4,"outputs":{"c":{"sensitive":true,"value":"state-c"}}}`,
	}
	keys := make([]blob.Key, 0, len(contents))
	versions := make([]workspace.StateVersion, 0, len(contents))

	for i, content := range contents {
		sv := uploadSealedStateAtSerial(t, f, content, "out", int64(i+1))
		versions = append(versions, sv)
		keys = append(keys, sv.Content)
	}

	before := f.store.singleReads.Load()

	page, err := f.states(t).PrepareStateBlobs(t.Context(), keys)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	for i, sv := range versions {
		opened, openErr := page.OpenStateBlob(t.Context(), sv.Content)
		if openErr != nil {
			t.Fatalf("open version %d: %v", i, openErr)
		}

		got, readErr := readAll(t, opened)
		if readErr != nil || string(got) != contents[i] {
			t.Fatalf("version %d = %q, %v; want %q", i, got, readErr, contents[i])
		}
	}

	if reads := f.store.singleReads.Load() - before; reads != 0 {
		t.Errorf("the page made %d reads of one version or one workspace, want 0", reads)
	}
}

// hostileKeys holds the keys that TestStateBlobPageRefusesHostileKeys sends.
type hostileKeys struct {
	versionA, versionB workspace.StateVersion
	planted            blob.Key
	otherWorkspace     blob.Key
	noVersion          blob.Key
}

// newHostileKeys uploads two sealed versions, and builds the keys that no honest
// caller sends: the sealed bytes of version a planted under a key of version b,
// a key of another workspace, and a key of a version that does not exist.
func newHostileKeys(t *testing.T, f fixture) hostileKeys {
	t.Helper()

	svA := uploadSealedStateAtSerial(
		t,
		f,
		`{"version":4,"outputs":{"a":{"sensitive":true,"value":"state-a"}}}`,
		"out-a",
		1,
	)
	svB := uploadSealedStateAtSerial(
		t,
		f,
		`{"version":4,"outputs":{"b":{"sensitive":true,"value":"state-b"}}}`,
		"out-b",
		2,
	)

	sealedA, readErr := readSealedBlobBytes(t, f, svA)
	if readErr != nil {
		t.Fatalf("read sealed blob of version a: %v", readErr)
	}

	parts := strings.Split(svB.Content.String(), "/")
	if len(parts) != 6 {
		t.Fatalf("content key = %q, want 6 segments", svB.Content)
	}

	withSegment := func(index int, value string) blob.Key {
		changed := slices.Clone(parts)
		changed[index] = value

		key, err := blob.ParseKey(strings.Join(changed, "/"))
		if err != nil {
			t.Fatalf("key with segment %d = %q: %v", index, value, err)
		}

		return key
	}

	planted := withSegment(5, "swapped")
	if err := f.blobs.Put(t.Context(), planted, bytes.NewReader(sealedA)); err != nil {
		t.Fatalf("put planted blob: %v", err)
	}

	return hostileKeys{
		versionA:       svA,
		versionB:       svB,
		planted:        planted,
		otherWorkspace: withSegment(3, ident.NewID("ws-")),
		noVersion:      withSegment(4, ident.NewID("sv-")),
	}
}

// TestStateBlobPageRefusesHostileKeys sends hostile keys to the page: the
// sealed bytes of one version planted under the key of another, a key of a
// version that does not exist, and a key that names another workspace. Each
// opens nothing, as it does through BackupStates.OpenStateBlob.
func TestStateBlobPageRefusesHostileKeys(t *testing.T) {
	t.Parallel()

	f := newSealedFixture(t)
	ctx := t.Context()
	hostile := newHostileKeys(t, f)

	page, err := f.states(t).PrepareStateBlobs(ctx, []blob.Key{
		hostile.versionA.Content, hostile.versionB.Content, hostile.planted, hostile.otherWorkspace, hostile.noVersion,
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	swapped, err := page.OpenStateBlob(ctx, hostile.planted)
	if err != nil {
		t.Fatalf("open planted key: %v", err)
	}

	got, swapErr := readAll(t, swapped)
	if !errors.Is(swapErr, workspace.ErrSealedContent) || bytes.Contains(got, []byte("state-a")) {
		t.Errorf("planted blob = %q, %v; want ErrSealedContent and no plain content", got, swapErr)
	}

	if _, err = page.OpenStateBlob(ctx, hostile.otherWorkspace); err == nil {
		t.Error("open of a key that names another workspace succeeded, want a refusal")
	}

	type namedOwner interface {
		error
		StateOwner() string
	}
	if named, ok := errors.AsType[namedOwner](err); !ok || !strings.Contains(named.StateOwner(), f.ws.ID.String()) {
		t.Error("a mismatched key lost the workspace of the row")
	}

	if _, err = page.OpenStateBlob(ctx, hostile.noVersion); !errors.Is(err, workspace.ErrStateVersionNotFound) {
		t.Errorf("open of a missing version: err = %v, want ErrStateVersionNotFound", err)
	}
}

// TestOpenStateBlobRefusesAWorkspaceRowOfAnotherID sends the open a workspace
// row whose ID is not the workspace of the state version, as a faulty store
// could return it. The open refuses before it reads the blob: the error is
// ErrStateVersionNotFound, and the refusal goes to the audit log.
func TestOpenStateBlobRefusesAWorkspaceRowOfAnotherID(t *testing.T) {
	t.Parallel()

	f := newSealedFixture(t)
	sv := uploadSealedStateAtSerial(
		t,
		f,
		`{"version":4,"outputs":{"a":{"sensitive":true,"value":"state-a"}}}`,
		"out-a",
		1,
	)

	other := f.ws
	other.ID = workspace.ID(ident.NewID("ws-"))

	f.store.mu.Lock()
	f.store.workspaces[f.ws.ID] = other
	f.store.mu.Unlock()

	before := len(f.refusals.All())

	reader, err := f.states(t).OpenStateBlob(t.Context(), sv.Content)
	if err == nil {
		if closeErr := reader.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}

		t.Fatal("open with the row of another workspace succeeded, want a refusal")
	}

	if !errors.Is(err, workspace.ErrStateVersionNotFound) {
		t.Errorf("open with the row of another workspace: err = %v, want ErrStateVersionNotFound", err)
	}

	if got := len(f.refusals.All()) - before; got != 1 {
		t.Errorf("open with the row of another workspace recorded %d refusals, want 1", got)
	}
}

// TestBackupStatesNeedsItsPorts proves that a BackupStates without the service or
// without the read of the owners is a construction error, and that the service
// itself has no read of a deleted workspace: a handler that holds the service
// cannot reach one.
func TestBackupStatesNeedsItsPorts(t *testing.T) {
	t.Parallel()

	f := newSealedFixture(t)

	if _, err := (*workspace.Service)(nil).ForBackup(f.store); !errors.Is(err, workspace.ErrNoStateOwners) {
		t.Errorf("no service: err = %v, want ErrNoStateOwners", err)
	}

	if _, err := f.svc.ForBackup(nil); !errors.Is(err, workspace.ErrNoStateOwners) {
		t.Errorf("no owners: err = %v, want ErrNoStateOwners", err)
	}

	if _, ok := any(f.svc).(workspace.StateOwners); ok {
		t.Error("the workspace service reads the owners of deleted workspaces, want only the backup to do so")
	}
}
