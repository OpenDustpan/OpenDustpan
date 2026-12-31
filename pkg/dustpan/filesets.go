package dustpan

import (
	"fmt"

	"opendustpan.org/opendustpan/internal/filesets"
)

// newFileSetPurger builds the delete of the uploaded file sets of a purged
// unit. A server whose store gives no lease deletes none of them: the blob
// purge record then stays.
func newFileSetPurger(cfg *settings) (*filesets.Purger, error) {
	refusals, err := blobRefusals(cfg, filesets.BlobFamily())
	if err != nil {
		return nil, fmt.Errorf("file set purge: %w", err)
	}

	purger, err := filesets.NewPurger(filesets.PurgerConfig{
		Blobs: cfg.blobStore, Refusals: refusals, Guard: cfg.blobGuard, Now: cfg.now, Logger: cfg.logger,
		OnWait: blobDeleteWait(cfg.observed),
	})
	if err != nil {
		return nil, fmt.Errorf("file set purge: %w", err)
	}

	return purger, nil
}
