package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CheckRecordClientEncrypted checks RecordClientEncrypted on the finalized version id,
// which has no client-encryption bit. Only a restore of a portable backup makes such a
// row, so the test of each adapter calls it after one. ns is the namespace of the version.
func CheckRecordClientEncrypted(
	t *testing.T, s WorkspaceStore, id workspace.StateVersionID, ns namespace.Name,
) {
	t.Helper()

	// The restore raised the failover version, so the fence comes from the store.
	owner, err := s.GetNamespace(t.Context(), ns)
	if err != nil {
		t.Fatalf("GetNamespace = %v", err)
	}

	fence := owner.Fence()

	sv, err := s.GetStateVersion(t.Context(), id)
	if err != nil {
		t.Fatalf("GetStateVersion = %v", err)
	}

	if err := s.RecordClientEncrypted(t.Context(), sv, fence); !errors.Is(err, workspace.ErrInvalidState) {
		t.Fatalf("record of an unknown bit = %v, want ErrInvalidState", err)
	}

	sv.ClientEncrypted = workspace.ClientEncryptedYes

	stale := fence
	stale.FailoverVersion--

	if err := s.RecordClientEncrypted(t.Context(), sv, stale); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("record under a stale fence = %v, want ErrFenced", err)
	}

	otherContent, otherWorkspace := sv, sv
	otherContent.Content += "x"
	otherWorkspace.Workspace += "x"

	for _, wrong := range []*workspace.StateVersion{&otherContent, &otherWorkspace} {
		if err := s.RecordClientEncrypted(t.Context(), *wrong, fence); err != nil {
			t.Fatalf("record for another row = %v, want no error", err)
		}
	}

	wantClientEncrypted(t, s, id, workspace.ClientEncryptedUnknown)

	if err := s.RecordClientEncrypted(t.Context(), sv, fence); err != nil {
		t.Fatalf("record = %v", err)
	}

	wantClientEncrypted(t, s, id, workspace.ClientEncryptedYes)

	// A known bit never changes.
	sv.ClientEncrypted = workspace.ClientEncryptedNo

	if err := s.RecordClientEncrypted(t.Context(), sv, fence); err != nil {
		t.Fatalf("second record = %v", err)
	}

	wantClientEncrypted(t, s, id, workspace.ClientEncryptedYes)
}

// wantClientEncrypted checks the stored bit of the version id.
func wantClientEncrypted(
	t *testing.T, s workspace.StateStore, id workspace.StateVersionID, want workspace.ClientEncrypted,
) {
	t.Helper()

	sv, err := s.GetStateVersion(t.Context(), id)
	if err != nil || sv.ClientEncrypted != want {
		t.Fatalf("stored bit = %d, %v; want %d", sv.ClientEncrypted, err, want)
	}
}
