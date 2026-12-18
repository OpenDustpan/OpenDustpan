package workspace

import (
	"context"
	"fmt"
	"io"
	"slices"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/secret"
)

// StateBlobPage opens the sealed state blobs of one page of keys. It reads the
// state versions, the workspaces and the data keys of the page with one read
// for each kind, so the number of reads does not grow with the number of
// state versions. A key that the page did not load, and a version or a
// workspace that does not exist, open through Service.OpenStateBlob, so the
// errors are the same as for a single open.
type StateBlobPage struct {
	svc        *Service
	versions   map[StateVersionID]StateVersion
	workspaces map[ID]Workspace
	open       stateOpenFunc
}

// PrepareStateBlobs reads what the open of the state blobs under keys needs,
// with one read of the state versions, one of the workspaces and one of the
// data keys. A key that does not parse is not loaded. It does not open a
// blob. The caller bounds len(keys).
func (s *Service) PrepareStateBlobs(ctx context.Context, keys []blob.Key) (*StateBlobPage, error) {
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
		svc:        s,
		versions:   make(map[StateVersionID]StateVersion, len(versionIDs)),
		workspaces: map[ID]Workspace{},
		open:       nil,
	}

	versions, err := s.states.GetStateVersions(ctx, versionIDs)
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

	workspaces, err := s.workspaces.GetWorkspacesByID(ctx, workspaceIDs)
	if err != nil {
		return nil, fmt.Errorf("read workspaces of the page: %w", err)
	}

	scopes := make([]secret.Scope, 0, len(workspaces))

	for i := range workspaces {
		page.workspaces[workspaces[i].ID] = workspaces[i]

		scope, scopeErr := secret.NewScope(workspaces[i].Ref.Namespace, workspaces[i].ID.String())
		if scopeErr != nil {
			continue
		}

		scopes = append(scopes, scope)
	}

	page.open, err = s.sealer.LoadStateKeys(ctx, scopes)
	if err != nil {
		return nil, fmt.Errorf("read data keys of the page: %w", err)
	}

	return page, nil
}

// OpenStateBlob returns the plain content of the sealed blob under key, as
// Service.OpenStateBlob does. A blob that the page did not load opens through
// Service.OpenStateBlob. The caller closes the result.
func (p *StateBlobPage) OpenStateBlob(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	parsed, err := ParseStateBlobKey(key)
	if err != nil {
		return p.svc.OpenStateBlob(ctx, key)
	}

	sv, ok := p.versions[parsed.Version]
	if !ok {
		return p.svc.OpenStateBlob(ctx, key)
	}

	w, ok := p.workspaces[sv.Workspace]
	if !ok {
		return p.svc.OpenStateBlob(ctx, key)
	}

	return p.svc.openLoadedState(ctx, &loadedState{key: key, parsed: parsed, version: sv, workspace: w}, p.open)
}
