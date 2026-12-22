package dustpan

import (
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
)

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

	return newGitHostService(cfg, ns, metrics.NewServerMetrics("test", time.Now()))
}
