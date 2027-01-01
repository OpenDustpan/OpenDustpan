// Package recheck repeats the checks of the caller of a request after the last
// byte of its body. A client can send a body slowly, and nothing limits the
// time. In that time a session can end, a token can be revoked, a person can be
// disabled and a grant can be removed. Without this package, the request acts
// with the checks of its start.
//
// The request middleware starts a Watch. Each check that passes before the end
// of the body adds itself with Add: the lookup of a token, the lookup of a
// session, and each authorization. When the handler reads the end of the body,
// the Watch runs these checks again. When one refuses, the read returns that
// refusal in place of io.EOF, so the handler never gets a complete body, and
// Writer replaces the answer of the handler with the refusal.
//
// The Watch is the one place that has an audit entry written for a refusal after
// the body. A check writes none, so a new cause cannot come without its entry.
//
// Defense in depth: this is not the last check of a write. A caller can lose its
// rights between the end of the body and the commit. A store that must refuse
// such a write checks the caller again in the transaction of the write, and does
// not rely on this package.
package recheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrRefused reports a read of a body whose caller lost its rights before the
// last byte. A RefusedError matches it.
var ErrRefused = errors.New("the caller of the request lost its access while the body arrived")

// ErrPanicked is the cause of the refusal of a check that panicked.
var ErrPanicked = errors.New("a check of the caller panicked after the request body")

// errChecking is the cause of the refusal that holds while the checks run.
var errChecking = errors.New("the checks of the caller did not end")

// RefusedError is what a read of the body returns for a refusal. It matches
// ErrRefused and no other error. It has no Unwrap method, because the cause can be
// an error of a network call that wraps io.EOF, and a reader would take that for
// the end of the body.
type RefusedError struct{ cause error }

// Error implements error. The text does not hold the cause.
func (*RefusedError) Error() string { return ErrRefused.Error() }

// Is reports whether target is ErrRefused.
func (*RefusedError) Is(target error) bool { return target == ErrRefused }

// Cause returns the error of the check, for the answer and the log.
func (e *RefusedError) Cause() error { return e.cause }

// deniedError marks the error of a check as a refusal.
type deniedError struct{ error }

func (e *deniedError) Unwrap() error { return e.error }

// Denied marks err as a refusal of the caller. A check uses it for a refusal that
// wraps neither identity.ErrDenied nor identity.ErrUnauthenticated. Each other
// error is a failure of the check.
func Denied(err error) error { return &deniedError{error: err} }

// Check is one check of the caller that a Watch runs again. Caller, Action and
// Object are what the audit entry of a refusal names.
type Check struct {
	// Repeat runs the check again. It must not write an audit entry.
	Repeat func() error
	// Denied writes the entry of a refusal, when the entry has a place of its own,
	// for example the log of a namespace. Nil gives the refusal to Hooks.Refused.
	// A failure always goes to Hooks.Refused.
	Denied func(cause error)
	Caller identity.Principal
	Action string
	Object string
	// Reason is the fixed reason of the entry of a refusal. Hooks.Refused chooses
	// one from the cause when it is empty.
	Reason string
}

// Refusal is one refusal of a Watch: the check that refused, and its error.
type Refusal struct {
	Cause error
	Check Check
	// Failed is true when the check ended with an error that refuses nobody, for
	// example an error of the store, or with a panic.
	Failed bool
}

// AnswerFunc writes the error answer of one API. It gets the cause of the refusal.
type AnswerFunc func(ctx context.Context, w http.ResponseWriter, err error)

// Hooks are what a Watch does with a refusal. Both must be set.
type Hooks struct {
	// Answer writes the answer, unless AnswerWith sets another function.
	Answer AnswerFunc
	// Refused writes the audit entry of a refusal, before the read of the body
	// returns it. The Watch calls it one time, unless Check.Denied wrote the entry.
	Refused func(ctx context.Context, refusal Refusal)
}

// Watch holds the checks of one request.
type Watch struct {
	mu sync.Mutex
	// forget drops what the request keeps in memory, so that a check reads
	// the store again.
	forget []func(ctx context.Context)
	checks []Check
	hooks  Hooks
	// ended is true after the end of the body, and refusal is the result of the
	// checks then.
	ended   bool
	refusal *RefusedError
	// recorded is true after the entry of the refusal.
	recorded bool
}

type watchKey struct{}

// Start returns r with a Watch of its body, and the Watch. A request with no
// body has nothing to wait for: it comes back unchanged with a nil Watch. A
// nil Watch is valid and does nothing.
func Start(r *http.Request, hooks Hooks) (*http.Request, *Watch) {
	if r.Body == nil || r.Body == http.NoBody {
		return r, nil
	}

	w := &Watch{mu: sync.Mutex{}, forget: nil, checks: nil, hooks: hooks, ended: false, refusal: nil, recorded: false}
	ctx := context.WithValue(r.Context(), watchKey{}, w)
	r = r.WithContext(ctx)
	r.Body = &body{next: r.Body, watch: w, end: func() *RefusedError { return w.end(ctx) }}

	return r, w
}

func from(ctx context.Context) *Watch {
	w, ok := ctx.Value(watchKey{}).(*Watch)
	if !ok {
		return nil
	}

	return w
}

// Add gives check to the Watch of ctx. The caller calls it after the same check
// passed. It does nothing with no Watch, and after the end of the body: a check
// that passes then is not old.
func Add(ctx context.Context, check Check) {
	if w := from(ctx); w != nil {
		w.mu.Lock()
		defer w.mu.Unlock()

		if !w.ended {
			w.checks = append(w.checks, check)
		}
	}
}

// Recorded reports whether the Watch of ctx refused the caller and had the entry of
// that refusal written. A handler then writes no second entry for the failed read.
func Recorded(ctx context.Context) bool {
	w := from(ctx)
	if w == nil {
		return false
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	return w.recorded
}

// Forget gives drop to w. The Watch calls it one time, before it runs the checks
// again. drop gets the context of the request with its watch, and clears a memory of
// the request, for example its access cache.
func (w *Watch) Forget(drop func(ctx context.Context)) {
	if w == nil {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	w.forget = append(w.forget, drop)
}

// AnswerWith sets the function that writes a refusal, for an API whose errors
// have a form of their own. It does nothing with no Watch.
func AnswerWith(ctx context.Context, answer AnswerFunc) {
	if w := from(ctx); w != nil {
		w.mu.Lock()
		defer w.mu.Unlock()

		w.hooks.Answer = answer
	}
}

// end runs the checks at the first call and returns the refusal, or nil. Each
// later call returns the same result.
func (w *Watch) end(ctx context.Context) *RefusedError {
	todo, first := w.close()
	if !first {
		_, refusal := w.refused()

		return refusal
	}

	// The checks and the hook can call Add, so they run without the lock.
	refusal := w.run(ctx, todo)

	w.mu.Lock()
	defer w.mu.Unlock()

	w.refusal = refusal

	return refusal
}

// collected is what a Watch collected before the end of the body.
type collected struct {
	forget []func(ctx context.Context)
	checks []Check
}

// close ends the collection of checks and returns them. The bool is false for each
// later call.
func (w *Watch) close() (collected, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.ended {
		return collected{forget: nil, checks: nil}, false
	}

	// Fail closed: a check that panics leaves this refusal, and a second reader
	// gets it while the checks run.
	w.ended, w.refusal = true, &RefusedError{cause: errChecking}

	return collected{forget: w.forget, checks: w.checks}, true
}

// run drops the memory of the request and runs the checks up to the first refusal.
// It has the entry of that refusal written. A panic gets its entry too, and goes on.
func (w *Watch) run(ctx context.Context, todo collected) *RefusedError {
	var check Check

	ended := false

	defer func() {
		if !ended {
			w.record(ctx, check, ErrPanicked)
		}
	}()

	if len(todo.checks) > 0 {
		check = todo.checks[0]
	}

	for _, drop := range todo.forget {
		drop(ctx)
	}

	for i := range todo.checks {
		check = todo.checks[i]

		if err := check.Repeat(); err != nil {
			ended = true

			w.record(ctx, check, err)

			return &RefusedError{cause: err}
		}
	}

	ended = true

	return nil
}

// record has the one entry of the refusal err of check written.
func (w *Watch) record(ctx context.Context, check Check, err error) {
	_, marked := errors.AsType[*deniedError](err)

	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()

		w.recorded = true
	}()

	denied := marked || errors.Is(err, identity.ErrDenied) || errors.Is(err, identity.ErrUnauthenticated)

	if denied && check.Denied != nil {
		check.Denied(err)

		return
	}

	w.hooks.Refused(ctx, Refusal{Cause: err, Check: check, Failed: !denied})
}

func (w *Watch) refused() (AnswerFunc, *RefusedError) {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.hooks.Answer, w.refusal
}

// body is the body of a watched request.
type body struct {
	next  io.ReadCloser
	watch *Watch
	// end runs the checks of the watch and returns the refusal, or nil.
	end func() *RefusedError
}

// Read implements io.Reader. With a refusal it returns no byte of the last
// read: a decoder that has a complete value does not look at the error. The end of
// the body is exactly io.EOF, because readers compare it with ==.
func (b *body) Read(p []byte) (int, error) {
	// Defense in depth: a refusal never matches io.EOF, so a reader stops at the
	// first one. This check stays so that a reader that goes on gets the refusal
	// again and no byte, whatever the reader below gives then.
	if _, refusal := b.watch.refused(); refusal != nil {
		return 0, refusal
	}

	n, err := b.next.Read(p)
	if err == nil {
		return n, nil
	}

	if !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("read the request body: %w", err)
	}

	if refusal := b.end(); refusal != nil {
		return 0, refusal
	}

	return n, io.EOF
}

// Close implements io.Closer.
func (b *body) Close() error {
	if err := b.next.Close(); err != nil {
		return fmt.Errorf("close the request body: %w", err)
	}

	return nil
}
