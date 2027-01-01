package profiletest_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

func (m *mem) Delete(ctx context.Context, d profile.Deletion, f namespace.Fence, es []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.begin(f, es); err != nil {
		return err
	}

	if len(es) == 0 {
		return profile.ErrInvalid
	}

	deletedAt := es[0].At
	if !d.PurgeAfter.After(deletedAt) {
		return fmt.Errorf("%w: the purge time must be after the delete", profile.ErrInvalid)
	}

	p, err := m.live(d.Namespace, d.ID)
	if err != nil {
		return err
	}

	if d.Latest > 0 && p.Latest != d.Latest {
		return profile.ErrConflict
	}

	if p.DeletionProtection {
		return profile.ErrDeletionProtected
	}

	refs := m.liveReferrers(d.Namespace, d.ID)
	attached, count := m.attachedTo(d.ID)

	if len(refs) > 0 || count > 0 {
		return &profile.InUseError{
			Profile: p.Name, Referrers: refs, Attached: attached, AttachedCount: count,
			Jobs: nil, JobsCount: 0, JobsUnchecked: false,
		}
	}

	var none profile.Written

	if finishErr := m.finish(ctx, none); finishErr != nil {
		return finishErr
	}

	p.deleted, p.deletedAt, p.purgeAfter = true, deletedAt, d.PurgeAfter
	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return nil
}

// liveReferrers answers the live profiles of ns whose newest revision reads id.
func (m *mem) liveReferrers(ns namespace.Name, id profile.ID) []profile.Referrer {
	var out []profile.Referrer

	for _, p := range m.profiles {
		if p.Namespace != ns || p.deleted || p.ID == id {
			continue
		}

		if newest := p.revisions[len(p.revisions)-1]; slices.Contains(newest.Reads, id) {
			out = append(out, profile.Referrer{ID: p.ID, Name: p.Name, Revision: newest.Number})
		}
	}

	slices.SortFunc(out, func(a, b profile.Referrer) int { return strings.Compare(string(a.Name), string(b.Name)) })

	return out
}

func (m *mem) DeletedNewest(
	_ context.Context, ns namespace.Name, id profile.ID, at time.Time,
) (profile.Profile, profile.Revision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, ok := m.profiles[id]
	if !ok || !p.deleted || p.Namespace != ns || !at.Before(p.purgeAfter) {
		return profile.Profile{}, profile.Revision{}, profile.ErrNotFound
	}

	return p.Profile, p.revisions[len(p.revisions)-1], nil
}

func (m *mem) Restore(
	ctx context.Context, at profile.Anchor, f namespace.Fence, es []audit.Entry,
) (profile.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.begin(f, es); err != nil {
		return profile.Profile{}, err
	}

	if at.Latest < 1 {
		return profile.Profile{}, profile.ErrInvalid
	}

	p, ok := m.profiles[at.ID]
	if !ok || !p.deleted || p.Namespace != at.Namespace || !es[0].At.Before(p.purgeAfter) {
		return profile.Profile{}, profile.ErrNotFound
	}

	if p.Latest != at.Latest {
		return profile.Profile{}, profile.ErrConflict
	}

	if err := m.restorable(p); err != nil {
		return profile.Profile{}, err
	}

	if err := m.finish(ctx, profile.Written{Profile: p.Profile, Revision: nil, Tag: nil, Labels: nil}); err != nil {
		return profile.Profile{}, err
	}

	p.deleted, p.deletedAt, p.purgeAfter = false, time.Time{}, time.Time{}
	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return p.Profile, nil
}

// restorable refuses the restore of p: a live profile holds its name, the
// namespace holds the limit, or its newest revision reads a profile that is
// not live.
func (m *mem) restorable(p *memProfile) error {
	count := 0

	for _, q := range m.profiles {
		if q.Namespace != p.Namespace || q.deleted {
			continue
		}

		count++

		if q.Name == p.Name {
			return fmt.Errorf("%w: the name %q is in use by profile %s", profile.ErrConflict, p.Name, q.ID)
		}
	}

	if count >= profile.MaxProfiles {
		return profile.ErrLimit
	}

	newest := p.revisions[len(p.revisions)-1]
	for _, id := range newest.Reads {
		if _, err := m.live(p.Namespace, id); err != nil {
			return fmt.Errorf("%w: the profile reads %s, which is not live", profile.ErrConflict, id)
		}
	}

	return profile.CheckRestoreReads(newest.Document, newest.Reads, func(name profile.Name) (profile.ID, error) {
		return m.liveByName(p.Namespace, name)
	})
}

// liveByName returns the ID of the live profile name of ns, or ErrNotFound.
func (m *mem) liveByName(ns namespace.Name, name profile.Name) (profile.ID, error) {
	for _, q := range m.profiles {
		if q.Namespace == ns && !q.deleted && q.Name == name {
			return q.ID, nil
		}
	}

	return "", profile.ErrNotFound
}

func (m *mem) ListDeleted(_ context.Context, q profile.DeletedFilter) (profile.DeletedPage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if q.Limit < 1 {
		return profile.DeletedPage{}, profile.ErrInvalid
	}

	var all []profile.Deleted

	for _, p := range m.profiles {
		after := p.Name > q.After.Name || (p.Name == q.After.Name && p.ID > q.After.ID)
		if p.Namespace == q.Namespace && p.deleted && after {
			all = append(all, profile.Deleted{Profile: p.Profile, DeletedAt: p.deletedAt, PurgeAfter: p.purgeAfter})
		}
	}

	slices.SortFunc(all, func(a, b profile.Deleted) int {
		if c := strings.Compare(string(a.Name), string(b.Name)); c != 0 {
			return c
		}

		return strings.Compare(string(a.ID), string(b.ID))
	})

	if len(all) <= q.Limit {
		return profile.DeletedPage{Profiles: all, Next: nil}, nil
	}

	last := all[q.Limit-1]

	return profile.DeletedPage{
		Profiles: all[:q.Limit], Next: &profile.DeletedCursor{Name: last.Name, ID: last.ID},
	}, nil
}

func (m *mem) Expired(
	_ context.Context, now time.Time, after *profile.ExpiredCursor, limit int,
) ([]profile.Deleted, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if limit < 1 || limit > profile.MaxPurgePage {
		return nil, profile.ErrInvalid
	}

	var all []profile.Deleted

	for _, p := range m.profiles {
		if p.deleted && !p.purgeAfter.After(now) {
			all = append(all, profile.Deleted{Profile: p.Profile, DeletedAt: p.deletedAt, PurgeAfter: p.purgeAfter})
		}
	}

	slices.SortFunc(all, func(a, b profile.Deleted) int {
		if c := a.PurgeAfter.Compare(b.PurgeAfter); c != 0 {
			return c
		}

		if c := strings.Compare(a.Namespace.String(), b.Namespace.String()); c != 0 {
			return c
		}

		return strings.Compare(string(a.ID), string(b.ID))
	})

	if after != nil {
		all = slices.DeleteFunc(all, func(d profile.Deleted) bool { return !expiredAfter(&d, after) })
	}

	return all[:min(limit, len(all))], nil
}

// expiredAfter reports whether d comes after the position of c in the order
// of Expired.
func expiredAfter(d *profile.Deleted, c *profile.ExpiredCursor) bool {
	if c := d.PurgeAfter.Compare(c.PurgeAfter); c != 0 {
		return c > 0
	}

	if c := strings.Compare(d.Namespace.String(), c.Namespace.String()); c != 0 {
		return c > 0
	}

	return d.ID > c.ID
}

func (m *mem) Purge(
	ctx context.Context, at profile.Anchor, dueBy time.Time, f namespace.Fence, es []audit.Entry,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.begin(f, es); err != nil {
		return err
	}

	if at.Latest != 0 {
		return profile.ErrInvalid
	}

	p, ok := m.profiles[at.ID]
	if !ok || !p.deleted || p.Namespace != at.Namespace || p.purgeAfter.After(dueBy) {
		return profile.ErrNotFound
	}

	var none profile.Written

	if err := m.finish(ctx, none); err != nil {
		return err
	}

	m.dropReads(p.Namespace, p.ID)

	delete(m.keys, secret.Scope{Namespace: p.Namespace, ID: string(p.ID)})
	delete(m.profiles, p.ID)
	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return nil
}

// dropReads removes id from the reads of each revision of ns, and each
// session of ns whose root is id, as a purge does.
func (m *mem) dropReads(ns namespace.Name, id profile.ID) {
	for _, q := range m.profiles {
		if q.Namespace != ns {
			continue
		}

		for i := range q.revisions {
			q.revisions[i].Reads = slices.DeleteFunc(slices.Clone(q.revisions[i].Reads),
				func(read profile.ID) bool { return read == id })
		}
	}

	for sid, sess := range m.sessions[ns] {
		if sess.Root() == id {
			delete(m.sessions[ns], sid)
		}
	}
}

func (m *mem) SetSettings(
	ctx context.Context, at profile.Anchor, set profile.Settings, f namespace.Fence, es []audit.Entry,
) (profile.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.begin(f, es); err != nil {
		return profile.Profile{}, err
	}

	p, err := m.live(at.Namespace, at.ID)
	if err != nil {
		return profile.Profile{}, err
	}

	if at.Latest > 0 && p.Latest != at.Latest {
		return profile.Profile{}, profile.ErrConflict
	}

	updated := p.Profile
	updated.DeletionProtection = set.DeletionProtection

	written := profile.Written{Profile: updated, Revision: nil, Tag: nil, Labels: nil}
	if finishErr := m.finish(ctx, written); finishErr != nil {
		return profile.Profile{}, finishErr
	}

	p.Profile = updated
	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return updated, nil
}

// remnants counts what the memory store holds of the profile id of ns: the
// profile, its revisions, its tags, its labels, its sessions and each read of another
// revision that names it.
func (m *mem) remnants(t *testing.T, ns namespace.Name, id profile.ID) int {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	n := 0

	if p, ok := m.profiles[id]; ok && p.Namespace == ns {
		n += 1 + len(p.revisions) + len(p.tags) + len(p.labels)
	}

	for _, q := range m.profiles {
		for i := range q.revisions {
			if q.Namespace == ns && slices.Contains(q.revisions[i].Reads, id) {
				n++
			}
		}
	}

	for _, sess := range m.sessions[ns] {
		if sess.Root() == id {
			n++
		}
	}

	return n
}

// memKeys is the reference store of the data keys on the maps of mem.
type memKeys struct{ m *mem }

func (k memKeys) CreateKey(_ context.Context, w secret.WrappedKey, f namespace.Fence) (secret.WrappedKey, error) {
	k.m.mu.Lock()
	defer k.m.mu.Unlock()

	if ns, ok := k.m.namespaces[f.Namespace]; !ok || ns.FailoverVersion != f.FailoverVersion {
		return secret.WrappedKey{}, namespace.ErrFenced
	}

	if got, ok := k.m.keys[w.Scope]; ok {
		return got, nil
	}

	k.m.keys[w.Scope] = w

	return w, nil
}

func (k memKeys) GetKey(_ context.Context, sc secret.Scope) (secret.WrappedKey, error) {
	k.m.mu.Lock()
	defer k.m.mu.Unlock()

	got, ok := k.m.keys[sc]
	if !ok {
		return secret.WrappedKey{}, secret.ErrKeyNotFound
	}

	return got, nil
}

func (k memKeys) GetKeys(ctx context.Context, scopes []secret.Scope) ([]secret.WrappedKey, error) {
	var out []secret.WrappedKey

	for _, sc := range scopes {
		if got, err := k.GetKey(ctx, sc); err == nil {
			out = append(out, got)
		}
	}

	return out, nil
}

func (k memKeys) ListWrapperIDs(context.Context) ([]string, error) {
	k.m.mu.Lock()
	defer k.m.mu.Unlock()

	var out []string

	for _, w := range k.m.keys {
		if !slices.Contains(out, w.WrapperID) {
			out = append(out, w.WrapperID)
		}
	}

	slices.Sort(out)

	return out, nil
}
