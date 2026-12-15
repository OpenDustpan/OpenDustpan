package metrics

import (
	"context"
	"sync"
	"time"
)

const (
	nameLockTTL         = 2 * time.Second
	nameLockReadTimeout = 5 * time.Second
)

// NameLockRowReader returns the number of name lock rows or a read error.
type NameLockRowReader func(ctx context.Context) (int64, error)

// RegisterNameLockRows adds the installation row count and its read errors.
// Concurrent scrapes share one read, including when that read fails.
func RegisterNameLockRows(reg *Registry, read NameLockRowReader, now func() time.Time) {
	failures := reg.NewCounter(
		"dustpan_name_locks_read_errors_total",
		"Failed reads of the name lock row count.",
		nil,
		1,
	)
	failures.Add(0)

	g := &nameLockGauge{read: read, now: now, failures: failures, mu: sync.Mutex{}, expires: time.Time{}, rows: 0}
	reg.RegisterFunc("dustpan_name_locks", "Name lock rows in all scopes, 0 when a read fails.", g.value)
}

type nameLockGauge struct {
	read     NameLockRowReader
	now      func() time.Time
	failures *Counter
	mu       sync.Mutex
	expires  time.Time
	rows     int64
}

func (g *nameLockGauge) value() float64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.now().Before(g.expires) {
		return float64(g.rows)
	}

	ctx, cancel := context.WithTimeout(context.Background(), nameLockReadTimeout)
	defer cancel()

	n, err := g.read(ctx)
	if err != nil {
		g.failures.Inc()
		n = 0
	}

	g.rows = n
	g.expires = g.now().Add(nameLockTTL)

	return float64(g.rows)
}
