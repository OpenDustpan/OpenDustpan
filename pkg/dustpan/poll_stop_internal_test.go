package dustpan

import "testing"

// TestPollStopTwice proves that a second shutdown does not panic.
func TestPollStopTwice(t *testing.T) {
	t.Parallel()

	p := newPollStop()

	for range 2 {
		p.stop()
	}

	select {
	case <-p.ch:
	default:
		t.Fatal("the stop signal is not set")
	}
}
