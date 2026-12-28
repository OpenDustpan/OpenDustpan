package defaultlog_test

import (
	"bytes"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/defaultlog"
)

// peerBytes stands for the bytes of a peer in a line of a library.
const peerBytes = "fake-peer-bytes"

// TestWriterShowsNoTextOfTheLine gives each hostile line straight to the writer.
// The source comes from the stack, so a false source in the line has no effect.
func TestWriterShowsNoTextOfTheLine(t *testing.T) {
	t.Parallel()

	for name, line := range map[string]string{
		"false source":    "evil.go:1: " + peerBytes,
		"quoted text":     `transport.go:2668: Unsolicited response starting with "` + peerBytes + `"`,
		"text not quoted": "frame.go:1808: http2: invalid header: " + peerBytes,
		"text only":       peerBytes,
		"two lines":       "x.go:1: a\n" + peerBytes + " level=ERROR",
		"empty line":      "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			w := defaultlog.NewWriter(slog.New(slog.NewTextHandler(&out, nil)), time.Now)
			want := nextLine(t)

			if n, err := w.Write([]byte(line)); n != len(line) || err != nil {
				t.Fatalf("Write = %d, %v; want %d and no error", n, err, len(line))
			}

			checkRecord(t, out.String(), want)
		})
	}
}

// TestWriterNamesTheCaller checks the ways in which a library writes a line. Each
// one names the line that calls the logger.
func TestWriterNamesTheCaller(t *testing.T) {
	t.Parallel()

	for name, write := range map[string]func(t *testing.T, l *log.Logger) string{
		"Print": func(t *testing.T, l *log.Logger) string {
			t.Helper()

			want := nextLine(t)

			l.Print("evil.go:1: " + peerBytes)

			return want
		},
		"Output": func(t *testing.T, l *log.Logger) string {
			t.Helper()

			want := nextLine(t)

			if err := l.Output(1, peerBytes); err != nil {
				t.Fatal(err)
			}

			return want
		},
		"another logger with the same writer": func(t *testing.T, l *log.Logger) string {
			t.Helper()

			other := log.New(l.Writer(), "prefix: ", log.LstdFlags|log.Llongfile)
			want := nextLine(t)

			other.Printf("%s", peerBytes)

			return want
		},
		"slog": func(t *testing.T, l *log.Logger) string {
			t.Helper()

			structured := slog.New(slog.NewTextHandler(l.Writer(), nil))
			want := nextLine(t)

			structured.Info(peerBytes)

			return want
		},
		"goroutine of a library": func(t *testing.T, l *log.Logger) string {
			t.Helper()

			done := make(chan string)

			go func() {
				want := nextLine(t)

				l.Println(peerBytes)

				done <- want
			}()

			return <-done
		},
		"small function that the compiler can inline": func(t *testing.T, l *log.Logger) string {
			t.Helper()

			return inlined(t, l)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			l := log.New(defaultlog.NewWriter(slog.New(slog.NewTextHandler(&out, nil)), time.Now), "", 0)
			want := write(t, l)
			checkRecord(t, out.String(), want)
		})
	}
}

// TestWriterTellsTheCausesOfAServerApart causes two lines of net/http that go
// through the same log helper, and checks that their records name different lines.
//
// Guard under test: isLogHelper.
func TestWriterTellsTheCausesOfAServerApart(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)

		if r.URL.Path == "/panic" {
			panic(peerBytes)
		}

		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ErrorLog = log.New(defaultlog.NewWriter(slog.New(slog.NewTextHandler(&out, nil)), time.Now), "", 0)
	srv.Start()

	for _, path := range []string{"/twice", "/panic"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		// The panic ends the connection, so an error is a correct result.
		resp, err := srv.Client().Do(req)
		if err != nil {
			continue
		}

		if err = resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}

	// Close waits for the handlers, so the log is complete.
	srv.Close()

	// The client sends a request again when a connection that it used before ends,
	// so a cause can have two records.
	lines := map[string]bool{}
	for _, m := range regexp.MustCompile(`library_line=(server\.go:\d+) `).FindAllStringSubmatch(out.String(), -1) {
		lines[m[1]] = true
	}

	if len(lines) != 2 || strings.Contains(out.String(), peerBytes) {
		t.Errorf("the records are %q, want two different lines of server.go and no text", out.String())
	}
}

// inlined writes with a function that has one call only.
func inlined(t *testing.T, l *log.Logger) string {
	t.Helper()

	want := nextLine(t)

	func() { l.Print(peerBytes) }()

	return want
}

// nextLine returns the source of the statement after the call and one empty line.
func nextLine(t *testing.T) string {
	t.Helper()

	_, file, line, ok := runtime.Caller(1)
	if !ok {
		t.Fatal("the stack has no caller")
	}

	return fmt.Sprintf("%s:%d", filepath.Base(file), line+2)
}

// checkRecord checks that got is one record with the message and the source, and
// that it holds no text of the peer.
func checkRecord(t *testing.T, got, source string) {
	t.Helper()

	if strings.Contains(got, peerBytes) || strings.Contains(got, "evil.go") || strings.Count(got, "\n") != 1 {
		t.Errorf("the log holds text of the line or not one record: %q", got)
	}

	if !strings.Contains(got, defaultlog.Message) || !strings.Contains(got, "library_line="+source+" ") {
		t.Errorf("the record %q does not hold the message and the source %s", got, source)
	}
}

// TestWriterLimitsTheRecords checks that a flood of lines does not fill the log,
// and that the next record tells how many lines got none.
func TestWriterLimitsTheRecords(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	w := defaultlog.NewWriter(slog.New(slog.NewTextHandler(&out, nil)), func() time.Time { return now })
	l := log.New(w, "", 0)

	for range 100 {
		l.Print("x")
	}

	if got := strings.Count(out.String(), "\n"); got != 10 {
		t.Fatalf("100 lines in one minute gave %d records, want 10", got)
	}

	now = now.Add(time.Minute)

	l.Print("x")

	if got := out.String(); strings.Count(got, "\n") != 11 || !strings.Contains(got, "dropped=90") ||
		!strings.Contains(got, "library_line=defaultlog_test.go:") {
		t.Fatalf("the record after the minute does not hold dropped=90 and its source: %q", got)
	}
}
