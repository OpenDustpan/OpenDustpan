// Package memholds is registry.BlobHolds and registry.SweepCursors in memory, for the tests that keep the
// releases of the registry in memory.
package memholds

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Holds holds the rows of the publishes and of the deletes. A store in memory embeds it, and
// calls Commit in its Publish. The fields have no default: a test sets each
// one. Holds holds Lock while it calls a function, so a function never
// takes it.
type Holds struct {
	// Lock is the lock of the store.
	Lock sync.Locker
	// Fence returns nil when the fence is the current one of its namespace.
	Fence func(fence namespace.Fence) error
	// ID returns the ID of the namespace.
	ID func(ns namespace.Name) namespace.ID
	// Named reports whether a release of the namespace names the hash.
	Named func(id namespace.ID, hash string) bool
	// Live reports whether the claim is live.
	Live func(claim durable.Claim) bool
	// Append adds an audit entry.
	Append func(e audit.Entry)

	rows  []row
	place blob.Key
}

var (
	_ registry.BlobHolds    = (*Holds)(nil)
	_ registry.SweepCursors = (*Holds)(nil)
)

type row struct {
	ends   time.Time
	ns     namespace.Name
	hash   string
	holder string
	del    bool
}

// HoldBlobs implements registry.BlobHolds.
func (m *Holds) HoldBlobs(ctx context.Context, hold registry.BlobHold, fence namespace.Fence) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	m.Lock.Lock()
	defer m.Lock.Unlock()

	if hold.Holder() == "" {
		return registry.ErrInvalid
	}

	if err := m.Fence(fence); err != nil {
		return err
	}

	for _, hash := range hold.Hashes() {
		if m.held(fence.Namespace, hash, "", true) {
			return registry.ErrBlobDeleting
		}
	}

	for _, hash := range hold.Hashes() {
		m.rows = append(m.rows, row{
			ns: fence.Namespace, hash: hash, holder: hold.Holder(), del: false,
			ends: time.Now().Add(registry.PublishHoldTTL),
		})
	}

	return nil
}

// ReleaseBlobs implements registry.BlobHolds.
func (m *Holds) ReleaseBlobs(ctx context.Context, hold registry.BlobHold, fence namespace.Fence) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	m.Lock.Lock()
	defer m.Lock.Unlock()

	if hold.Holder() == "" {
		return registry.ErrInvalid
	}

	if err := m.Fence(fence); err != nil {
		return err
	}

	m.drop(fence.Namespace, hold.Holder())

	return nil
}

// TakeBlobDelete implements registry.BlobHolds.
func (m *Holds) TakeBlobDelete(
	_ context.Context, d registry.BlobDelete, fence namespace.Fence, e audit.Entry,
) error {
	if err := d.Validate(); err != nil {
		return fmt.Errorf("check the delete: %w", err)
	}

	if err := e.Validate(); err != nil {
		return fmt.Errorf("check the delete: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return audit.ErrInvalidEntry
	}

	m.Lock.Lock()
	defer m.Lock.Unlock()

	if err := m.Fence(fence); err != nil {
		return err
	}

	if m.ID(fence.Namespace) != d.Key().Namespace() {
		return namespace.ErrFenced
	}

	if !m.Live(d.Claim()) {
		return durable.ErrClaimLost
	}

	if hash := d.Key().SHA256(); hash != "" {
		if m.held(fence.Namespace, hash, "", false) || m.Named(d.Key().Namespace(), hash) {
			return registry.ErrBlobInUse
		}

		m.rows = append(m.rows, row{
			ns: fence.Namespace, hash: hash, holder: d.Holder(), del: true,
			ends: time.Now().Add(registry.DeleteHoldTTL),
		})
	}

	m.Append(e)

	return nil
}

// EndBlobDelete implements registry.BlobHolds.
func (m *Holds) EndBlobDelete(_ context.Context, d registry.BlobDelete, fence namespace.Fence) error {
	if err := d.Validate(); err != nil {
		return fmt.Errorf("check the delete: %w", err)
	}

	m.Lock.Lock()
	defer m.Lock.Unlock()

	if err := m.Fence(fence); err != nil {
		return err
	}

	m.drop(fence.Namespace, d.Holder())

	return nil
}

// UnnamedBlobs implements registry.BlobHolds.
func (m *Holds) UnnamedBlobs(_ context.Context, id namespace.ID, hashes []string) ([]string, error) {
	if len(hashes) > 0 {
		if _, err := registry.NewBlobHold(hashes); err != nil {
			return nil, fmt.Errorf("check the hashes: %w", err)
		}
	}

	m.Lock.Lock()
	defer m.Lock.Unlock()

	return slices.DeleteFunc(slices.Clone(hashes), func(h string) bool { return m.Named(id, h) }), nil
}

// SweepCursor implements registry.SweepCursors.
func (m *Holds) SweepCursor(context.Context) (blob.Key, error) {
	m.Lock.Lock()
	defer m.Lock.Unlock()

	if m.place == "" {
		return "", nil
	}

	if _, err := registry.ParseSweepCursor(m.place); err != nil {
		return "", fmt.Errorf("check the place: %w", err)
	}

	return m.place, nil
}

// SetSweepCursor implements registry.SweepCursors.
func (m *Holds) SetSweepCursor(_ context.Context, claim durable.Claim, after blob.Key) error {
	if after != "" {
		if _, err := registry.ParseSweepCursor(after); err != nil {
			return fmt.Errorf("check the place: %w", err)
		}
	}

	m.Lock.Lock()
	defer m.Lock.Unlock()

	if !m.Live(claim) {
		return durable.ErrClaimLost
	}

	m.place = after

	return nil
}

// Damage writes text as the place of the walk, with no check.
func (m *Holds) Damage(text string) {
	m.Lock.Lock()
	defer m.Lock.Unlock()

	m.place = blob.Key(text)
}

// Commit ends hold when it is live on each hash, and returns
// registry.ErrHoldEnded when it is not. A Publish calls it before it writes a
// new release. The caller holds Lock.
func (m *Holds) Commit(ns namespace.Name, hold registry.BlobHold, hashes []string) error {
	for _, hash := range hashes {
		if hold.Holder() == "" || !m.held(ns, hash, hold.Holder(), false) {
			return registry.ErrHoldEnded
		}
	}

	m.drop(ns, hold.Holder())

	return nil
}

// End ends hold. A Publish calls it for a repeat of a stored release, which
// needs no live hold. The caller holds Lock.
func (m *Holds) End(ns namespace.Name, hold registry.BlobHold) { m.drop(ns, hold.Holder()) }

// Row is one hold of a namespace.
type Row = struct {
	Hash   string
	Holder string
	Left   time.Duration
	Delete bool
}

// Rows returns the holds of the namespace ns.
func (m *Holds) Rows(ns namespace.Name) []Row {
	m.Lock.Lock()
	defer m.Lock.Unlock()

	var out []Row

	for _, r := range m.rows {
		if r.ns == ns {
			out = append(out, Row{Hash: r.hash, Holder: r.holder, Left: time.Until(r.ends), Delete: r.del})
		}
	}

	return out
}

// Expire ends each hold as if its time passed.
func (m *Holds) Expire() {
	m.Lock.Lock()
	defer m.Lock.Unlock()

	for i := range m.rows {
		m.rows[i].ends = time.Time{}
	}
}

// held reports whether a live hold matches. An empty holder is any holder.
func (m *Holds) held(ns namespace.Name, hash, holder string, del bool) bool {
	return slices.ContainsFunc(m.rows, func(r row) bool {
		return r.ns == ns && r.hash == hash && r.del == del && (holder == "" || r.holder == holder) &&
			time.Now().Before(r.ends)
	})
}

func (m *Holds) drop(ns namespace.Name, holder string) {
	m.rows = slices.DeleteFunc(m.rows, func(r row) bool { return r.ns == ns && r.holder == holder })
}
