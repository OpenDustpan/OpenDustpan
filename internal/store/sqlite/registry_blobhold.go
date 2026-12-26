package sqlite

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/registrystore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// HoldBlobs implements registry.BlobHolds.
func (r registryStore) HoldBlobs(ctx context.Context, hold registry.BlobHold, fence namespace.Fence) error {
	if err := registrystore.CheckHold(hold); err != nil {
		return err
	}

	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	return r.s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		added, err := addRegistryBlobHolds(ctx, q, fence.Namespace, registrystore.PublishHolds(hold))
		if err != nil {
			return err
		}

		if !added {
			return registry.ErrBlobDeleting
		}

		return nil
	})
}

// ReleaseBlobs implements registry.BlobHolds.
func (r registryStore) ReleaseBlobs(ctx context.Context, hold registry.BlobHold, fence namespace.Fence) error {
	if err := registrystore.CheckHold(hold); err != nil {
		return err
	}

	return r.releaseHolder(ctx, hold.Holder(), fence)
}

// releaseHolder deletes each hold of holder in the namespace of fence.
func (r registryStore) releaseHolder(ctx context.Context, holder string, fence namespace.Fence) error {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	return r.s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return dropRegistryBlobHolds(ctx, q, fence.Namespace, holder)
	})
}

// dropRegistryBlobHolds deletes each hold of holder in the open transaction.
func dropRegistryBlobHolds(ctx context.Context, q *db.Queries, ns namespace.Name, holder string) error {
	err := q.DeleteRegistryBlobHoldsOfHolder(ctx, db.DeleteRegistryBlobHoldsOfHolderParams{
		Namespace: ns.String(), Holder: holder,
	})
	if err != nil {
		return fmt.Errorf("delete registry blob holds: %w", err)
	}

	return nil
}

// TakeBlobDelete implements registry.BlobHolds. The transaction holds the
// write lock, so no publish of the namespace commits a hold or a release
// between the checks and the hold of the delete.
func (r registryStore) TakeBlobDelete(
	ctx context.Context, d registry.BlobDelete, fence namespace.Fence, e audit.Entry,
) error {
	if err := registrystore.CheckDelete(d, fence, e); err != nil {
		return err
	}

	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	return r.s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		if err := checkBlobDelete(ctx, q, d, fence.Namespace); err != nil {
			return err
		}

		if hash := d.Key().SHA256(); hash != "" {
			if err := holdBlobDelete(ctx, q, fence.Namespace, hash, d.Holder()); err != nil {
				return err
			}
		}

		if _, err := appendAuditEntry(ctx, q, e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
}

// checkBlobDelete checks that the blob of d belongs to the namespace ns, by its
// ID, and that the claim of d is the live claim of its operation.
func checkBlobDelete(ctx context.Context, q *db.Queries, d registry.BlobDelete, ns namespace.Name) error {
	// Defense in depth: the sweep makes the key and the fence from one namespace
	// record, and the scoped view of the blob store refuses a key of another
	// namespace. This check stays so that a delete never runs under the fence and
	// in the audit log of another namespace. It does not rely on either.
	rec, err := q.GetNamespace(ctx, ns.String())
	if err != nil {
		return fmt.Errorf("select namespace: %w", err)
	}

	if rec.ID != d.Key().Namespace().String() {
		return fmt.Errorf("%w: the blob belongs to another namespace", namespace.ErrFenced)
	}

	// Defense in depth: the runner stops the context of a run that lost its
	// claim. This check stays so that a run that stalled past its lease cannot
	// start a delete. It does not rely on the context of the run.
	_, live, err := lockClaim(ctx, q, d.Claim())
	if err != nil {
		return err
	}

	if !live {
		return fmt.Errorf("take a registry blob delete: %w", durable.ErrClaimLost)
	}

	return nil
}

// holdBlobDelete takes the hold of the delete of the content hash. It returns
// registry.ErrBlobInUse when a release names the hash or a publish holds it.
func holdBlobDelete(ctx context.Context, q *db.Queries, ns namespace.Name, hash, holder string) error {
	named, err := q.RegistryBlobNamed(ctx, db.RegistryBlobNamedParams{Namespace: ns.String(), Sha256: hash})
	if err != nil {
		return fmt.Errorf("select the releases that name a registry blob: %w", err)
	}

	if named {
		return fmt.Errorf("%w: a release names it", registry.ErrBlobInUse)
	}

	added, err := addRegistryBlobHolds(ctx, q, ns, registrystore.DeleteHolds(holder, hash))
	if err != nil {
		return err
	}

	if !added {
		return fmt.Errorf("%w: a publish holds it", registry.ErrBlobInUse)
	}

	return nil
}

// EndBlobDelete implements registry.BlobHolds.
func (r registryStore) EndBlobDelete(ctx context.Context, d registry.BlobDelete, fence namespace.Fence) error {
	if err := d.Validate(); err != nil {
		return fmt.Errorf("end a registry blob delete: %w", err)
	}

	return r.releaseHolder(ctx, d.Holder(), fence)
}

// UnnamedBlobs implements registry.BlobHolds. It reads the rows one at a time,
// so a namespace with many releases does not fill the memory.
func (r registryStore) UnnamedBlobs(ctx context.Context, id namespace.ID, hashes []string) ([]string, error) {
	left, err := registrystore.NewUnnamed(hashes)
	if err != nil {
		return nil, fmt.Errorf("read the unnamed registry blobs: %w", err)
	}

	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	rows, err := statementOf(registrystore.NamedHashesQuery+"?").query(ctx, r.s.conn, id.String())
	if err != nil {
		return nil, fmt.Errorf("select the hashes of the registry releases: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			r.s.logger.WarnContext(ctx, "registry release rows did not close cleanly")
		}
	}()

	for rows.Next() {
		var sums, signature, archives, files string
		if err := rows.Scan(&sums, &signature, &archives, &files); err != nil {
			return nil, fmt.Errorf("read the hashes of a registry release: %w", err)
		}

		left.Row(sums, signature, archives, files)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the hashes of the registry releases: %w", err)
	}

	return left.Hashes(), nil
}

// checkPublishHold returns registry.ErrHoldEnded unless hold is live on each
// hash that rel names.
//
// Defense in depth: the statement counts only a hold of a publish, and a hold
// with a live expiry. A holder is a random ID of one publish or one delete, and
// each new hold deletes the holds that ended. The two conditions do not rely on
// either, so a hold of a delete, or one that ended, never lets a publish commit.
func checkPublishHold(ctx context.Context, q *db.Queries, rel registry.Release, hold registry.BlobHold) error {
	now, err := storeNow(ctx, q)
	if err != nil {
		return err
	}

	hashes := rel.FileHashes()

	list, err := jsonList(hashes)
	if err != nil {
		return err
	}

	n, err := q.CountRegistryBlobHoldsOfHolder(ctx, db.CountRegistryBlobHoldsOfHolderParams{
		Namespace: rel.Address.Namespace.String(), Hashes: list, Holder: hold.Holder(), NowMs: now,
	})
	if err != nil {
		return fmt.Errorf("select registry blob holds: %w", err)
	}

	if n != int64(len(hashes)) {
		return registry.ErrHoldEnded
	}

	return nil
}

// addRegistryBlobHolds takes the holds h and deletes the holds of the namespace
// that ended. It returns false, and takes no hold, when a live hold of the other
// purpose is on one of the hashes.
//
// Defense in depth: the statement that takes the holds ignores a hold that
// ended. The delete of the ended holds stays, so that a hold of a server that
// stopped does not keep its row. Neither step relies on the other.
func addRegistryBlobHolds(ctx context.Context, q *db.Queries, ns namespace.Name, h registrystore.Holds) (bool, error) {
	now, err := storeNow(ctx, q)
	if err != nil {
		return false, err
	}

	err = q.DeleteEndedRegistryBlobHolds(ctx, db.DeleteEndedRegistryBlobHoldsParams{Namespace: ns.String(), NowMs: now})
	if err != nil {
		return false, fmt.Errorf("delete ended registry blob holds: %w", err)
	}

	list, err := jsonList(h.Hashes)
	if err != nil {
		return false, err
	}

	n, err := q.AddRegistryBlobHolds(ctx, db.AddRegistryBlobHoldsParams{
		Namespace: ns.String(), Hashes: list, Holder: h.Holder, Purpose: h.Purpose,
		BlockedBy: h.BlockedBy, NowMs: now, ExpiresAtMs: now + h.TTL.Milliseconds(),
	})
	if err != nil {
		return false, fmt.Errorf("insert registry blob holds: %w", err)
	}

	added, err := h.Added(n)
	if err != nil {
		return false, fmt.Errorf("insert registry blob holds: %w", err)
	}

	return added, nil
}
