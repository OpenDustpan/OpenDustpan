package metrics

import (
	"context"
	"sync/atomic"
	"time"
)

// backupReadTimeout bounds the store read of one scrape.
const backupReadTimeout = 5 * time.Second

// backupReadTTL is how long a read of the last good backup stays valid, so
// that a fast scraper does not read the store at each request.
const backupReadTTL = 2 * time.Second

// LastBackupReader reads the end time of the newest good backup, or the zero
// time when no good backup exists.
type LastBackupReader func(ctx context.Context) (time.Time, error)

// BackupFailures counts the failed backups by cause.
type BackupFailures struct {
	counter *Counter
}

// Inc counts one failed backup with cause. The caller passes only a cause of
// the list that RegisterBackups got.
func (f *BackupFailures) Inc(cause string) { f.counter.Inc(cause) }

// lastBackupSnapshot is one read of the last good backup.
type lastBackupSnapshot struct {
	readAt time.Time
	value  float64
}

// lastBackupGauge serves the time of the last good backup from the store.
type lastBackupGauge struct {
	read       LastBackupReader
	now        func() time.Time
	readErrors *Counter
	last       atomic.Pointer[lastBackupSnapshot]
}

// value returns the end time of the newest good backup in Unix seconds, or 0
// when none exists or the read fails. A failed read counts in
// dustpan_backup_read_errors_total.
func (g *lastBackupGauge) value() float64 {
	if s := g.last.Load(); s != nil && g.now().Sub(s.readAt) < backupReadTTL {
		return s.value
	}

	ctx, cancel := context.WithTimeout(context.Background(), backupReadTimeout)
	defer cancel()

	at, err := g.read(ctx)

	s := &lastBackupSnapshot{readAt: g.now(), value: 0}

	switch {
	case err != nil:
		g.readErrors.Inc()
	case !at.IsZero():
		s.value = float64(at.UnixMilli()) / float64(time.Second/time.Millisecond)
	default:
		// No good backup exists, so the value stays 0.
	}

	g.last.Store(s)

	return s.value
}

// RegisterBackups adds dustpan_backup_last_success_timestamp_seconds,
// dustpan_backup_failures_total and dustpan_backup_read_errors_total to reg.
// causes is the complete list of the values of the label cause. The time comes
// from read at the scrape and not from the memory of the process, so it is
// right after a restart and the same on each instance.
func RegisterBackups(reg *Registry, causes []string, read LastBackupReader, now func() time.Time) *BackupFailures {
	failures := reg.NewCounter("dustpan_backup_failures_total",
		"Failed backups by cause.", []string{"cause"}, len(causes))

	// Each series starts at 0, so an alert on increase() sees the first
	// failure.
	for _, cause := range causes {
		failures.Add(0, cause)
	}

	readErrors := reg.NewCounter("dustpan_backup_read_errors_total",
		"Scrapes that could not read the last good backup, which leave its gauge at 0.", nil, 1)
	readErrors.Add(0, []string{}...)

	gauge := &lastBackupGauge{
		read: read, now: now, readErrors: readErrors, last: atomic.Pointer[lastBackupSnapshot]{},
	}

	reg.RegisterFunc("dustpan_backup_last_success_timestamp_seconds",
		"Unix time of the end of the last good backup, 0 when none exists or the read fails.",
		gauge.value)

	return &BackupFailures{counter: failures}
}
