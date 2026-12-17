package dustpan

import (
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/metrics"
)

// registerNameLockMetrics omits both families when the store cannot count rows.
func registerNameLockMetrics(registry *metrics.Registry, cfg *settings) {
	if counter, ok := cfg.namespaceStore.(authgate.NameLockRowCounter); ok {
		metrics.RegisterNameLockRows(registry, counter.CountNameLockRows, cfg.now)
	}
}
