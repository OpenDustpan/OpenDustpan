package codec

import (
	"crypto/md5" //nolint:gosec // The TFE protocol names state by MD5 for integrity, not security.
	"encoding/json"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// WorkspaceRow is the column representation of a workspace. An unlocked
// workspace keeps empty lock columns and a zero locked-at time. A workspace
// without state keeps an empty current state version ID.
type WorkspaceRow struct {
	Namespace           string
	NamespaceID         string
	Name                string
	ID                  string
	LockID              string
	LockHolder          string
	LockReason          string
	LockTokenID         string
	LockJobID           string
	CurrentStateVersion string
	Revision            int64
	LockedAtMs          int64
	CreatedAtMs         int64
	UpdatedAtMs         int64
	AllowForcedWrites   bool
	AllowUnlockedWrites bool
	// The record of the last released lock. A workspace without a record
	// keeps empty text columns and a zero time.
	LastReleaseLockID string
	LastReleaseHolder string
	LastReleaseBy     string
	LastReleaseKind   string
	LastReleaseAtMs   int64
}

// StateVersionRow is the column representation of a state version. The upload
// capability is a digest only. Unset times are 0 and a pending version keeps
// an empty content key and size 0. RestoredFrom is empty unless the version
// restores another one. SensitiveMarks holds the kept secret paths as JSON,
// or nil when the version keeps none. ClientEncrypted is the client-encryption
// bit: nil is the NULL column of a version stored before the server kept it.
type StateVersionRow struct {
	ID                string
	WorkspaceID       string
	Holder            string
	LockID            string
	Lineage           string
	Status            string
	ContentKey        string
	UploadDigest      []byte
	Outputs           []byte
	MD5               []byte
	Serial            int64
	Size              int64
	Force             bool
	Sealed            bool
	RestoredFrom      string
	FencedBy          string
	UnlockedWrite     bool
	SensitiveMarks    []byte
	ClientEncrypted   *bool
	CreatedAtMs       int64
	FinalizedAtMs     int64
	UploadExpiresAtMs int64
	OriginJob         string
	OriginAttempt     string
	// ReceivedMD5 is the MD5 of the bytes of the finalized upload. An empty
	// value is a zero receipt: no upload finalized the version.
	ReceivedMD5  []byte
	ReceivedSize int64
}

// ToWorkspaceRow converts a domain workspace into a row. The current state
// version ID is empty here; FinalizeStateVersion sets it with its own query.
func ToWorkspaceRow(w workspace.Workspace) WorkspaceRow {
	return WorkspaceRow{
		Namespace:           w.Ref.Namespace.String(),
		NamespaceID:         w.NamespaceID.String(),
		Name:                w.Ref.Name.String(),
		ID:                  w.ID.String(),
		LockID:              w.Lock.ID,
		LockHolder:          w.Lock.Holder,
		LockReason:          w.Lock.Reason,
		LockTokenID:         w.Lock.TokenID,
		LockJobID:           w.Lock.JobID,
		CurrentStateVersion: "",
		Revision:            w.Revision,
		LockedAtMs:          OptionalMillis(w.Lock.LockedAt),
		CreatedAtMs:         Millis(w.CreatedAt),
		UpdatedAtMs:         Millis(w.UpdatedAt),
		AllowForcedWrites:   w.Overrides.Forced,
		AllowUnlockedWrites: w.Overrides.Unlocked,
		LastReleaseLockID:   w.LastRelease.LockID,
		LastReleaseHolder:   w.LastRelease.Holder,
		LastReleaseBy:       w.LastRelease.By,
		LastReleaseKind:     string(w.LastRelease.Kind),
		LastReleaseAtMs:     OptionalMillis(w.LastRelease.At),
	}
}

// FromWorkspaceRow converts a row into a domain workspace.
func FromWorkspaceRow(row WorkspaceRow) workspace.Workspace {
	return workspace.Workspace{
		CreatedAt: FromMillis(row.CreatedAtMs),
		UpdatedAt: FromMillis(row.UpdatedAtMs),
		Lock: workspace.Lock{
			LockedAt: FromOptionalMillis(row.LockedAtMs),
			ID:       row.LockID,
			Holder:   row.LockHolder,
			Reason:   row.LockReason,
			TokenID:  row.LockTokenID,
			JobID:    row.LockJobID,
		},
		ID:          workspace.ID(row.ID),
		NamespaceID: namespace.ID(row.NamespaceID),
		Ref:         workspace.Ref{Namespace: namespace.Name(row.Namespace), Name: workspace.Name(row.Name)},
		Overrides:   namespace.Overrides{Forced: row.AllowForcedWrites, Unlocked: row.AllowUnlockedWrites},
		Revision:    row.Revision,
		LastRelease: releaseFromRow(row), Origin: identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}
}

// releaseFromRow returns the record of the last release of a workspace row.
// A kind that is not a release kind gives no record, so a row from another
// version or a changed row never matches a repeated request.
//
// Defense in depth: the CHECK of the column refuses such a kind at each
// write, and a restore refuses it before the copy. This check stays so that a
// row that skips both still reads as no record.
func releaseFromRow(row WorkspaceRow) workspace.Release {
	kind := workspace.ReleaseKind(row.LastReleaseKind)
	if !kind.Valid() {
		return workspace.Release{At: time.Time{}, LockID: "", Holder: "", By: "", Kind: ""}
	}

	return workspace.Release{
		At:     FromOptionalMillis(row.LastReleaseAtMs),
		LockID: row.LastReleaseLockID,
		Holder: row.LastReleaseHolder,
		By:     row.LastReleaseBy,
		Kind:   kind,
	}
}

// toStateVersionRow converts a domain state version into a row. It is
// unexported so that no adapter builds a finalize row without the checks of
// FinalizeStateVersionRow and PendingStateVersionRow: those two are the only
// constructors, and a version cannot reach a table without passing one.
func toStateVersionRow(sv workspace.StateVersion) StateVersionRow {
	content := sv.Content.String()
	md5sum := append([]byte{}, sv.MD5[:]...)

	// The column is NOT NULL. A version with no upload capability, such as a
	// fence, stores an empty digest, which reads back as the zero digest.
	upload := []byte{}
	if !sv.Upload.IsZero() {
		upload = append([]byte{}, sv.Upload[:]...)
	}

	outputs := sv.Outputs
	if outputs == nil {
		// NOT NULL is not set on outputs, so nil binds as NULL either way.
		// Keep nil as nil so a round trip preserves the absence of outputs.
		outputs = nil
	}

	marks, err := MarshalSensitiveMarks(sv.SensitiveMarks)
	if err != nil {
		// The marks come from the server itself, so they always encode.
		// Still, never fail a write for them: no marks masks everything.
		marks = nil
	}

	// The column is NOT NULL. A zero receipt stores an empty digest, which
	// reads back as a zero receipt.
	received := []byte{}
	if sv.Received != (workspace.UploadReceipt{MD5: [md5.Size]byte{}, Size: 0}) {
		received = append([]byte{}, sv.Received.MD5[:]...)
	}

	return StateVersionRow{
		ID:                sv.ID.String(),
		WorkspaceID:       sv.Workspace.String(),
		Holder:            sv.Holder,
		LockID:            sv.LockID,
		Lineage:           sv.Lineage,
		Status:            string(sv.Status),
		ContentKey:        content,
		UploadDigest:      upload,
		Outputs:           outputs,
		MD5:               md5sum,
		Serial:            sv.Serial,
		Size:              sv.Size,
		Force:             sv.Force,
		Sealed:            sv.Sealed,
		RestoredFrom:      sv.RestoredFrom.String(),
		FencedBy:          sv.FenceBy,
		UnlockedWrite:     sv.UnlockedWrite,
		SensitiveMarks:    marks,
		ClientEncrypted:   clientEncryptedColumn(sv.ClientEncrypted),
		CreatedAtMs:       Millis(sv.CreatedAt),
		FinalizedAtMs:     OptionalMillis(sv.FinalizedAt),
		UploadExpiresAtMs: Millis(sv.UploadExpiresAt),
		OriginJob:         sv.Origin.Job,
		OriginAttempt:     sv.Attempt().Reveal(),
		ReceivedMD5:       received,
		ReceivedSize:      sv.Received.Size,
	}
}

// clientEncryptedColumn maps the client-encryption bit of a state version to
// its nullable column: an unknown bit binds as NULL, the column of a version
// stored before the server kept the bit.
func clientEncryptedColumn(bit workspace.ClientEncrypted) *bool {
	switch bit {
	case workspace.ClientEncryptedYes:
		encrypted := true

		return &encrypted
	case workspace.ClientEncryptedNo:
		encrypted := false

		return &encrypted
	case workspace.ClientEncryptedUnknown:
		return nil
	}

	return nil
}

// clientEncryptedBit maps the nullable client-encryption column to the bit:
// NULL is the unknown bit of a version stored before the server kept it.
func clientEncryptedBit(column *bool) workspace.ClientEncrypted {
	if column == nil {
		return workspace.ClientEncryptedUnknown
	}

	return workspace.NewClientEncrypted(*column)
}

// FinalizeStateVersionRow converts a state version into the row of its
// finalize. It rejects a version whose client-encryption bit is unknown: every
// version that finalizes holds the bit from the document that made it, so the
// row never finalizes without one. CreateStateVersion uses
// PendingStateVersionRow instead, because a pending version has no bit yet.
func FinalizeStateVersionRow(sv workspace.StateVersion) (StateVersionRow, error) {
	if !sv.ClientEncrypted.Known() {
		return StateVersionRow{}, fmt.Errorf(
			"%w: state version %s", workspace.ErrStateBitUnknown, sv.ID,
		)
	}

	return toStateVersionRow(sv), nil
}

// PendingStateVersionRow converts a pending state version into the row of its
// create. It rejects a version whose status is not pending: CreateStateVersion
// stores pending versions only, and a version with another status must pass
// FinalizeStateVersionRow, which requires the client-encryption bit. Without
// this check a finalized version with no bit would enter through the create
// path and no finalize would ever set its bit.
func PendingStateVersionRow(sv workspace.StateVersion) (StateVersionRow, error) {
	if sv.Status != workspace.StatusPending {
		return StateVersionRow{}, fmt.Errorf(
			"%w: state version %s is %s", workspace.ErrStateNotPending, sv.ID, sv.Status,
		)
	}

	return toStateVersionRow(sv), nil
}

// MarshalSensitiveMarks renders marks as JSON for the column, or nil when
// the version keeps none, so an empty and a missing set read the same.
func MarshalSensitiveMarks(marks workspace.SensitiveMarks) ([]byte, error) {
	if len(marks) == 0 {
		return nil, nil
	}

	raw, err := json.Marshal(marks)
	if err != nil {
		return nil, fmt.Errorf("encode sensitive marks: %w", err)
	}

	return raw, nil
}

// decodeSensitiveMarks reads the kept secret paths of a state version. A
// NULL column reads as no marks. Corrupt JSON fails with ErrCorruptRow, as
// the stored data is corrupt.
func decodeSensitiveMarks(id string, raw []byte) (workspace.SensitiveMarks, error) {
	if len(raw) == 0 {
		return nil, nil //nolint:nilnil // Nil without an error means the version keeps no marks.
	}

	var marks workspace.SensitiveMarks

	if err := json.Unmarshal(raw, &marks); err != nil {
		return nil, fmt.Errorf("%w: state version %s sensitive marks: %w", ErrCorruptRow, id, err)
	}

	return marks, nil
}

// decodeUploadAndContent reads the upload digest and the content key of a row.
// An empty column reads as the zero value.
func decodeUploadAndContent(row StateVersionRow) (token.Digest, blob.Key, error) {
	var (
		upload  token.Digest
		content blob.Key
		err     error
	)

	if len(row.UploadDigest) != 0 {
		upload, err = DecodeDigest(row.UploadDigest)
		if err != nil {
			return upload, content, fmt.Errorf("decode upload of state version %s: %w", row.ID, err)
		}
	}

	if row.ContentKey != "" {
		content, err = blob.ParseKey(row.ContentKey)
		if err != nil {
			return upload, content, fmt.Errorf("decode content of state version %s: %w", row.ID, err)
		}
	}

	return upload, content, nil
}

// FromStateVersionRow converts a row into a domain state version.
func FromStateVersionRow(row StateVersionRow) (workspace.StateVersion, error) {
	if len(row.MD5) != md5.Size {
		return workspace.StateVersion{}, fmt.Errorf(
			"%w: state version %s MD5 has %d bytes", ErrCorruptRow, row.ID, len(row.MD5),
		)
	}

	// The check above bounds the row to the MD5 size, so the conversion holds.
	sum := [md5.Size]byte(row.MD5)

	upload, content, err := decodeUploadAndContent(row)
	if err != nil {
		return workspace.StateVersion{}, err
	}

	status := workspace.StateStatus(row.Status)
	switch status {
	case workspace.StatusPending, workspace.StatusFinalized:
	default:
		return workspace.StateVersion{}, fmt.Errorf("%w: unknown status %q of state version %s",
			ErrCorruptRow, row.Status, row.ID)
	}

	var finalizedAt time.Time
	if row.FinalizedAtMs != 0 {
		finalizedAt = FromMillis(row.FinalizedAtMs)
	}

	marks, err := decodeSensitiveMarks(row.ID, row.SensitiveMarks)
	if err != nil {
		return workspace.StateVersion{}, err
	}

	received, err := decodeUploadReceipt(row)
	if err != nil {
		return workspace.StateVersion{}, err
	}

	sv := workspace.StateVersion{
		CreatedAt:       FromMillis(row.CreatedAtMs),
		FinalizedAt:     finalizedAt,
		UploadExpiresAt: FromMillis(row.UploadExpiresAtMs),
		Upload:          upload,
		ID:              workspace.StateVersionID(row.ID),
		Workspace:       workspace.ID(row.WorkspaceID),
		Holder:          row.Holder,
		LockID:          row.LockID,
		Lineage:         row.Lineage,
		Status:          status,
		Content:         content,
		Outputs:         row.Outputs,
		MD5:             sum,
		Serial:          row.Serial,
		Size:            row.Size,
		Force:           row.Force,
		Sealed:          row.Sealed,
		RestoredFrom:    workspace.StateVersionID(row.RestoredFrom),
		FenceBy:         row.FencedBy, UnlockedWrite: row.UnlockedWrite,
		SensitiveMarks: marks, ClientEncrypted: clientEncryptedBit(row.ClientEncrypted),
		Origin:   identity.StateOrigin{Job: row.OriginJob, Commit: ""},
		Received: received,
	}

	return sv.WithAttempt(identity.StoredJobAttempt(row.OriginAttempt)), nil
}

// decodeUploadReceipt reads the upload receipt of a row. An empty MD5 with a
// size of 0 is a zero receipt. A 16-byte MD5 with a size that is not negative
// is a receipt. Any other row is corrupt: a receipt never falls back to the
// MD5 and size of the stored content.
func decodeUploadReceipt(row StateVersionRow) (workspace.UploadReceipt, error) {
	if row.ReceivedSize < 0 {
		return workspace.UploadReceipt{}, fmt.Errorf(
			"%w: state version %s receipt size is %d", ErrCorruptRow, row.ID, row.ReceivedSize,
		)
	}

	switch len(row.ReceivedMD5) {
	case 0:
		if row.ReceivedSize != 0 {
			return workspace.UploadReceipt{}, fmt.Errorf(
				"%w: state version %s has a receipt size of %d and no receipt MD5",
				ErrCorruptRow, row.ID, row.ReceivedSize,
			)
		}

		return workspace.UploadReceipt{MD5: [md5.Size]byte{}, Size: 0}, nil
	case md5.Size:
		return workspace.UploadReceipt{MD5: [md5.Size]byte(row.ReceivedMD5), Size: row.ReceivedSize}, nil
	default:
		return workspace.UploadReceipt{}, fmt.Errorf(
			"%w: state version %s receipt MD5 has %d bytes", ErrCorruptRow, row.ID, len(row.ReceivedMD5),
		)
	}
}
