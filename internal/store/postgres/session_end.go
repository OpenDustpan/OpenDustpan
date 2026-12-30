package postgres

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/backup"
)

// sessionEndKey is the key of the SQLSTATE that ended a session, in the custom
// data of its connection.
const sessionEndKey = "opendustpan.session-end"

// recordSessionEnd makes each connection of cfg keep the SQLSTATE of the error
// with which the server ended its session. The driver reports that error only
// to the call that reads it. A backup can drop it, and a later call then sees
// only a closed connection.
func recordSessionEnd(cfg *pgconn.Config) {
	next := cfg.OnPgError

	cfg.OnPgError = func(conn *pgconn.PgConn, pgErr *pgconn.PgError) bool {
		if endsSession(pgErr) {
			conn.CustomData()[sessionEndKey] = pgErr.Code
		}

		return next == nil || next(conn, pgErr)
	}
}

// endsSession reports whether the server ends the session with pgErr. A server
// that does not send the severity without translation sends it only as text.
func endsSession(pgErr *pgconn.PgError) bool {
	severity := pgErr.SeverityUnlocalized
	if severity == "" {
		severity = pgErr.Severity
	}

	return strings.EqualFold(severity, "FATAL") || strings.EqualFold(severity, "PANIC")
}

// lostInGap reports whether the session of conn ended because the database
// cannot be reached: the connection closed with no reason from the server, or
// the server stops or restarts. A server that ends one session on purpose, for
// example at the bound of an idle transaction, still answers, and a new attempt
// can meet the same end.
func lostInGap(conn *pgx.Conn) bool {
	if !conn.IsClosed() {
		return false
	}

	code, ended := conn.PgConn().CustomData()[sessionEndKey].(string)
	if !ended {
		return true
	}

	return code == adminShutdown || code == crashShutdown || code == cannotConnectNow
}

// lostSession returns err of the function of a long transaction whose session
// ended in a gap, as a failed connection. The functions of a backup and a
// restore return their own sentinel with no driver error, so the error alone
// does not show a gap.
func lostSession(err error) error {
	if storeerr.Is(err) {
		return err
	}

	return storeerr.New(storeerr.ConnectionFailed, err)
}

// errSinkStalled reports a backup target that stopped taking data.
var errSinkStalled = errors.New("the backup target took no data; check the target, then start a new backup")

// boundSink returns sink with a bound on each write and each close of a file.
// The database ends an idle transaction at the same bound, but the export does
// not see that end while it waits for the target, and the server sets no bound
// while it still sends rows. Without this bound, a target that stops with no
// error holds the export until the process ends.
func boundSink(sink backup.PortableSink, bound time.Duration) backup.PortableSink {
	return func(path string) (io.WriteCloser, error) {
		out, err := sink(path)
		if err != nil {
			return nil, err
		}

		return &boundWriter{out: out, bound: bound}, nil
	}
}

// boundWriter is one file of boundSink.
type boundWriter struct {
	out   io.WriteCloser
	bound time.Duration
}

// Write writes p to the file. It aborts the file at the bound.
func (w *boundWriter) Write(p []byte) (int, error) {
	timer, done := w.watch()
	defer timer.Stop() // Stop the timer even if the target panics.

	n, err := w.out.Write(p)

	return n, w.finish(timer, done, err)
}

// Close finishes the file. It aborts the file at the bound.
func (w *boundWriter) Close() error {
	timer, done := w.watch()
	defer timer.Stop() // Stop the timer even if the target panics.

	return w.finish(timer, done, w.out.Close())
}

// Abort ends the file with err, so that the target keeps nothing for it.
func (w *boundWriter) Abort(err error) {
	if out, ok := w.out.(interface{ Abort(err error) }); ok {
		out.Abort(err)

		return
	}

	// The caller already has the error that ends the file, so a second error
	// changes nothing.
	if closeErr := w.out.Close(); closeErr != nil {
		return
	}
}

// watch starts a timer for one call and signals when the abort finishes.
func (w *boundWriter) watch() (*time.Timer, <-chan struct{}) {
	done := make(chan struct{})
	timer := time.AfterFunc(w.bound, func() {
		w.Abort(errSinkStalled)
		close(done)
	})

	return timer, done
}

// finish returns the call's error unless the timer fired. The target may
// already be discarding the file, even if the call reports success. Wait
// for the abort before handing the file back to the caller.
func (w *boundWriter) finish(timer *time.Timer, done <-chan struct{}, err error) error {
	if timer.Stop() {
		return err
	}

	<-done

	return fmt.Errorf("%w (bound %s)", errSinkStalled, w.bound)
}
