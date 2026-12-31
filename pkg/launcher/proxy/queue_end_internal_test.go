package proxy

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
)

// TestQueueEnd checks the number of the missing records that the sink gets one time after
// its last batch, which errors of the end mark the queue tries again, and that Close
// names the errors of requests with no record so that the runner operator sees them.
//
// Guards under test: miss, mark and its limit of tries.
func TestQueueEnd(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		// write is the answer of the sink to each batch, and ends to the end marks.
		write  error
		ends   []error
		missed int
		want   []int64
		err    error
	}{
		"complete":                 {nil, nil, 0, []int64{0}, nil},
		"requests with no record":  {nil, nil, 3, []int64{3}, ErrRecordsLost},
		"the sink is gone":         {errQueueSink, nil, 1, []int64{3}, ErrRecordsLost},
		"the sink refused":         {ErrRecordsRefused, nil, 0, []int64{2}, ErrRecordsLost},
		"the phase is over":        {ErrRecordsEnded, nil, 0, nil, ErrRecordsLost},
		"the mark fails one time":  {nil, []error{errQueueSink}, 1, []int64{1, 1}, ErrRecordsLost},
		"the mark fails each time": {nil, []error{errQueueSink, errQueueSink, errQueueSink}, 0, []int64{0, 0, 0}, errQueueSink},
		"the mark is refused":      {nil, []error{ErrRecordsRefused}, 0, []int64{0}, ErrRecordsRefused},
		"the mark is too late":     {nil, []error{ErrRecordsEnded}, 0, []int64{0}, ErrRecordsEnded},
	} {
		synctest.Test(t, func(t *testing.T) {
			e := newQueueEnv(t, 10, tt.write)
			e.sink.endErrs = tt.ends
			e.put(2, "/a")

			for range tt.missed {
				e.q.miss()
			}

			if err := e.q.close(); !errors.Is(err, tt.err) || (err == nil) != (tt.err == nil) {
				t.Errorf("%s: close = %v, want %v", name, err, tt.err)
			}

			if !slices.Equal(e.sink.ends, tt.want) {
				t.Errorf("%s: end marks = %v, want %v", name, e.sink.ends, tt.want)
			}
		})
	}
}
