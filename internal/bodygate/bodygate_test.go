package bodygate_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/bodygate"
)

// TestDefaultCapacity proves zero means the 128 MiB default, of which one caller
// gets one half.
func TestDefaultCapacity(t *testing.T) {
	t.Parallel()

	for _, n := range []int64{0, -1} {
		g := bodygate.New(n)
		if g.Max() != 128<<20 || g.OwnerMax() != 64<<20 {
			t.Errorf("New(%d) has %d bytes, and %d for one caller, want 128 MiB and 64 MiB", n, g.Max(), g.OwnerMax())
		}
	}

	var none *bodygate.Gate
	if none.Max() != 0 {
		t.Errorf("Max() of no gate = %d, want 0", none.Max())
	}
}

// TestReservation proves a body reserves its declared length, scaled for
// gzip and capped by the limit, and the whole limit when the length is
// unknown.
func TestReservation(t *testing.T) {
	t.Parallel()

	const limit = 32 << 20

	tests := []struct {
		name     string
		length   int64
		encoding string
		limit    int64
		want     int64
	}{
		{name: "no length returns limit", length: 0, encoding: "", limit: limit, want: limit},
		{name: "unknown length returns limit", length: -1, encoding: "", limit: limit, want: limit},
		{name: "1 MiB with limit 32 MiB", length: 1 << 20, encoding: "", limit: limit, want: 1 << 20},
		{name: "40 MiB with limit 32 MiB caps at limit", length: 40 << 20, encoding: "", limit: limit, want: limit},
		{name: "gzip with 1 MiB reserves 8 MiB", length: 1 << 20, encoding: "gzip", limit: limit, want: 8 << 20},
		{name: "gzip with 8 MiB caps at limit", length: 8 << 20, encoding: "gzip", limit: limit, want: limit},
		{name: "gzip length near MaxInt64 caps at limit", length: 1 << 62, encoding: "gzip", limit: limit, want: limit},
		{name: "gzip length MaxInt64 caps at limit", length: 1<<63 - 1, encoding: "gzip", limit: limit, want: limit},
		{name: "gzip header in upper case", length: 1024, encoding: "GZIP", limit: 1 << 20, want: 1024 * 8},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(""))
			r.ContentLength = tc.length

			if tc.encoding != "" {
				r.Header.Set("Content-Encoding", tc.encoding)
			}

			if got := bodygate.Reservation(r, tc.limit); got != tc.want {
				t.Fatalf("Reservation = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestStreamReservation proves a streaming body reserves its declared length
// capped at StreamCost, and StreamCost when the length is unknown or empty.
func TestStreamReservation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		length int64
		want   int64
	}{
		{name: "length 1 KiB returns 1 KiB", length: 1 << 10, want: 1 << 10},
		{name: "length 100 MiB returns StreamCost", length: 100 << 20, want: bodygate.StreamCost},
		{name: "unknown length returns StreamCost", length: -1, want: bodygate.StreamCost},
		{name: "length 0 returns StreamCost", length: 0, want: bodygate.StreamCost},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(""))
			r.ContentLength = tc.length

			if got := bodygate.StreamReservation(r); got != tc.want {
				t.Fatalf("StreamReservation = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestSetRetryAfter proves the helper sets the Retry-After header and nothing
// else: the adapter writes the status and the body.
func TestSetRetryAfter(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	bodygate.SetRetryAfter(rec)

	if got := rec.Header().Get("Retry-After"); got != bodygate.RetryAfterSeconds {
		t.Fatalf("Retry-After = %q, want %q", got, bodygate.RetryAfterSeconds)
	}

	if rec.Body.Len() != 0 {
		t.Fatalf("body holds %d bytes, want none", rec.Body.Len())
	}
}

// TestSetRetryAfterJitter proves the jitter helper answers only 1, 2 or 3,
// and answers each of them over many calls.
func TestSetRetryAfterJitter(t *testing.T) {
	t.Parallel()

	const calls = 300

	seen := make(map[string]bool, 3)

	for range calls {
		rec := httptest.NewRecorder()
		bodygate.SetRetryAfterJitter(rec)

		got := rec.Header().Get("Retry-After")

		switch got {
		case "1", "2", "3":
			seen[got] = true
		default:
			t.Fatalf("Retry-After = %q, want 1, 2 or 3", got)
		}

		if rec.Body.Len() != 0 {
			t.Fatalf("body holds %d bytes, want none", rec.Body.Len())
		}
	}

	if len(seen) != 3 {
		t.Fatalf("jitter answers %v over %d calls, want 1, 2 and 3", seen, calls)
	}
}
