package gate

import (
	"context"
	"sync"
	"time"
)

// limitMemoAge is the longest time that one request trusts its answer that no
// access limit exists. A request that waits, for example for new log lines,
// asks again after it.
const limitMemoAge = time.Second

// limitMemoKey is the context key of the limitMemo of a request.
type limitMemoKey struct{}

// limitMemo keeps the answer that no access limit exists, for the checks of one
// request. It keeps no other answer: a check under a limit reads the limits.
type limitMemo struct {
	noneAt time.Time
	mu     sync.Mutex
}

// WithLimitMemo returns a context whose access checks ask one time whether an
// access limit exists. The next request asks again, so a new limit holds for it
// on each server of the installation.
func WithLimitMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, limitMemoKey{}, &limitMemo{noneAt: time.Time{}, mu: sync.Mutex{}})
}

// ForgetLimitMemo drops the answer that no access limit exists. A check after
// the request body must see a first limit added while the body arrived.
func ForgetLimitMemo(ctx context.Context) {
	memo, ok := ctx.Value(limitMemoKey{}).(*limitMemo)
	if !ok || memo == nil {
		return
	}

	memo.mu.Lock()
	defer memo.mu.Unlock()
	memo.noneAt = time.Time{}
}

// WithoutLimitMemo returns a context whose access checks always ask, under a
// context that may keep the answer.
func WithoutLimitMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, limitMemoKey{}, (*limitMemo)(nil))
}

// noLimits reports whether the server has no access limit in any scope. It
// returns false when it cannot read the answer, so the caller reads the limits.
func (s *Service) noLimits(ctx context.Context) bool {
	memo, ok := ctx.Value(limitMemoKey{}).(*limitMemo)
	if !ok || memo == nil {
		return s.readNoLimits(ctx)
	}

	memo.mu.Lock()
	defer memo.mu.Unlock()

	asked := s.now()

	// A clock that went back gives a negative age. The answer has no known age
	// then, so the server asks again.
	if age := asked.Sub(memo.noneAt); !memo.noneAt.IsZero() && age >= 0 && age < limitMemoAge {
		return true
	}

	if !s.readNoLimits(ctx) {
		return false
	}

	memo.noneAt = asked

	return true
}

// readNoLimits asks the store whether no access limit exists.
func (s *Service) readNoLimits(ctx context.Context) bool {
	exists, err := s.store.HasAccessLimits(ctx)

	return err == nil && !exists
}
