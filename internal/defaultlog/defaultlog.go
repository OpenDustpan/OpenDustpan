// Package defaultlog keeps the bytes of a peer out of the default logger of the
// standard library. net/http writes to that logger, for example the bytes of an
// answer that it did not expect, and these bytes can hold a token of the
// request or a secret that the process does not know yet. No mask can remove
// such a secret, so this package does not read the text of a line. A record names
// the source line of the library, which comes from the call stack.
package defaultlog

import (
	"io"
	"log"
	"log/slog"
	"path"
	"runtime"
	"strconv"
	"strings"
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

// noSource is the source of a line that no other package wrote.
const noSource = "unknown"

// maxFrames is the number of frames of the stack that a search for the source
// reads. The packages that it skips need less than ten.
const maxFrames = 32

// Redirect sends each line of the default logger to logger, as one record with
// Message and the source line of the library. The binary calls it one time at
// its start, before it opens a connection.
func Redirect(logger *slog.Logger) {
	log.SetPrefix("")
	log.SetFlags(0)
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

// Write implements io.Writer for one line of the default logger. It reads the
// length of the line only, so no text of a peer can reach the record.
func (w *writer) Write(line []byte) (int, error) {
	if dropped, ok := w.admit(); ok {
		w.logger.Warn(Message, slog.String("library_line", source()), slog.Int("dropped", dropped))
	}

	return len(line), nil
}

// source returns the file name and the line number of the code that wrote to the
// logger, for example "transport.go:2668". A log.Logger calls Write in the
// goroutine of its caller, so the stack holds that code. It is the first frame
// outside the packages of the logger and outside the log helpers of a library.
func source() string {
	pcs := make([]uintptr, maxFrames)

	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	for {
		frame, more := frames.Next()

		switch packageOf(frame.Function) {
		case "", "log", "log/slog", ownPackage:
		default:
			if isLogHelper(frame.Function) {
				break
			}

			return path.Base(frame.File) + ":" + strconv.Itoa(frame.Line)
		}

		if !more {
			return noSource
		}
	}
}

// isLogHelper reports whether a function of a stack is a log helper of net/http,
// for example "net/http.(*Server).logf". All lines of a server go through it, so
// its caller tells more.
func isLogHelper(function string) bool {
	switch function[strings.LastIndexByte(function, '.')+1:] {
	case "logf", "vlogf", "condlogf":
		return true
	default:
		return false
	}
}

// ownPackage is the import path of this package.
const ownPackage = "opendustpan.org/opendustpan/internal/defaultlog"

// packageOf returns the import path in the name of a function of a stack, for
// example "log/slog" for "log/slog.(*Logger).Info".
func packageOf(function string) string {
	dir, name := path.Split(function)
	pkg, _, _ := strings.Cut(name, ".")

	return dir + pkg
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
