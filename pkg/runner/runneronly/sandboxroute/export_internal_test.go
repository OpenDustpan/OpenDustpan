package sandboxroute

import (
	"context"
	"time"
)

// DialFunc is the dial of the probe, for a test that gives one.
type DialFunc = dialFunc

// ProbeWith is Probe with the dial as a parameter.
func ProbeWith(ctx context.Context, addr string, limit time.Duration, dial DialFunc) (Result, error) {
	return probeVia(ctx, addr, limit, dial, time.Now)
}

// ProbeWithClock is ProbeWith with the clock of the probe as a parameter.
func ProbeWithClock(
	ctx context.Context, addr string, limit time.Duration, dial DialFunc, now func() time.Time,
) (Result, error) {
	return probeVia(ctx, addr, limit, dial, now)
}
