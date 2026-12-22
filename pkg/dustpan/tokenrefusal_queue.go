package dustpan

import (
	"context"
	"sync"

	"opendustpan.org/opendustpan/internal/denylimit"
)

// maxQueuedRefusals is the largest number of refusals that wait in one lane.
const maxQueuedRefusals = 1024

// refusalLane is one waiting line of a refusalQueue.
type refusalLane int

const (
	// namedLane holds the refusals of stored tokens. Only the secret of a stored
	// token puts a refusal there, so a flood of guesses cannot fill it.
	namedLane refusalLane = iota
	// unknownLane holds the refusals of values that name no token.
	unknownLane
	// refusalLanes is the number of lanes.
	refusalLanes
)

// refusalQueue records the refusals of access tokens after their answers. The
// request puts one job in a lane, and one goroutine runs the jobs.
//
// The work before an answer must not depend on what the token is: a revoked
// token whose entry the request itself writes would answer later than a value
// that is only counted, and the time would tell that a secret was once real. So
// the limiter and the audit log belong to the goroutine, and never to the
// request.
//
// The goroutine ends when no job waits, and the next job starts it again.
type refusalQueue struct {
	limiter *denylimit.Limiter

	mu    sync.Mutex
	lanes [refusalLanes][]func()
	// lost counts the refusals that found their lane full.
	lost [refusalLanes]int
	// idle is closed when the goroutine ends. nil means that none runs.
	idle chan struct{}
}

// newRefusalQueue returns an empty queue whose jobs use limiter.
func newRefusalQueue(limiter *denylimit.Limiter) *refusalQueue {
	return &refusalQueue{
		limiter: limiter, mu: sync.Mutex{}, lanes: [refusalLanes][]func(){}, lost: [refusalLanes]int{}, idle: nil,
	}
}

// add puts job in lane and never waits for a job. A full lane counts the refusal
// as lost. The goroutine calls writeLost with that count when no job waits, and
// counts it again when writeLost reports false.
func (q *refusalQueue) add(lane refusalLane, job func(), writeLost func(refusalLane, int) bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.lanes[lane]) >= maxQueuedRefusals {
		q.lost[lane]++
	} else {
		q.lanes[lane] = append(q.lanes[lane], job)
	}

	if q.idle == nil {
		q.idle = make(chan struct{})

		go q.run(writeLost)
	}
}

// run runs the jobs until none waits, and then writes the lost counts.
func (q *refusalQueue) run(writeLost func(refusalLane, int) bool) {
	for {
		job := q.next()
		if job == nil {
			q.writeLost(writeLost)

			if q.end() {
				return
			}

			continue
		}

		job()
	}
}

// next takes the next job, or returns nil. A stored token goes first.
func (q *refusalQueue) next() func() {
	q.mu.Lock()
	defer q.mu.Unlock()

	for lane := range q.lanes {
		if len(q.lanes[lane]) > 0 {
			job := q.lanes[lane][0]
			q.lanes[lane][0] = nil
			q.lanes[lane] = q.lanes[lane][1:]

			return job
		}
	}

	return nil
}

// end marks the queue as idle and reports true when no job waits.
func (q *refusalQueue) end() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	for lane := range q.lanes {
		if len(q.lanes[lane]) > 0 {
			return false
		}
	}

	close(q.idle)
	q.idle = nil

	return true
}

// writeLost gives the lost count of each lane to write.
func (q *refusalQueue) writeLost(write func(refusalLane, int) bool) {
	for lane := range refusalLanes {
		q.mu.Lock()
		n := q.lost[lane]
		q.lost[lane] = 0
		q.mu.Unlock()

		if n > 0 && !write(lane, n) {
			q.mu.Lock()
			q.lost[lane] += n
			q.mu.Unlock()
		}
	}
}

// wait waits until no job runs or waits, or until ctx ends.
func (q *refusalQueue) wait(ctx context.Context) {
	q.mu.Lock()
	idle := q.idle
	q.mu.Unlock()

	if idle == nil {
		return
	}

	select {
	case <-idle:
	case <-ctx.Done():
	}
}

// unwritten returns the number of refusals that no entry stands for.
func (q *refusalQueue) unwritten() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	n := 0
	for lane := range q.lanes {
		n += len(q.lanes[lane]) + q.lost[lane]
	}

	return n
}
