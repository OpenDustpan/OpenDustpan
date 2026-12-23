package job

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// Limits of the starts that asked the Git host and made no job. A call to the Git
// host spends a budget that all namespaces share, so a caller must not use starts
// that fail to stop the starts of other callers.
const (
	// MaxFailedSourceStartsPerPrincipal is the limit of one principal in
	// FailedSourceStartWindow.
	MaxFailedSourceStartsPerPrincipal = 10
	// MaxFailedSourceStartsPerNamespace is the limit of all principals of one
	// namespace in FailedSourceStartWindow.
	MaxFailedSourceStartsPerNamespace = 30
	// FailedSourceStartWindow is the time that the two limits count in.
	FailedSourceStartWindow = time.Minute
)

// maxSourceLimitKeys bounds the memory of each count. When a count holds more keys
// after it dropped the old ones, it refuses the new key (fail closed).
const maxSourceLimitKeys = 10_000

// ErrSourceLimit reports a start that the service refused before it asked the Git
// host, because too many starts asked it and made no job. No job exists.
// Code rule: docs/reference/code-rules.md lists it.
var ErrSourceLimit = errors.New("too many starts asked the Git host and made no job")

// SourceLimitError is an ErrSourceLimit with the time to wait.
type SourceLimitError struct {
	// After is the time after which a start can pass.
	After time.Duration
}

// Error implements error. It is the text for the caller too.
func (*SourceLimitError) Error() string {
	return fmt.Sprintf("%v: the limit in %d seconds is %d for a principal and %d for a namespace",
		ErrSourceLimit, int(FailedSourceStartWindow/time.Second), MaxFailedSourceStartsPerPrincipal,
		MaxFailedSourceStartsPerNamespace)
}

// Unwrap returns ErrSourceLimit.
func (*SourceLimitError) Unwrap() error { return ErrSourceLimit }

// SourceLimit counts the starts that asked the Git host and made no job. A start
// counts before the call, and gives its count back when it stores a new job. The
// counts live in memory: a restart or another instance starts with none, which is
// a bound on a burst and not a quota.
type sourceLimit struct {
	mu          sync.Mutex
	byPrincipal sourceCounts
	byNamespace sourceCounts
}

// sourceCounts are the times of the counted starts of each key, oldest first.
type sourceCounts map[string][]time.Time

// NewSourceLimit returns a limit with no counts, for ServiceConfig.SourceLimit. A
// server has one limit for all its job services: with one for each service, a caller
// gets the limits again on each route.
func NewSourceLimit() func(principal string, ns namespace.Name, now time.Time) (giveBack func(), err error) {
	return emptySourceLimit().admit
}

func emptySourceLimit() *sourceLimit {
	return &sourceLimit{mu: sync.Mutex{}, byPrincipal: sourceCounts{}, byNamespace: sourceCounts{}}
}

// admit counts a start of principal in ns at now and returns the function that gives
// the count back. It returns a *SourceLimitError, and counts nothing, when one of
// the two limits is reached.
func (l *sourceLimit) admit(principal string, ns namespace.Name, now time.Time) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	wait := max(
		l.byPrincipal.wait(principal, MaxFailedSourceStartsPerPrincipal, now),
		l.byNamespace.wait(string(ns), MaxFailedSourceStartsPerNamespace, now),
	)
	if wait > 0 {
		return nil, &SourceLimitError{After: wait}
	}

	l.byPrincipal[principal] = append(l.byPrincipal[principal], now)
	l.byNamespace[string(ns)] = append(l.byNamespace[string(ns)], now)

	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()

		l.byPrincipal.giveBack(principal, now)
		l.byNamespace.giveBack(string(ns), now)
	}, nil
}

// wait drops the times that left the window, and returns the time until a start of
// key can pass, or 0.
func (c sourceCounts) wait(key string, limit int, now time.Time) time.Duration {
	for k, times := range c {
		for len(times) > 0 && now.Sub(times[0]) >= FailedSourceStartWindow {
			times = times[1:]
		}

		if len(times) == 0 {
			delete(c, k)
		} else {
			c[k] = times
		}
	}

	times, known := c[key]

	switch {
	case !known && len(c) >= maxSourceLimitKeys:
		return FailedSourceStartWindow
	case len(times) >= limit:
		return max(times[0].Add(FailedSourceStartWindow).Sub(now), time.Second)
	default:
		return 0
	}
}

// giveBack drops one start of key at the time at.
func (c sourceCounts) giveBack(key string, at time.Time) {
	times := c[key]

	for i := range times {
		if !times[i].Equal(at) {
			continue
		}

		if len(times) == 1 {
			delete(c, key)
		} else {
			c[key] = append(times[:i:i], times[i+1:]...)
		}

		return
	}
}
