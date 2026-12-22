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
		now, err := endRegistryBlobHolds(ctx, q, fence.Namespace)
		if err != nil {
			return err
		}

		for _, hash := range hold.Hashes() {
			held, heldErr := registryBlobHeld(ctx, q, db.CountRegistryBlobHoldsParams{
				Namespace: fence.Namespace.String(), Sha256: hash, Purpose: registrystore.HoldDelete, NowMs: now,
			})
			if heldErr != nil {
				return heldErr
			}

			if held {
				return registry.ErrBlobDeleting
			}

			addErr := q.AddRegistryBlobHold(ctx, db.AddRegistryBlobHoldParams{
				Namespace: fence.Namespace.String(), Sha256: hash, Holder: hold.Holder(),
				Purpose: registrystore.HoldPublish, ExpiresAtMs: now + registry.PublishHoldTTL.Milliseconds(),
			})
			if addErr != nil {
				return fmt.Errorf("insert registry blob hold: %w", addErr)
			}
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
	now, err := endRegistryBlobHolds(ctx, q, ns)
	if err != nil {
		return err
	}

	held, err := registryBlobHeld(ctx, q, db.CountRegistryBlobHoldsParams{
		Namespace: ns.String(), Sha256: hash, Purpose: registrystore.HoldPublish, NowMs: now,
	})
	if err != nil {
		return err
	}

	if held {
		return fmt.Errorf("%w: a publish holds it", registry.ErrBlobInUse)
	}

	named, err := q.RegistryBlobNamed(ctx, db.RegistryBlobNamedParams{Namespace: ns.String(), Sha256: hash})
	if err != nil {
		return fmt.Errorf("select the releases that name a registry blob: %w", err)
	}

	if named {
		return fmt.Errorf("%w: a release names it", registry.ErrBlobInUse)
	}

	err = q.AddRegistryBlobHold(ctx, db.AddRegistryBlobHoldParams{
		Namespace: ns.String(), Sha256: hash, Holder: holder,
		Purpose: registrystore.HoldDelete, ExpiresAtMs: now + registry.DeleteHoldTTL.Milliseconds(),
	})
	if err != nil {
		return fmt.Errorf("insert registry blob hold: %w", err)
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
func checkPublishHold(ctx context.Context, q *db.Queries, rel registry.Release, hold registry.BlobHold) error {
	now, err := storeNow(ctx, q)
	if err != nil {
		return err
	}

	for _, hash := range rel.FileHashes() {
		n, countErr := q.CountRegistryBlobHoldsOfHolder(ctx, db.CountRegistryBlobHoldsOfHolderParams{
			Namespace: rel.Address.Namespace.String(), Sha256: hash, Holder: hold.Holder(), NowMs: now,
		})
		if countErr != nil {
			return fmt.Errorf("select registry blob hold: %w", countErr)
		}

		if n == 0 {
			return registry.ErrHoldEnded
		}
	}

	return nil
}

// endRegistryBlobHolds deletes the holds of the namespace that ended, and
// returns the clock of the database.
func endRegistryBlobHolds(ctx context.Context, q *db.Queries, ns namespace.Name) (int64, error) {
	now, err := storeNow(ctx, q)
	if err != nil {
		return 0, err
	}

	err = q.DeleteEndedRegistryBlobHolds(ctx, db.DeleteEndedRegistryBlobHoldsParams{Namespace: ns.String(), NowMs: now})
	if err != nil {
		return 0, fmt.Errorf("delete ended registry blob holds: %w", err)
	}

	return now, nil
}

// registryBlobHeld reports whether a live hold matches want.
func registryBlobHeld(ctx context.Context, q *db.Queries, want db.CountRegistryBlobHoldsParams) (bool, error) {
	n, err := q.CountRegistryBlobHolds(ctx, want)
	if err != nil {
		return false, fmt.Errorf("select registry blob holds: %w", err)
	}

	return n > 0, nil
}
