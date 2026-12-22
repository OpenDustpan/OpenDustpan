package defaultlog_test

import (
	"bytes"
	"io"
	"log"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/defaultlog"
)

// peerBytes stands for the bytes of a peer in a line of a library.
const peerBytes = "fake-peer-bytes"

// TestWriterShowsNoTextOfTheLine gives each hostile line straight to the writer.
func TestWriterShowsNoTextOfTheLine(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ line, source string }{
		"quoted text":       {`transport.go:2668: Unsolicited response starting with "` + peerBytes + `"`, "transport.go:2668"},
		"text not quoted":   {"frame.go:1808: http2: invalid header: " + peerBytes, "frame.go:1808"},
		"no source":         {peerBytes, "unknown"},
		"source later":      {peerBytes + "\ntransport.go:1: x", "unknown"},
		"path as source":    {"/" + peerBytes + "/x.go:1: x", "unknown"},
		"spaces in source":  {peerBytes + " x.go:1: x", "unknown"},
		"two lines":         {"x.go:1: a\n" + peerBytes + " level=ERROR", "x.go:1"},
		"long source":       {strings.Repeat("a", 65) + ".go:1: x", "unknown"},
		"empty line":        {"", "unknown"},
		"source, no number": {"x.go:" + peerBytes + ": x", "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			w := defaultlog.NewWriter(slog.New(slog.NewTextHandler(&out, nil)), time.Now)
			if n, err := io.WriteString(w, tc.line); n != len(tc.line) || err != nil {
				t.Fatalf("Write = %d, %v; want %d and no error", n, err, len(tc.line))
			}

			got := out.String()
			if strings.Contains(got, peerBytes) || strings.Count(got, "\n") != 1 {
				t.Errorf("the log holds text of the line or not one record: %q", got)
			}

			if !strings.Contains(got, defaultlog.Message) || !strings.Contains(got, "library_line="+tc.source+" ") {
				t.Errorf("the record %q does not hold the message and the source %s", got, tc.source)
			}
		})
	}
}

// TestWriterLimitsTheRecords checks that a flood of lines does not fill the log,
// and that the next record tells how many lines got none.
func TestWriterLimitsTheRecords(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	w := defaultlog.NewWriter(slog.New(slog.NewTextHandler(&out, nil)), func() time.Time { return now })
	l := log.New(w, "", log.Lshortfile)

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
