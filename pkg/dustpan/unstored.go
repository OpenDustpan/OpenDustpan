package dustpan

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/job"
)

// newUnstoredStore builds the store of the recovery files of changing steps
// over the ports of the job artifacts. It returns false when the server lacks
// one of the ports or the job store keeps no recovery file records.
func newUnstoredStore(svc services, cfg *settings) (*job.UnstoredStore, bool, error) {
	records, ok := cfg.jobStore.(job.UnstoredStates)
	if !ok || svc.namespaces == nil {
		return nil, false, nil
	}
	p, ok, err := newJobArtifactParts(svc, cfg)
	if err != nil || !ok {
		return nil, false, err
	}

	store, err := job.NewUnstoredStore(job.UnstoredStoreConfig{
		Records: records, Blobs: p.blobs, Sealer: p.sealer,
		Namespaces: jobNamespaces{namespaces: svc.namespaces}, Now: cfg.now,
	})
	if err != nil {
		return nil, false, fmt.Errorf("recovery file store: %w", err)
	}

	return store, true, nil
}
