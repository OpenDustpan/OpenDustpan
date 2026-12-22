package profile

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// endingContext ends after a number of checks, as a request that the caller
// cancels during the work.
type endingContext struct{ checks int }

// Deadline implements context.Context.
func (*endingContext) Deadline() (time.Time, bool) { return time.Time{}, false }

// Done implements context.Context.
func (*endingContext) Done() <-chan struct{} { return nil }

// Value implements context.Context.
func (*endingContext) Value(any) any { return nil }

// Err implements context.Context.
func (c *endingContext) Err() error {
	if c.checks == 0 {
		return context.Canceled
	}

	c.checks--

	return nil
}

// TestMergeStopsWhenTheContextEnds ends the context in the middle of the merge of
// one import. The merge must stop there, and not merge the other leaves first.
func TestMergeStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	const (
		leaves = 1000
		checks = 10
	)

	paths := &pathBudget{left: MaxOpenPaths, text: MaxOpenPathBytes}
	src, dst := newProfileTree(paths), newProfileTree(paths)

	for i := range leaves {
		var leaf mergeLeaf

		leaf.key = "k" + strconv.Itoa(i)
		leaf.segments = []string{leaf.key}
		leaf.value = i

		if _, err := src.set(&leaf); err != nil {
			t.Fatalf("set: %v", err)
		}
	}

	var root Profile

	err := dst.merge(&endingContext{checks: checks}, src, root)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("merge error = %v, want context.Canceled", err)
	}

	if dst.sets != checks {
		t.Errorf("the merge stored %d leaves after the end of the context, want %d", dst.sets, checks)
	}
}
