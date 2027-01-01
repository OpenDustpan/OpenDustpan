package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrNoStateOwners reports a BackupStates without a service or without a
// StateOwners port.
var ErrNoStateOwners = errors.New("the backup of OpenTofu state needs the workspace service and the state owners")

// StateOwner is what the backup needs to know about the workspace of a state
// version to open its content. It is not a Workspace on purpose: it can be a
// deleted workspace, so it must not go where a live workspace is expected.
type StateOwner struct {
	ID          ID
	Namespace   namespace.Name
	NamespaceID namespace.ID
	// Name is the name of the workspace, or its name before the delete.
	Name Name
	// Deleted reports a workspace that a person deleted and can still bring
	// back.
	Deleted bool
}

// describe names the owner for an error text.
func (o StateOwner) describe() string {
	kind := "workspace"
	if o.Deleted {
		kind = "deleted workspace"
	}

	return fmt.Sprintf("%s %q (%s) in namespace %q", kind, o.Name, o.ID, o.Namespace)
}

// stateOwnerError is a failed open or read of the state of owner.
type stateOwnerError struct {
	err   error
	owner StateOwner
}

func (e *stateOwnerError) Error() string { return e.owner.describe() + ": " + e.err.Error() }

func (e *stateOwnerError) Unwrap() error { return e.err }

// StateOwner names the workspace: its name, its ID, its namespace, and if a
// person deleted it.
func (e *stateOwnerError) StateOwner() string { return e.owner.describe() }

// stateGoneError is a failed open of a state version whose row is not in the
// database any more.
type stateGoneError struct {
	err error
	key StateBlobKey
}

func (e *stateGoneError) Error() string { return e.err.Error() }

func (e *stateGoneError) Unwrap() error { return e.err }

// StateGone names the state version and its workspace by their IDs: the rows
// with their names are gone.
func (e *stateGoneError) StateGone() string {
	return fmt.Sprintf("state version %q of the workspace %q in the namespace with the ID %q",
		e.key.Version, e.key.Workspace, e.key.Namespace)
}

// stateReadError marks errors from the blob store before the sealer
// processes the bytes. A failed read does not prove damage to a state.
type stateReadError struct{ err error }

func (e *stateReadError) Error() string      { return e.err.Error() }
func (e *stateReadError) Unwrap() error      { return e.err }
func (*stateReadError) StateBlobReadFailed() {}

type stateSourceReader struct{ io.ReadCloser }

func (r *stateSourceReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err == nil {
		return n, nil
	}
	if err == io.EOF {
		return n, io.EOF
	}
	return n, &stateReadError{err: err}
}

func (r *stateSourceReader) Close() error {
	if err := r.ReadCloser.Close(); err != nil {
		return &stateReadError{err: err}
	}
	return nil
}

// ownedReader names the workspace in each read error of its state.
type ownedReader struct {
	io.ReadCloser

	owner StateOwner
}

// Read reads the state. The end of the state passes unchanged.
func (r *ownedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)

	switch err {
	case nil:
		return n, nil
	case io.EOF:
		return n, io.EOF
	default:
		return n, &stateOwnerError{err: err, owner: r.owner}
	}
}

// Close keeps the owner when a deferred error arrives at close.
func (r *ownedReader) Close() error {
	if err := r.ReadCloser.Close(); err != nil {
		return &stateOwnerError{err: err, owner: r.owner}
	}
	return nil
}

// StateOwners reads the workspaces of state versions for the backup. It is not
// a part of Store: each read of Store hides a deleted workspace, and this read
// returns it, because a backup holds the state of a deleted workspace until its
// retention period ends. Only BackupStates may use it. No API route gets it.
type StateOwners interface {
	// ListStateOwners returns the owners with the given IDs, live and deleted,
	// with one read. It returns only the workspaces that exist, in no set order:
	// a missing or a purged workspace is not an error, and the caller matches
	// each owner by its ID. A repeated ID returns its owner once. An empty list
	// returns an empty list with no read.
	ListStateOwners(ctx context.Context, ids []ID) ([]StateOwner, error)
}

// BackupStates opens the sealed state blobs of live and deleted workspaces for
// the copy check of the backup.
type BackupStates struct {
	svc    *Service
	owners StateOwners
}

// ForBackup returns the BackupStates of s with the read of the owners. The
// service itself holds no such read, so a holder of the service alone reaches no
// deleted workspace. It returns ErrNoStateOwners when s or owners is nil.
func (s *Service) ForBackup(owners StateOwners) (*BackupStates, error) {
	if s == nil || owners == nil {
		return nil, ErrNoStateOwners
	}

	return &BackupStates{svc: s, owners: owners}, nil
}

// OpenStateBlob returns the plain content of the sealed blob under key, for
// the backup copy check. The key names one state version attempt as
// "namespaces/<namespace id>/tofu/<workspace id>/<state version id>/<attempt>".
// A failure names the operation and, when it is known, the version ID and the
// workspace, never a key or content. The caller closes the result.
//
// The namespace of the read comes from the workspace row of the version, never
// from the key. A key that names another namespace gives blob.ErrOutOfScope,
// and the store gets no call.
func (b *BackupStates) OpenStateBlob(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	parsed, err := ParseStateBlobKey(key)
	if err != nil {
		return nil, fmt.Errorf("open state blob: %w", err)
	}

	sv, err := b.svc.states.GetStateVersion(ctx, parsed.Version)
	if err != nil {
		return nil, b.explain(ctx, parsed, fmt.Errorf("open state blob %s: %w", parsed.Version, err))
	}

	owner, err := b.owner(ctx, sv.Workspace)
	if err != nil {
		return nil, b.explain(ctx, parsed, err)
	}

	return b.open(ctx, &loadedState{key: key, parsed: parsed, version: sv, owner: owner}, b.svc.sealer.OpenState)
}

// StateBlobPage opens the sealed state blobs of one page of keys. It reads the
// state versions, the workspaces and the data keys of the page with one read
// for each kind, so the number of reads does not grow with the number of
// state versions. A key that the page did not load, and a version or a
// workspace that does not exist, open through BackupStates.OpenStateBlob, so the
// errors are the same as for a single open.
type StateBlobPage struct {
	states   *BackupStates
	versions map[StateVersionID]StateVersion
	owners   map[ID]StateOwner
	open     stateOpenFunc
}

// PrepareStateBlobs reads what the open of the state blobs under keys needs,
// with one read of the state versions, one of the workspaces and one of the
// data keys. A key that does not parse is not loaded. It does not open a
// blob. The caller bounds len(keys).
func (b *BackupStates) PrepareStateBlobs(ctx context.Context, keys []blob.Key) (*StateBlobPage, error) {
	versionIDs := make([]StateVersionID, 0, len(keys))

	for _, key := range keys {
		parsed, err := ParseStateBlobKey(key)
		if err != nil {
			continue
		}

		versionIDs = append(versionIDs, parsed.Version)
	}

	slices.Sort(versionIDs)
	versionIDs = slices.Compact(versionIDs)

	page := &StateBlobPage{
		states:   b,
		versions: make(map[StateVersionID]StateVersion, len(versionIDs)),
		owners:   map[ID]StateOwner{},
		open:     nil,
	}

	versions, err := b.svc.states.GetStateVersions(ctx, versionIDs)
	if err != nil {
		return nil, fmt.Errorf("read state versions of the page: %w", err)
	}

	workspaceIDs := make([]ID, 0, len(versions))

	for i := range versions {
		page.versions[versions[i].ID] = versions[i]
		workspaceIDs = append(workspaceIDs, versions[i].Workspace)
	}

	slices.Sort(workspaceIDs)
	workspaceIDs = slices.Compact(workspaceIDs)

	owners, err := b.owners.ListStateOwners(ctx, workspaceIDs)
	if err != nil {
		return nil, fmt.Errorf("read workspaces of the page: %w", err)
	}

	scopes := make([]secret.Scope, 0, len(owners))

	for i := range owners {
		page.owners[owners[i].ID] = owners[i]

		scope, scopeErr := secret.NewScope(owners[i].Namespace, owners[i].ID.String())
		if scopeErr != nil {
			continue
		}

		scopes = append(scopes, scope)
	}

	page.open, err = b.svc.sealer.LoadStateKeys(ctx, scopes)
	if err != nil {
		return nil, fmt.Errorf("read data keys of the page: %w", err)
	}

	return page, nil
}

// open opens state with open and explains a failure.
func (b *BackupStates) open(ctx context.Context, state *loadedState, open stateOpenFunc) (io.ReadCloser, error) {
	content, err := b.svc.openLoadedState(ctx, state, open)
	if err != nil {
		return nil, b.explain(ctx, state.parsed, err)
	}

	return content, nil
}

// explain returns err, the failed open of the state under key, as a
// stateGoneError when the database has no row of the state version now. A purge
// removes the state versions, the data key and the workspace, so each read of an
// open can fail after it. It reads the row again, because only a missing row
// shows a purge: any other error of the read leaves err as it is.
func (b *BackupStates) explain(ctx context.Context, key StateBlobKey, err error) error {
	if _, readErr := b.svc.states.GetStateVersion(ctx, key.Version); !errors.Is(readErr, ErrStateVersionNotFound) {
		return err
	}

	return &stateGoneError{err: err, key: key}
}

// owner returns the owner id, or ErrNotFound when no workspace, live or
// deleted, has the ID.
func (b *BackupStates) owner(ctx context.Context, id ID) (StateOwner, error) {
	owners, err := b.owners.ListStateOwners(ctx, []ID{id})
	if err != nil {
		return StateOwner{}, fmt.Errorf("read the workspace %s of the state: %w", id, err)
	}

	if len(owners) == 0 {
		return StateOwner{}, fmt.Errorf("read the workspace %s of the state: %w", id, ErrNotFound)
	}

	return owners[0], nil
}

// OpenStateBlob returns the plain content of the sealed blob under key, as
// BackupStates.OpenStateBlob does. A blob that the page did not load opens through
// BackupStates.OpenStateBlob. The caller closes the result.
func (p *StateBlobPage) OpenStateBlob(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	parsed, err := ParseStateBlobKey(key)
	if err != nil {
		return p.states.OpenStateBlob(ctx, key)
	}

	sv, ok := p.versions[parsed.Version]
	if !ok {
		return p.states.OpenStateBlob(ctx, key)
	}

	owner, ok := p.owners[sv.Workspace]
	if !ok {
		return p.states.OpenStateBlob(ctx, key)
	}

	return p.states.open(ctx, &loadedState{key: key, parsed: parsed, version: sv, owner: owner}, p.open)
}
