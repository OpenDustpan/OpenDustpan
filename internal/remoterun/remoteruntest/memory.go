package remoteruntest

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// MemoryBackend is a Backend in memory. It keeps
// the namespaces and the workspaces of the suite, as a SQL store keeps them in
// tables.
type MemoryBackend struct {
	mu         sync.Mutex
	namespaces map[namespace.Name]namespace.Namespace
	workspaces map[workspace.ID]workspace.Workspace

	configs map[remoterun.ConfigVersionID]remoterun.ConfigVersion
	runs    map[remoterun.ID]remoterun.Run
	jobs    map[job.ID]bool
	entries []audit.Entry
}

var _ Backend = (*MemoryBackend)(nil)

// NewMemoryBackend returns an empty MemoryBackend.
func NewMemoryBackend() *MemoryBackend {
	return &MemoryBackend{
		mu:         sync.Mutex{},
		namespaces: make(map[namespace.Name]namespace.Namespace),
		workspaces: make(map[workspace.ID]workspace.Workspace),
		configs:    make(map[remoterun.ConfigVersionID]remoterun.ConfigVersion),
		runs:       make(map[remoterun.ID]remoterun.Run),
		jobs:       make(map[job.ID]bool),
		entries:    nil,
	}
}

// List returns the audit entries of the remote runs of ns.
func (b *MemoryBackend) List(_ context.Context, ns namespace.Name, _ audit.Page) (audit.Listing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	var out audit.Listing

	for i := range b.entries {
		if b.entries[i].Namespace == ns {
			out.Entries = append(out.Entries, b.entries[i])
		}
	}

	return out, nil
}

// CreateNamespace implements Backend.
func (b *MemoryBackend) CreateNamespace(_ context.Context, ns namespace.Namespace) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.namespaces[ns.Name] = ns

	return nil
}

// CreateWorkspace implements Backend.
func (b *MemoryBackend) CreateWorkspace(_ context.Context, w workspace.Workspace, _ namespace.Fence) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.workspaces[w.ID] = w

	return nil
}

// DeleteWorkspace implements Backend.
func (b *MemoryBackend) DeleteWorkspace(
	_ context.Context, ref workspace.Ref, _ workspace.DeleteGuard, _ namespace.Fence, _ inventory.Deletion,
) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	maps.DeleteFunc(b.workspaces, func(_ workspace.ID, w workspace.Workspace) bool { return w.Ref == ref })

	return nil
}

// CreateJob implements Backend.
func (b *MemoryBackend) CreateJob(_ context.Context, j *job.Job, _ namespace.Fence) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.jobs[j.ID] = true

	return nil
}

// CreateConfigVersion implements remoterun.Store.
func (b *MemoryBackend) CreateConfigVersion(
	_ context.Context, cv remoterun.ConfigVersion, fence namespace.Fence,
) error {
	if err := remoterun.ValidateNewConfigVersion(&cv); err != nil {
		return fmt.Errorf("create configuration version: %w", err)
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.checkFenced(fence, cv.Workspace); err != nil {
		return err
	}

	waiting := 0

	for id := range b.configs {
		c := b.configs[id]
		if c.Workspace == cv.Workspace && c.Status == remoterun.ConfigPending && c.UploadExpiresAt.After(cv.CreatedAt) {
			waiting++
		}
	}

	if waiting >= remoterun.MaxPendingVersions {
		return remoterun.ErrTooManyVersions
	}

	if _, taken := b.configs[cv.ID]; taken {
		return remoterun.ErrVersionExists
	}

	b.configs[cv.ID] = cv

	return nil
}

// GetConfigVersion implements remoterun.Store.
func (b *MemoryBackend) GetConfigVersion(
	_ context.Context, id remoterun.ConfigVersionID,
) (remoterun.ConfigVersion, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	cv, ok := b.configs[id]
	if !ok {
		return remoterun.ConfigVersion{}, remoterun.ErrVersionNotFound
	}

	return cv, nil
}

// FinishConfigUpload implements remoterun.Store.
func (b *MemoryBackend) FinishConfigUpload(
	_ context.Context, u remoterun.Upload, fence namespace.Fence,
) (remoterun.ConfigVersion, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.checkRunFence(fence); err != nil {
		return remoterun.ConfigVersion{}, err
	}

	cv, ok := b.configs[u.ID]
	if !ok || b.live(fence, cv.Workspace) != nil {
		return remoterun.ConfigVersion{}, remoterun.ErrVersionNotFound
	}

	next, _, err := cv.Finish(&u)
	if err != nil {
		return remoterun.ConfigVersion{}, fmt.Errorf("finish configuration upload: %w", err)
	}

	b.configs[next.ID] = next

	return next, nil
}

// CreateRemoteRun implements remoterun.Store.
func (b *MemoryBackend) CreateRemoteRun(
	_ context.Context, r remoterun.Run, fence namespace.Fence,
) error {
	if err := remoterun.ValidateNewRun(&r); err != nil {
		return fmt.Errorf("create remote run: %w", err)
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.checkFenced(fence, r.Workspace); err != nil {
		return err
	}

	cv, ok := b.configs[r.Config]
	if !ok || cv.Workspace != r.Workspace {
		return remoterun.ErrVersionNotFound
	}

	if cv.Status != remoterun.ConfigUploaded {
		return remoterun.ErrVersionNotReady
	}

	if _, taken := b.runs[r.ID]; taken {
		return remoterun.ErrExists
	}

	b.runs[r.ID] = r

	return nil
}

// GetRemoteRun implements remoterun.Store.
func (b *MemoryBackend) GetRemoteRun(
	_ context.Context, id remoterun.ID,
) (remoterun.Run, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	r, ok := b.runs[id]
	if !ok {
		return remoterun.Run{}, remoterun.ErrNotFound
	}

	return r, nil
}

// ListRemoteRuns implements remoterun.Store.
func (b *MemoryBackend) ListRemoteRuns(
	_ context.Context, ws workspace.ID, page remoterun.Page,
) ([]remoterun.Run, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	all := make([]remoterun.Run, 0, len(b.runs))

	for id := range b.runs {
		if b.runs[id].Workspace == ws {
			all = append(all, b.runs[id])
		}
	}

	slices.SortFunc(all, func(x, y remoterun.Run) int {
		return cmp.Or(y.CreatedAt.Compare(x.CreatedAt), cmp.Compare(y.ID, x.ID))
	})

	from := min(max(page.Offset, 0), len(all))
	to := from + min(max(page.Limit, 0), len(all)-from)

	return all[from:to], len(all), nil
}

// EndRemoteRun implements remoterun.Store.
func (b *MemoryBackend) EndRemoteRun(
	_ context.Context, end remoterun.End, e audit.Entry, fence namespace.Fence,
) (remoterun.Run, error) {
	if err := remoterun.ValidateEnd(&end); err != nil {
		return remoterun.Run{}, fmt.Errorf("end remote run: %w", err)
	}

	if err := workspace.CheckClaimEntry(fence, e); err != nil {
		return remoterun.Run{}, fmt.Errorf("end remote run: %w", err)
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.checkRunFence(fence); err != nil {
		return remoterun.Run{}, err
	}

	r, ok := b.runs[end.ID]
	if !ok || b.live(fence, r.Workspace) != nil {
		return remoterun.Run{}, remoterun.ErrNotFound
	}

	if r.End != remoterun.NotEnded {
		return r, nil
	}

	if b.jobs[job.ID(r.ID.JobID())] {
		return remoterun.Run{}, remoterun.ErrHasJob
	}

	r.End, r.Reason, r.EndedAt = end.End, end.Reason, end.At
	b.runs[r.ID] = r
	b.entries = append(b.entries, e)

	return r, nil
}

func (b *MemoryBackend) checkFenced(fence namespace.Fence, ws workspace.ID) error {
	if err := b.checkRunFence(fence); err != nil {
		return err
	}

	return b.live(fence, ws)
}

func (b *MemoryBackend) checkRunFence(fence namespace.Fence) error {
	ns, ok := b.namespaces[fence.Namespace]
	if !ok {
		return namespace.ErrNotFound
	}

	if ns.Fence() != fence {
		return fmt.Errorf("%w: %s", namespace.ErrFenced, fence.Namespace)
	}

	return nil
}

// live returns workspace.ErrNotFound for a workspace that is not live in the
// namespace of the fence.
func (b *MemoryBackend) live(fence namespace.Fence, ws workspace.ID) error {
	w, ok := b.workspaces[ws]
	if !ok || w.Ref.Namespace != fence.Namespace {
		return workspace.ErrNotFound
	}

	return nil
}
