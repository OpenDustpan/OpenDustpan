package dustpan

import (
	"errors"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// SourceSnapshotsOption is withSourceSnapshots for the tests outside the package.
func SourceSnapshotsOption(st source.Store) Option { return withSourceSnapshots(st) }

// errNoGitHostService reports options without the store of the service.
var errNoGitHostService = errors.New("the options have no store of the Git host service")

// GitHostService returns the Git host service that a server with opts uses.
func GitHostService(opts ...Option) (*forge.Service, error) {
	cfg := defaultSettings()
	for _, opt := range opts {
		opt(cfg)
	}

	ns, err := namespace.NewService(namespace.Config{
		Store: cfg.namespaceStore, Installation: cfg.installation, Now: cfg.now,
	})
	if err != nil {
		return nil, err
	}

	svc, err := newGitHostService(cfg, ns, metrics.NewServerMetrics("test", time.Unix(1, 0)))
	if err == nil && svc == nil {
		return nil, errNoGitHostService
	}

	return svc, err
}

// SourceBlobs returns the pack blobs of a server with opts. An access outside its
// scope is an error, with no audit entry.
func SourceBlobs(blobs blob.Store, opts ...Option) (*sourcesvc.Blobs, error) {
	cfg := defaultSettings()
	for _, opt := range opts {
		opt(cfg)
	}

	ns, err := namespace.NewService(namespace.Config{
		Store: cfg.namespaceStore, Installation: cfg.installation, Now: cfg.now,
	})
	if err != nil {
		return nil, err
	}

	secrets, err := secret.NewService(secret.Config{
		Keys: cfg.secretKeys, Wrapper: cfg.secretWrapper, Namespaces: ns, Now: cfg.now, MaxBatchBytes: 0,
	})
	if err != nil {
		return nil, err
	}

	refusals, err := blobRefusals(cfg, sourcesvc.BlobFamily())
	if err != nil {
		return nil, err
	}

	return sourcesvc.NewBlobs(blobs, secrets, refusals)
}
