package filesets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// PurgerConfig holds the dependencies of a Purger.
type PurgerConfig struct {
	Blobs blob.Store
	// Refusals records a blob key outside the scope of its namespace.
	Refusals scopeaudit.Recorder
	// Guard gives the lease that each delete holds. With no guard the purger
	// deletes nothing and returns blobguard.ErrNoWatch.
	Guard  blobguard.Leases
	Now    func() time.Time
	Logger *slog.Logger
	// OnWait counts a delete that waits for a backup or a restore. It is
	// optional.
	OnWait blobguard.WaitCounter
}

// Purger deletes the tar files of purged units.
type Purger struct {
	cfg PurgerConfig
}

// NewPurger returns a Purger. It returns ErrInvalid when a dependency is
// missing. A missing guard is not an error here: each delete fails closed.
func NewPurger(cfg PurgerConfig) (*Purger, error) {
	if cfg.Blobs == nil || cfg.Refusals == nil || cfg.Now == nil || cfg.Logger == nil {
		return nil, fmt.Errorf("%w: the purger has a missing dependency", ErrInvalid)
	}

	return &Purger{cfg: cfg}, nil
}

// DeleteUnit deletes every blob in the directory of the unit, also one of an
// unexpected form. The caller deleted the rows of the unit first, and takes ns
// from the row of the purge or from its blob purge record, never from a request
// field. It returns an error when a blob may remain, so the caller keeps the
// blob purge record. A running backup or restore keeps every blob and returns
// an error that matches blobguard.ErrWait. No error names a blob key.
func (p *Purger) DeleteUnit(ctx context.Context, ns namespace.ID, tool, unitID string) error {
	rel, err := UnitDir(tool, unitID)
	if err != nil {
		return err
	}

	view, err := blob.NewScoped(p.cfg.Blobs, ns)
	if err != nil {
		return fmt.Errorf("scope of file sets: %w", err)
	}

	dir := view.Prefix() + rel
	failed := 0

	var guardErr error

	err = blob.WalkPages(ctx, view, dir, func(page []blob.Object) error {
		for i := range page {
			deleted, leaseErr := p.deleteOne(ctx, ns, view, dir, page[i].Key)
			if leaseErr != nil {
				guardErr = leaseErr

				return leaseErr
			}

			if !deleted {
				failed++
			}
		}

		return nil
	})

	switch {
	case guardErr != nil:
		return fmt.Errorf("delete file sets of unit %s: %w", unitID, guardErr)
	case errors.Is(err, blob.ErrOutOfScope):
		recordErr := p.cfg.Refusals.RecordOutOfScope(ctx, ns, "list", scopeaudit.OutsideNamespace)

		return errors.Join(fmt.Errorf("list file sets of unit %s: %w", unitID, blob.ErrOutOfScope), recordErr)
	case err != nil:
		// The text of the store can hold a key, so the error keeps only that the
		// list failed and whether the context ended.
		return errors.Join(fmt.Errorf("list file sets of unit %s: %w", unitID, errList), ctx.Err())
	case failed > 0:
		return fmt.Errorf("%w: %d files of unit %s", errRemain, failed, unitID)
	default:
		return nil
	}
}

// Errors of a purge.
var (
	errList   = errors.New("the blob store did not list the files")
	errRemain = errors.New("file sets of a purged unit remain")
)

// deleteOne deletes one blob under a lease of its own, so a restore that starts
// during the walk keeps the blobs that are left. It returns an error only when
// it holds no lease, and then the walk stops.
func (p *Purger) deleteOne(
	ctx context.Context, ns namespace.ID, view *blob.Scoped, dir string, key blob.Key,
) (bool, error) {
	// Defense in depth: the store lists only the directory, and the view checks
	// the namespace. This check stays so that a listing fault never deletes the
	// blob of another unit of the namespace.
	if !strings.HasPrefix(key.String(), dir) {
		if err := p.cfg.Refusals.RecordOutOfScope(ctx, ns, "delete", scopeaudit.OutsideUnitDirectory); err != nil {
			p.cfg.Logger.ErrorContext(
				ctx,
				"refusal of a file set delete not recorded",
				slog.String("error", err.Error()),
			)
		}

		return false, nil
	}

	leaseCtx, release, err := blobguard.HoldLease(ctx, p.cfg.Guard, ident.NewID("dlt-"), p.cfg.Now)
	if err != nil {
		p.cfg.OnWait.Count(err)

		return false, err
	}

	deleteErr := blob.DeleteRetried(leaseCtx, view, key)

	if err := release(ctx); err != nil {
		p.cfg.Logger.WarnContext(ctx, "blob delete lease not released", slog.String("error", err.Error()))
	}

	return deleteErr == nil, nil
}
