package recheck

import (
	"fmt"
	"net/http"
)

// Serve serves r with next. When the Watch refused the caller, the refusal takes
// the place of the answer of next, unless next started its answer before the end
// of the body. A nil Watch serves r with no change.
func (w *Watch) Serve(rw http.ResponseWriter, r *http.Request, next http.Handler) {
	if w == nil {
		next.ServeHTTP(rw, r)

		return
	}

	ctx := r.Context()
	a := &answerWriter{
		ResponseWriter: rw, watch: w,
		refuse:  func(answer AnswerFunc, refusal error) { answer(ctx, rw, refusal) },
		started: false, replaced: false,
	}
	next.ServeHTTP(a, r)

	// A handler that writes nothing gives a 200 with no body. A refused request
	// must not end that way.
	a.replace()
}

// answerWriter replaces the answer of a refused request.
type answerWriter struct {
	http.ResponseWriter

	watch *Watch
	// refuse writes the refusal with answer to the writer below.
	refuse func(answer AnswerFunc, refusal error)
	// started is true when the handler started its own answer, and replaced when
	// the refusal took its place.
	started  bool
	replaced bool
}

// staleHeaders are the headers of the answer of the handler that do not fit the
// refusal. Set-Cookie is one of them: a refused caller gets no new cookie.
func staleHeaders() []string {
	return []string{
		"Content-Length", "Content-Encoding", "Content-Type", "Content-Disposition",
		"Etag", "Last-Modified", "Location", "Retry-After", "Set-Cookie",
	}
}

// WriteHeader implements http.ResponseWriter.
func (a *answerWriter) WriteHeader(status int) {
	if a.replace() {
		return
	}

	// An informational answer is not the answer of the request.
	if status >= http.StatusOK || status == http.StatusSwitchingProtocols {
		a.started = true
	}

	a.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the deadlines of the connection.
func (a *answerWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// FlushError sends the data written so far. It stops at this writer, not at the
// writer below, because a flush starts the answer.
func (a *answerWriter) FlushError() error {
	if !a.replace() {
		a.started = true
	}

	if err := http.NewResponseController(a.ResponseWriter).Flush(); err != nil {
		return fmt.Errorf("flush: %w", err)
	}

	return nil
}

// Write implements http.ResponseWriter. It drops the bytes of a replaced answer.
func (a *answerWriter) Write(p []byte) (int, error) {
	if a.replace() {
		return len(p), nil
	}

	a.started = true

	n, err := a.ResponseWriter.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the answer: %w", err)
	}

	return n, nil
}

// replace writes the refusal when there is one and no answer started. It reports
// whether the refusal is the answer.
func (a *answerWriter) replace() bool {
	if a.replaced || a.started {
		return a.replaced
	}

	answer, refusal := a.watch.refused()
	if refusal == nil {
		return false
	}

	a.replaced = true

	for _, name := range staleHeaders() {
		a.Header().Del(name)
	}

	a.refuse(answer, refusal.Cause())

	return true
}
