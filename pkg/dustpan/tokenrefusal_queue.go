package dustpan

import (
	"context"
	"sync"
	"time"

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
	lanes [refusalLanes][]refusalJob
	// lost counts the refusals that found their lane full.
	lost [refusalLanes]int
	// running is 1 while a job runs, else 0.
	running int
	// cancel ends the context of the running job, or is nil. stopped means that no
	// job starts any more.
	cancel  context.CancelFunc
	stopped bool
	// idle is closed when the goroutine ends. nil means that none runs.
	idle chan struct{}
}

// refusalJob records one refusal. It must not panic, and it runs with a context
// from hold.
type refusalJob func()

// lostWriter writes the lost count of a lane, and reports whether it did. It runs
// with a context from hold too.
type lostWriter func(lane refusalLane, count int) bool

// newRefusalQueue returns an empty queue whose jobs use limiter.
func newRefusalQueue(limiter *denylimit.Limiter) *refusalQueue {
	return &refusalQueue{
		limiter: limiter, mu: sync.Mutex{}, lanes: [refusalLanes][]refusalJob{}, lost: [refusalLanes]int{},
		running: 0, cancel: nil, stopped: false, idle: nil,
	}
}

// add puts job in lane and never waits for a job. A full lane counts the refusal
// as lost. The goroutine calls writeLost with that count when no job waits, and
// counts it again when writeLost reports false. A stopped queue only counts.
func (q *refusalQueue) add(lane refusalLane, job refusalJob, writeLost lostWriter) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.stopped {
		q.lost[lane]++

		return
	}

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
func (q *refusalQueue) run(writeLost lostWriter) {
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

// next takes the next job, or returns nil. A stored token goes first. The job
// before it has ended.
func (q *refusalQueue) next() refusalJob {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.running = 0

	if q.stopped {
		return nil
	}

	for lane := range q.lanes {
		if len(q.lanes[lane]) == 0 {
			continue
		}

		job := q.lanes[lane][0]
		q.lanes[lane][0] = nil
		q.lanes[lane] = q.lanes[lane][1:]
		q.running = 1

		return job
	}

	return nil
}

// end marks the queue as idle and reports true when no job waits, or when the
// queue is stopped. A job can arrive after next found none, so end looks again.
func (q *refusalQueue) end() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	for lane := range q.lanes {
		if len(q.lanes[lane]) > 0 && !q.stopped {
			return false
		}
	}

	close(q.idle)
	q.idle = nil

	return true
}

// writeLost gives the lost count of each lane to write.
func (q *refusalQueue) writeLost(write lostWriter) {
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

// hold returns the context of the running job: ctx without its end, because a job
// outlives its request. stop ends it. The caller calls the cancel function when
// the job ends.
func (q *refusalQueue) hold(ctx context.Context) (context.Context, context.CancelFunc) {
	q.mu.Lock()
	defer q.mu.Unlock()

	held, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if q.stopped {
		cancel()
	}

	q.cancel = cancel

	return held, cancel
}

// countLost counts one refusal whose job failed.
func (q *refusalQueue) countLost(lane refusalLane) {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.lost[lane]++
}

// wait waits until no job runs or waits, or until ctx ends. It reports whether
// the queue became idle.
func (q *refusalQueue) wait(ctx context.Context) bool {
	q.mu.Lock()
	idle := q.idle
	q.mu.Unlock()

	if idle == nil {
		return true
	}

	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}

// stopGrace is the time that stop gives the running job to end.
const stopGrace = time.Second

// stop ends the context of the running job and starts no other one: the caller
// can close the store after the last flush. It waits a short time for the
// running job, so that the count of that job is complete. A stopped queue never
// starts again: a refusal after it is only counted.
func (q *refusalQueue) stop(ctx context.Context) {
	q.mu.Lock()

	q.stopped = true
	if q.cancel != nil {
		q.cancel()
	}

	q.mu.Unlock()

	graceCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGrace)
	defer cancel()

	q.wait(graceCtx)
}

// unwritten returns the number of refusals that no entry stands for.
func (q *refusalQueue) unwritten() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	n := q.running
	for lane := range q.lanes {
		n += len(q.lanes[lane]) + q.lost[lane]
	}

	return n
}
