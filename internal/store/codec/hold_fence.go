package codec

import (
	"bytes"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// CheckHoldFence binds the proposed final version to the person's pending
// fence and to an existing plaintext parent. The publication transaction
// checks the current pointer and serial again when it publishes.
func CheckHoldFence(current, staged, next *workspace.StateVersion, by string) error {
	if current.Status != workspace.StatusFinalized || current.Workspace != next.Workspace {
		return workspace.ErrUploadDenied
	}
	if !current.ClientEncrypted.Known() {
		return workspace.ErrStateBitUnknown
	}
	if current.ClientEncrypted.Encrypted() {
		return workspace.ErrClientEncrypted
	}
	if next.Lineage == "" || next.Lineage == current.Lineage || next.Status != workspace.StatusFinalized ||
		next.ClientEncrypted != workspace.ClientEncryptedNo {
		return workspace.ErrUploadDenied
	}

	return checkStagedHoldFence(staged, next, by)
}

func checkStagedHoldFence(staged, next *workspace.StateVersion, by string) error {
	if by == "" || staged.FenceBy != by || next.FenceBy != by || staged.Status != workspace.StatusPending {
		return workspace.ErrUploadDenied
	}
	if !personFence(staged) || !personFence(next) || staged.ClientEncrypted.Encrypted() {
		return workspace.ErrUploadDenied
	}
	// The workspace service uses the creation time of the staged version
	// as its finalization and forced-release time. The store keeps milliseconds.
	if !next.FinalizedAt.Equal(next.CreatedAt) || Millis(next.CreatedAt) != Millis(staged.CreatedAt) {
		return workspace.ErrUploadDenied
	}
	if !sameHoldContent(staged, next) {
		return workspace.ErrUploadDenied
	}

	return nil
}

func personFence(v *workspace.StateVersion) bool {
	return v.Sealed && v.Content != "" && v.Upload.IsZero() && v.Origin.Job == "" && v.RestoredFrom == "" &&
		v.LockID == "" && v.Holder == "" && !v.Force && !v.UnlockedWrite
}

func sameHoldContent(a, b *workspace.StateVersion) bool {
	return a.Workspace == b.Workspace && a.ID == b.ID && a.Content == b.Content && a.Lineage == b.Lineage &&
		a.Serial == b.Serial && a.MD5 == b.MD5 && bytes.Equal(a.Outputs, b.Outputs)
}
