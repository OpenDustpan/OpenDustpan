package workspace

import (
	"bytes"
	"context"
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
	StoreUnstoredState(ctx context.Context, f namespace.Fence, s *StoreUnstored) (Workspace, error)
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

type unstoredInstallState struct {
	in           *UnstoredInstall
	w            Workspace
	fence        namespace.Fence
	meta         streamedMeta
	current      StateVersion
	hasCurrent   bool
	matchCurrent bool
	plainMD5     [16]byte
	now          time.Time
	sum          [32]byte
}

// InstallUnstoredState validates the kept file bytes against the current
// state and the receipt, seals them and writes them as the next version in
// one fenced transaction with the hold and receipt checks. The hold stays.
func (s *Service) InstallUnstoredState(ctx context.Context, in *UnstoredInstall) (StateVersion, error) {
	if err := s.validateUnstoredInstall(in); err != nil {
		return StateVersion{}, err
	}
	w, fence, err := s.unstoredTarget(ctx, in)
	if err != nil {
		return StateVersion{}, err
	}
	meta, err := readStateMeta(bytes.NewReader(in.Body), func(int) error { return nil })
	if err != nil {
		return StateVersion{}, fmt.Errorf("%w: %w", ErrInvalidState, err)
	}
	if err := checkStreamedMeta(meta); err != nil {
		return StateVersion{}, err
	}
	st := new(unstoredInstallState)
	st.in, st.w, st.fence, st.meta = in, w, fence, meta
	st.plainMD5, st.sum = blob.DigestBytes(in.Body).MD5, sha256.Sum256(in.Body)
	if err := s.unstoredCurrentState(ctx, st); err != nil {
		return StateVersion{}, err
	}
	store, ok := s.states.(UnstoredStateStore)
	if !ok {
		return StateVersion{}, fmt.Errorf("%w: the state store has no recovery write", ErrMissingDependency)
	}
	if st.matchCurrent {
		return s.installUnstoredCurrent(ctx, st, store)
	}

	return s.installUnstoredNext(ctx, st, store)
}

func (s *Service) validateUnstoredInstall(in *UnstoredInstall) error {
	if in == nil {
		return fmt.Errorf("%w: recovery file request", ErrInvalidState)
	}
	if len(in.Body) == 0 || int64(len(in.Body)) > s.maxState {
		return ErrTooLarge
	}
	sum := sha256.Sum256(in.Body)
	if in.SHA256 != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("%w: recovery file digest differs from the reviewed digest", ErrInvalidState)
	}
	if in.Job == "" || in.Attempt == "" || in.Invocation == "" || in.Actor == "" {
		return fmt.Errorf("%w: recovery file store needs the job, attempt, invocation and actor", ErrInvalidState)
	}

	return nil
}

func (s *Service) unstoredTarget(ctx context.Context, in *UnstoredInstall) (Workspace, namespace.Fence, error) {
	w, err := s.GetByID(ctx, in.Workspace)
	if err != nil {
		return Workspace{}, namespace.Fence{}, err
	}
	if w.Ref.Namespace != in.Fence.Namespace {
		return Workspace{}, namespace.Fence{}, namespace.ErrFenced
	}
	fence, err := s.fence(ctx, in.Fence.Namespace)
	if err != nil {
		return Workspace{}, namespace.Fence{}, err
	}
	if fence != in.Fence {
		return Workspace{}, namespace.Fence{}, namespace.ErrFenced
	}
	if err := s.refuseManualLock(ctx, w, ""); err != nil {
		return Workspace{}, namespace.Fence{}, err
	}

	return w, fence, nil
}

func (s *Service) unstoredCurrentState(ctx context.Context, st *unstoredInstallState) error {
	current, curErr := s.states.CurrentStateVersion(ctx, st.w.ID)
	if curErr != nil && !errors.Is(curErr, ErrNoState) {
		return fmt.Errorf("read current state of %s: %w", st.w.Ref, curErr)
	}
	st.hasCurrent = curErr == nil
	st.current = current
	in := st.in
	if string(in.Expected) != current.ID.String() && (st.hasCurrent || in.Expected != "") {
		return ErrUnstoredNotNext
	}
	if !st.hasCurrent {
		return nil
	}
	plain, _, openErr := s.openStateBytes(ctx, current.ID)
	if openErr != nil {
		return openErr
	}
	if sha256.Sum256(plain) == st.sum && len(plain) == len(in.Body) {
		st.matchCurrent = true

		return nil
	}
	if st.meta.Lineage != current.Lineage || st.meta.Serial <= current.Serial {
		return ErrUnstoredNotNext
	}

	return nil
}

func (s *Service) installUnstoredCurrent(
	ctx context.Context, st *unstoredInstallState, store UnstoredStateStore,
) (StateVersion, error) {
	in := st.in
	auditEntry := in.Audit
	auditEntry.Version = st.current.ID.String()
	auditEntry.Reason = unstoredAuditReason(in, st.current.ID)

	version := st.current
	version.Serial = st.meta.Serial
	version.Lineage = st.meta.Lineage
	version.MD5 = st.plainMD5
	version.Size = int64(len(in.Body))
	version.Received = UploadReceipt{MD5: st.plainMD5, Size: int64(len(in.Body))}
	version.ClientEncrypted = NewClientEncrypted(st.meta.ClientEncrypted)

	_, err := store.StoreUnstoredState(ctx, st.fence, &StoreUnstored{
		Fence: st.fence, Workspace: st.w.ID, Expected: in.Expected, Version: version, MatchCurrent: true,
		SHA256: in.SHA256, Size: int64(len(in.Body)), Job: in.Job, Phase: in.Phase, Attempt: in.Attempt,
		Invocation: in.Invocation, Actor: in.Actor, Audit: auditEntry,
	})
	if err != nil {
		return StateVersion{}, err
	}

	return version, nil
}

func (s *Service) installUnstoredNext(
	ctx context.Context, st *unstoredInstallState, store UnstoredStateStore,
) (StateVersion, error) {
	st.now = s.clock()
	in := st.in
	sv := StateVersion{
		CreatedAt: st.now, FinalizedAt: time.Time{}, UploadExpiresAt: st.now.Add(UploadWindow),
		Upload: token.Digest{}, ID: StateVersionID(ident.NewID("sv-")), Workspace: st.w.ID,
		Holder: "", LockID: "", Lineage: st.meta.Lineage, Status: StatusPending, Content: "",
		Outputs: nil, MD5: st.plainMD5, Serial: st.meta.Serial, Size: 0, Force: false,
		UnlockedWrite: false, Sealed: true, RestoredFrom: "", SensitiveMarks: nil, FenceBy: "",
		Origin: originFrom(ctx), attempt: attemptFrom(ctx),
		ClientEncrypted: ClientEncryptedUnknown,
		Received:        UploadReceipt{MD5: [16]byte{}, Size: 0},
	}
	key, err := s.blobs.attemptKey(st.w.NamespaceID, st.w.ID, sv.ID)
	if err != nil {
		return StateVersion{}, err
	}
	if fillErr := s.fillUnstoredVersion(ctx, st, &sv, key); fillErr != nil {
		s.cleanupUnstoredVersion(ctx, st.w, key)

		return StateVersion{}, fillErr
	}
	auditEntry := in.Audit
	auditEntry.Version = sv.ID.String()
	auditEntry.Reason = unstoredAuditReason(in, sv.ID)

	_, err = store.StoreUnstoredState(ctx, st.fence, &StoreUnstored{
		Fence: st.fence, Workspace: st.w.ID, Expected: in.Expected, Version: sv, MatchCurrent: false,
		SHA256: in.SHA256, Size: int64(len(in.Body)), Job: in.Job, Phase: in.Phase, Attempt: in.Attempt,
		Invocation: in.Invocation, Actor: in.Actor, Audit: auditEntry,
	})
	if err != nil {
		if unstoredInstallRefused(err) {
			s.cleanupUnstoredVersion(ctx, st.w, key)
		}
		// Preserve the staged blob on an unknown outcome: the committed row
		// may already name it as the current state version.

		return StateVersion{}, err
	}

	return sv, nil
}

// unstoredInstallRefused reports whether StoreUnstoredState definitely
// refused and rolled back its transaction. Any other error may follow an
// attempted commit, so the staged blob stays for the version that may name it.
func unstoredInstallRefused(err error) bool {
	for _, target := range [...]error{
		ErrInvalidState, ErrTooLarge, ErrNotFound, ErrUnstoredLate, ErrUnstoredStored,
		ErrUnstoredNotHeld, ErrUnstoredClaimed, ErrUnstoredNotNext, ErrConcurrentModification,
		ErrLocked, ErrLockedByOther, ErrClaimLocked, ErrUploadDenied, audit.ErrInvalidEntry,
		namespace.ErrFenced, namespace.ErrNotFound,
	} {
		if errors.Is(err, target) {
			return true
		}
	}

	return false
}

func (s *Service) fillUnstoredVersion(
	ctx context.Context, st *unstoredInstallState, sv *StateVersion, key blob.Key,
) error {
	in := st.in
	stored, err := s.storeContent(ctx, storeInput{
		namespace: st.w.Ref.Namespace, namespaceID: st.w.NamespaceID, workspace: st.w.ID,
		version: string(sv.ID), key: key, want: st.plainMD5, content: bytes.NewReader(in.Body), unchecked: false,
	})
	if err != nil {
		return fmt.Errorf("store recovery state content: %w", err)
	}
	outputs, err := s.streamedOutputs(ctx, st.w, string(sv.ID), st.meta)
	if err != nil {
		return err
	}

	sv.Status = StatusFinalized
	sv.FinalizedAt = st.now
	sv.Content = key
	sv.Size = stored.size
	sv.MD5 = stored.sum
	sv.Received = UploadReceipt{MD5: stored.sum, Size: stored.size}
	sv.Outputs = outputs.stored
	sv.ClientEncrypted = NewClientEncrypted(st.meta.ClientEncrypted)
	sv.Serial = st.meta.Serial
	sv.Lineage = st.meta.Lineage

	return nil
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
