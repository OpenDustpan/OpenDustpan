package refusal

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errOverflowAppend = errors.New("record aggregate denial")

// FencedStore limits denials while preserving the original namespace fence.
type FencedStore struct {
	audit.Store

	recorder *Recorder
}

// FencedDenials counts repeatable domain denials under ADR 382. Use only
// with fixed, server-authored reasons. The caller has already resolved
// the namespace and must retain that exact fence for the first append.
// A counted denial returns a zero entry because no new row was written.
func (r *Recorder) FencedDenials() FencedStore {
	return FencedStore{Store: r.store, recorder: r}
}

// Append records a first refusal or counts a repeat.
func (s FencedStore) Append(ctx context.Context, fence namespace.Fence, entry audit.Entry) (audit.Entry, error) {
	if entry.Outcome != audit.OutcomeDenied {
		return s.Store.Append(ctx, fence, entry)
	}
	var empty audit.Entry
	r := s.recorder
	key := denylimit.Key{
		Principal: Clean(entry.Subject, maxSubjectBytes),
		Action:    entry.Action,
		Scope:     fence.Namespace,
		Kind:      "unit:" + Clean(entry.Reason, MaxCodeBytes),
	}.ForJob(entry.JobID)
	decision := r.limiter.Allow(key)
	defer r.flushAfter(ctx, decision.Flush)
	if !decision.Write {
		return empty, nil
	}
	if decision.Overflow {
		if !r.write(ctx, overflowEntry(decision.Suppressed)) {
			r.limiter.Release(key, decision)
			return empty, errOverflowAppend
		}
		return empty, nil
	}
	if decision.Suppressed > 0 {
		entry.Reason += fmt.Sprintf("; %d further refusals since the last entry", decision.Suppressed)
	}
	saved, err := s.Store.Append(ctx, fence, entry)
	if err != nil {
		r.limiter.Release(key, decision)
		return empty, fmt.Errorf("append fenced denial: %w", err)
	}
	return saved, nil
}
