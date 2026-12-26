package bodygate

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// errAnswerSlow reports a client that does not take its answer.
var errAnswerSlow = errors.New("the client took the answer too slowly")

// answer is a ResponseWriter whose client must take the answer in time.
type answer struct {
	http.ResponseWriter

	conn *http.ResponseController
	now  func() time.Time
	// served says that a real server has the connection.
	served bool
	// total is the time in Write since the start.
	total time.Duration
	err   error
}

// Paced returns a writer for an answer that the server gives while it holds a
// reservation. The client must take ProgressBytes in each StallTime, and the whole
// answer in BodyTime. A write to a client that is too slow returns an error, and the
// connection ends. So no client keeps a reservation while it reads nothing.
func (l *Lease) Paced(w http.ResponseWriter) http.ResponseWriter {
	return &answer{
		ResponseWriter: w,
		conn:           http.NewResponseController(w),
		now:            l.body.now,
		served:         l.body.served,
		total:          0,
		err:            nil,
	}
}

// Unwrap lets http.ResponseController find the connection.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *answer) Write(p []byte) (int, error) {
	done := 0

	for a.err == nil && done < len(p) {
		n, err := a.send(p[done:min(done+ProgressBytes, len(p))])
		done += n
		a.err = err
	}

	if a.err != nil {
		return done, a.err
	}

	// A deadline that stays would end the answer while the server works.
	a.err = a.deadline(time.Time{})

	return done, a.err
}

func (a *answer) send(p []byte) (int, error) {
	start := a.now()

	left := min(StallTime, BodyTime-a.total)
	if left <= 0 {
		return 0, errAnswerSlow
	}

	if err := a.deadline(start.Add(left)); err != nil {
		return 0, err
	}

	n, err := a.ResponseWriter.Write(p)
	a.total += a.now().Sub(start)

	if err != nil {
		return n, fmt.Errorf("write the answer: %w", err)
	}

	return n, nil
}

func (a *answer) deadline(t time.Time) error {
	if err := a.conn.SetWriteDeadline(t); err != nil && (a.served || !errors.Is(err, http.ErrNotSupported)) {
		return fmt.Errorf("set the deadline of the answer: %w", err)
	}

	return nil
}
