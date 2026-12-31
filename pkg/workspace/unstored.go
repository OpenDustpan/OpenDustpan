package workspace

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // The TFE protocol names state by MD5 for integrity.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Sentinel errors of the recovery write into a held workspace.
var (
	// ErrUnstoredLate reports a recovery file that arrived after the claim
	// lease ended. It serves only as evidence.
	ErrUnstoredLate = errors.New("the recovery file arrived after the claim lease ended")
	// ErrUnstoredStored reports a receipt that a person already stored.
	ErrUnstoredStored = errors.New("the recovery file was stored already")
	// ErrUnstoredNotHeld reports that the original whole-workspace hold does
	// not stand, or the job still runs, or another writer competes.
	ErrUnstoredNotHeld = errors.New("the workspace hold does not allow the recovery write")
	// ErrUnstoredClaimed reports a job that had an apply claim for a part of
	// the state. A whole file never overwrites a partial claim.
	ErrUnstoredClaimed = errors.New("the job had an apply claim for a part of the state")
	// ErrUnstoredNotNext reports a parent, lineage, serial or digest that does
	// not follow the current version.
	ErrUnstoredNotNext = errors.New("the recovery file does not follow the current state")
)

// StoreUnstored is the request of StateStore.StoreUnstoredState. The caller
// checked the authorization, the receipt and the digest; the store checks the
// rest again in its transaction.
type StoreUnstored struct {
	Fence        namespace.Fence
	Workspace    ID
	Expected     StateVersionID
	Version      StateVersion
	MatchCurrent bool
	SHA256       string
	Size         int64
	Job          string
	Phase        int
	Attempt      string
	Invocation   string
	Actor        string
	Audit        audit.Entry
}

// UnstoredStateStore is the optional store port of a manual recovery write
// into a held workspace.
type UnstoredStateStore interface {
	// StoreUnstoredState writes the kept file as the next version and marks
	// the receipt stored, in one transaction with the fence. It returns
	// ErrNotFound, ErrUnstoredLate, ErrUnstoredStored, ErrUnstoredNotHeld,
	// ErrUnstoredClaimed, ErrUnstoredNotNext or namespace.ErrFenced.
	StoreUnstoredState(ctx context.Context, f namespace.Fence, s StoreUnstored) (Workspace, error)
}

// UnstoredInstall is the request of Service.InstallUnstoredState.
type UnstoredInstall struct {
	Fence      namespace.Fence
	Workspace  ID
	Expected   StateVersionID
	SHA256     string
	Body       []byte
	Job        string
	Phase      int
	Attempt    string
	Invocation string
	Actor      string
	Audit      audit.Entry
}

// InstallUnstoredState validates the kept file bytes against the current
// state and the receipt, seals them and writes them as the next version in
// one fenced transaction with the hold and receipt checks. The hold stays.
//
//nolint:cyclop,funlen,gocognit,gocritic // The recovery write checks every condition before it seals one version.
func (s *Service) InstallUnstoredState(ctx context.Context, in UnstoredInstall) (StateVersion, error) {
	if len(in.Body) == 0 || int64(len(in.Body)) > s.maxState {
		return StateVersion{}, ErrTooLarge
	}
	sum := sha256.Sum256(in.Body)
	if in.SHA256 != hex.EncodeToString(sum[:]) {
		return StateVersion{}, fmt.Errorf("%w: recovery file digest differs from the reviewed digest", ErrInvalidState)
	}
	if in.Job == "" || in.Attempt == "" || in.Invocation == "" || in.Actor == "" {
		return StateVersion{}, fmt.Errorf(
			"%w: recovery file store needs the job, attempt, invocation and actor",
			ErrInvalidState,
		)
	}

	w, err := s.GetByID(ctx, in.Workspace)
	if err != nil {
		return StateVersion{}, err
	}
	if w.Ref.Namespace != in.Fence.Namespace {
		return StateVersion{}, namespace.ErrFenced
	}
	fence, err := s.fence(ctx, in.Fence.Namespace)
	if err != nil {
		return StateVersion{}, err
	}
	if fence != in.Fence {
		return StateVersion{}, namespace.ErrFenced
	}
	lockErr := s.refuseManualLock(ctx, w, "")
	if lockErr != nil {
		return StateVersion{}, lockErr
	}

	meta, err := readStateMeta(bytes.NewReader(in.Body), func(int) error { return nil })
	if err != nil {
		return StateVersion{}, fmt.Errorf("%w: %w", ErrInvalidState, err)
	}
	metaErr := checkStreamedMeta(meta)
	if metaErr != nil {
		return StateVersion{}, metaErr
	}

	current, curErr := s.states.CurrentStateVersion(ctx, w.ID)
	hasCurrent := curErr == nil
	if curErr != nil && !errors.Is(curErr, ErrNoState) {
		return StateVersion{}, fmt.Errorf("read current state of %s: %w", w.Ref, curErr)
	}
	if string(in.Expected) != current.ID.String() && (hasCurrent || in.Expected != "") {
		return StateVersion{}, ErrUnstoredNotNext
	}

	matchCurrent := false
	if hasCurrent {
		plain, _, openErr := s.openStateBytes(ctx, current.ID)
		if openErr != nil {
			return StateVersion{}, openErr
		}
		curSum := sha256.Sum256(plain)
		if curSum == sum && len(plain) == len(in.Body) {
			matchCurrent = true
		}
	}
	if hasCurrent && !matchCurrent {
		if meta.Lineage != current.Lineage || meta.Serial <= current.Serial {
			return StateVersion{}, ErrUnstoredNotNext
		}
	}

	plainMD5 := md5.Sum(in.Body) //nolint:gosec // The TFE protocol names state by MD5 for integrity.
	store, ok := s.states.(UnstoredStateStore)
	if !ok {
		return StateVersion{}, fmt.Errorf("%w: the state store has no recovery write", ErrMissingDependency)
	}

	now := s.clock()
	auditEntry := in.Audit
	auditEntry.Version = in.Expected.String()

	if matchCurrent {
		auditEntry.Version = current.ID.String()
		auditEntry.Reason = unstoredAuditReason(&in, current.ID)

		version := current
		version.Serial = meta.Serial
		version.Lineage = meta.Lineage
		version.MD5 = plainMD5
		version.Size = int64(len(in.Body))
		version.Received = UploadReceipt{MD5: plainMD5, Size: int64(len(in.Body))}
		version.ClientEncrypted = NewClientEncrypted(meta.ClientEncrypted)

		_, storeErr := store.StoreUnstoredState(ctx, fence, StoreUnstored{
			Fence: fence, Workspace: w.ID, Expected: in.Expected, Version: version, MatchCurrent: true,
			SHA256: in.SHA256, Size: int64(len(in.Body)), Job: in.Job, Phase: in.Phase, Attempt: in.Attempt,
			Invocation: in.Invocation, Actor: in.Actor, Audit: auditEntry,
		})
		if storeErr != nil {
			return StateVersion{}, storeErr
		}

		return version, nil
	}

	sv := StateVersion{
		CreatedAt: now, FinalizedAt: time.Time{}, UploadExpiresAt: now.Add(UploadWindow),
		Upload: token.Digest{}, ID: StateVersionID(ident.NewID("sv-")), Workspace: w.ID,
		Holder: "", LockID: "", Lineage: meta.Lineage, Status: StatusPending, Content: "",
		Outputs: nil, MD5: plainMD5, Serial: meta.Serial, Size: 0, Force: false,
		UnlockedWrite: false, Sealed: true, RestoredFrom: "", SensitiveMarks: nil, FenceBy: "",
		Origin: originFrom(ctx), attempt: attemptFrom(ctx),
		ClientEncrypted: ClientEncryptedUnknown,
		Received:        UploadReceipt{MD5: [md5.Size]byte{}, Size: 0},
	}

	key, err := s.blobs.attemptKey(w.NamespaceID, w.ID, sv.ID)
	if err != nil {
		return StateVersion{}, err
	}

	stored, storeErr := s.storeContent(ctx, storeInput{
		namespace: w.Ref.Namespace, namespaceID: w.NamespaceID, workspace: w.ID,
		version: string(sv.ID), key: key, want: plainMD5, content: bytes.NewReader(in.Body), unchecked: false,
	})
	if storeErr != nil {
		return StateVersion{}, fmt.Errorf("store recovery state content: %w", storeErr)
	}
	outputs, outErr := s.streamedOutputs(ctx, w, string(sv.ID), meta)
	if outErr != nil {
		s.cleanupUnstoredVersion(ctx, w, key)

		return StateVersion{}, outErr
	}

	sv.Status = StatusFinalized
	sv.FinalizedAt = now
	sv.Content = key
	sv.Size = stored.size
	sv.MD5 = stored.sum
	sv.Received = UploadReceipt{MD5: stored.sum, Size: stored.size}
	sv.Outputs = outputs.stored
	sv.ClientEncrypted = NewClientEncrypted(meta.ClientEncrypted)
	sv.Serial = meta.Serial
	sv.Lineage = meta.Lineage

	auditEntry.Version = sv.ID.String()
	auditEntry.Reason = unstoredAuditReason(&in, sv.ID)

	_, storeErr = store.StoreUnstoredState(ctx, fence, StoreUnstored{
		Fence: fence, Workspace: w.ID, Expected: in.Expected, Version: sv, MatchCurrent: false,
		SHA256: in.SHA256, Size: int64(len(in.Body)), Job: in.Job, Phase: in.Phase, Attempt: in.Attempt,
		Invocation: in.Invocation, Actor: in.Actor, Audit: auditEntry,
	})
	if storeErr != nil {
		s.cleanupUnstoredVersion(ctx, w, key)

		return StateVersion{}, storeErr
	}

	return sv, nil
}

// unstoredAuditReason returns the reason of the audit entry of a manual
// recovery write, bounded to the audit limit.
func unstoredAuditReason(in *UnstoredInstall, version StateVersionID) string {
	text := "unstored-state store: job " + in.Job + "; attempt " + in.Attempt +
		"; invocation " + in.Invocation + "; sha256 " + in.SHA256 + "; size " + strconv.Itoa(len(in.Body)) +
		"; version " + version.String()
	if audit.ValidateReason(text) != nil {
		return "unstored-state store: version " + version.String()
	}

	return text
}

// cleanupUnstoredVersion removes the blob of a recovery write that the store
// refused. The store transaction rolls back its own pending row.
func (s *Service) cleanupUnstoredVersion(ctx context.Context, w Workspace, key blob.Key) {
	cleanCtx, cancel := cleanupContext(ctx)
	defer cancel()
	ignoreUnstoredCleanupError(s.blobs.deleteRetried(cleanCtx, w.NamespaceID, w.ID, key))
}

// ignoreUnstoredCleanupError discards the result of a best-effort cleanup.
func ignoreUnstoredCleanupError(error) {}
