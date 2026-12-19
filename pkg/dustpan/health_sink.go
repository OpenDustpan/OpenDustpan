package dustpan

import (
	"context"
	"errors"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
)

const sinkRecovery = 30 * time.Second

var errSinkLag = errors.New("audit sink delivery is not ready")

// A store can read the first pending entry of every scope in one statement.
// The probe must refuse a failed batch without a second, less strict read.
type sinkLagReader interface {
	AuditSinkLag(ctx context.Context, sink string, now time.Time) (float64, error)
}

// addSinkProbe checks only the API. The worker must keep shipping entries
// while the API is out of rotation. No sinks means no extra store reads.
func (rd *readiness) addSinkProbe(cfg *settings) {
	if len(cfg.auditSinks) == 0 {
		return
	}

	var clock blob.DatabaseClock
	if source, ok := cfg.namespaceStore.(blob.DatabaseClock); ok {
		clock = source
	}
	for i := range rd.parts {
		part := &rd.parts[i]
		if part.name != ComponentAPI {
			continue
		}

		probe := &sinkLagProbe{
			clock: clock, readLag: nil, targets: cfg.auditSinks,
			turn: make(chan struct{}, 1), failed: false, clearSince: time.Time{},
		}
		if cfg.auditShipper != nil {
			probe.readLag = cfg.auditShipper.Lag
			if reader, ok := cfg.namespaceStore.(sinkLagReader); ok {
				probe.readLag = reader.AuditSinkLag
			}
		}
		part.pings = append(part.pings, readinessCheck{name: "sink-lag", ping: probe})
	}
}

// sinkLagProbe serializes samples so overlapping requests cannot clear a
// newer failure with an older result. Waiting consumes the same probe budget.
type sinkLagProbe struct {
	clock      blob.DatabaseClock
	readLag    func(context.Context, string, time.Time) (float64, error)
	targets    []audit.ShipSink
	turn       chan struct{}
	failed     bool
	clearSince time.Time
}

// Ping measures the oldest unshipped entry against database time, even
// when another process owns the sink lease. Only a clear sample starts
// recovery. Another failure restarts the full waiting period.
func (p *sinkLagProbe) Ping(ctx context.Context) error {
	select {
	case p.turn <- struct{}{}:
		defer func() { <-p.turn }()
	case <-ctx.Done():
		return errSinkLag
	}

	now, ok := p.sample(ctx)
	// The endpoint is public. A client disconnect cannot put a healthy
	// instance out of rotation. The probe deadline still counts as a failure.
	if errors.Is(ctx.Err(), context.Canceled) {
		return errSinkLag
	}

	if !ok {
		p.failed = true
		p.clearSince = time.Time{}
		return errSinkLag
	}

	if !p.failed {
		return nil
	}
	if p.clearSince.IsZero() || now.Before(p.clearSince) {
		p.clearSince = now
	}
	if now.Sub(p.clearSince) < sinkRecovery {
		return errSinkLag
	}

	p.failed = false
	p.clearSince = time.Time{}
	return nil
}

// sample fails closed on a missing clock or an incomplete read. Never
// substitute process time or expose a sink name or a driver error.
func (p *sinkLagProbe) sample(ctx context.Context) (time.Time, bool) {
	if p.clock == nil || p.readLag == nil || ctx.Err() != nil {
		return time.Time{}, false
	}

	now, err := p.clock.DatabaseNow(ctx)
	if err != nil || now.IsZero() {
		return time.Time{}, false
	}

	for _, sink := range p.targets {
		lag, err := p.readLag(ctx, sink.Name, now)
		if err != nil || ctx.Err() != nil || lag > serverapi.AuditSinkMaxLagSeconds {
			return time.Time{}, false
		}
	}

	return now, true
}
