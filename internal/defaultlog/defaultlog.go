// Package defaultlog keeps the bytes of a peer out of the default logger of the
// standard library. net/http writes to that logger, for example the bytes of an
// answer that it did not expect, and these bytes can hold a token of the
// request or a secret that the process does not know yet. No mask can remove
// such a secret, so a record of this package names the source line of the
// library only.
package defaultlog

import (
	"io"
	"log"
	"log/slog"
	"regexp"
	"sync"
	"time"
)

// Message is the fixed message of each record.
const Message = "a library wrote a line to the default log, and this record leaves out its text"

// Limits of the records: a peer can cause a line with each connection, and must
// not fill the log.
const (
	perWindow = 10
	window    = time.Minute
)

// noSource is the source of a line that does not start with one.
const noSource = "unknown"

// sourceLine is the start of a line of the default logger with the flag
// log.Lshortfile: a file name of Go code and a line number.
var sourceLine = regexp.MustCompile(`^([A-Za-z0-9_.-]{1,64}\.go:\d{1,7}): `)

// Redirect sends each line of the default logger to logger, as one record with
// Message and the source line of the library. The binary calls it one time at
// its start, before it opens a connection.
func Redirect(logger *slog.Logger) {
	log.SetPrefix("")
	log.SetFlags(log.Lshortfile)
	log.SetOutput(NewWriter(logger, time.Now))
}

// NewWriter returns the writer of Redirect. now gives the time for the limit.
func NewWriter(logger *slog.Logger, now func() time.Time) io.Writer {
	return &writer{
		logger: logger, now: now, mu: sync.Mutex{}, start: time.Time{}, written: 0, dropped: 0,
	}
}

type writer struct {
	logger *slog.Logger
	now    func() time.Time

	mu sync.Mutex
	// start is the start of the window, written the number of records in it, and
	// dropped the number of lines with no record since the last record.
	start   time.Time
	written int
	dropped int
}

// Write implements io.Writer for one line of the default logger. It never
// writes a part of the text of the line.
func (w *writer) Write(line []byte) (int, error) {
	source := noSource
	if m := sourceLine.FindSubmatch(line); m != nil {
		source = string(m[1])
	}

	if dropped, ok := w.admit(); ok {
		w.logger.Warn(Message, slog.String("library_line", source), slog.Int("dropped", dropped))
	}

	return len(line), nil
}

// admit reports whether the limit lets a record through, and returns the number
// of lines that got no record before it.
func (w *writer) admit() (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if now := w.now(); w.start.IsZero() || now.Sub(w.start) >= window {
		w.start, w.written = now, 0
	}

	if w.written >= perWindow {
		w.dropped++

		return 0, false
	}

	dropped := w.dropped
	w.written, w.dropped = w.written+1, 0

	return dropped, true
}
