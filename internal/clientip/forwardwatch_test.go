package clientip_test

import (
	"net/http"
	"net/netip"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/clientip"
)

// TestUntrustedForwarder checks which requests have a forwarding header from a
// peer that the operator did not name.
func TestUntrustedForwarder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		remote string
		xff    []string
		fwd    []string
		want   bool
	}{
		{name: "no header", remote: "198.51.100.7:4000", xff: nil, fwd: nil, want: false},
		{name: "x-forwarded-for", remote: "198.51.100.7:4000", xff: []string{"203.0.113.9"}, fwd: nil, want: true},
		{name: "forwarded", remote: "198.51.100.7:4000", xff: nil, fwd: []string{"for=203.0.113.9"}, want: true},
		{name: "a value that is not valid", remote: "198.51.100.7:4000", xff: []string{"\x00"}, fwd: nil, want: true},
		{name: "trusted peer", remote: "10.1.2.3:4000", xff: []string{"203.0.113.9"}, fwd: nil, want: false},
		{name: "mapped trusted peer", remote: "[::ffff:10.1.2.3]:4000", xff: []string{"203.0.113.9"}, fwd: nil, want: false},
		{name: "no peer", remote: "", xff: []string{"203.0.113.9"}, fwd: nil, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := newRequest(t, tc.remote)
			setHeaders(req, tc.xff, tc.fwd)

			if got := mustResolver(t, "10.0.0.0/8").UntrustedForwarder(req); got != tc.want {
				t.Errorf("untrusted forwarder = %v, want %v", got, tc.want)
			}
		})
	}

	if mustResolver(t, "").UntrustedForwarder((*http.Request)(nil)) {
		t.Error("no request = an untrusted forwarder, want none")
	}
}

// TestForwardWatch checks that the watch keeps the last request and asks for one
// log line in an hour, for all peers together.
func TestForwardWatch(t *testing.T) {
	t.Parallel()

	var w clientip.ForwardWatch

	if _, _, ok := w.Last(); ok {
		t.Error("a new watch holds a request")
	}

	start := time.Date(2026, time.November, 6, 12, 0, 0, 0, time.UTC)
	a, b := netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("10.0.0.6")

	for _, step := range []struct {
		peer  netip.Addr
		after time.Duration
		log   bool
	}{
		{peer: a, after: 0, log: true},
		{peer: a, after: time.Minute, log: false},
		{peer: b, after: 59 * time.Minute, log: false},
		{peer: b, after: time.Hour, log: true},
		{peer: a, after: time.Hour + time.Minute, log: false},
	} {
		at := start.Add(step.after)
		if got := w.Note(step.peer, at); got != step.log {
			t.Errorf("log line after %v = %v, want %v", step.after, got, step.log)
		}

		if peer, seen, ok := w.Last(); !ok || peer != step.peer || !seen.Equal(at) {
			t.Errorf("last = %v, %v, %v, want %v at %v", peer, seen, ok, step.peer, at)
		}
	}
}

// TestTrustedIsACopy checks that a caller cannot change the trusted proxies.
func TestTrustedIsACopy(t *testing.T) {
	t.Parallel()

	r := mustResolver(t, "10.0.0.0/8")
	for i, got := 0, r.Trusted(); i < len(got); i++ {
		got[i] = netip.MustParsePrefix("0.0.0.0/0")
	}

	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	if got := r.Trusted(); !slices.Equal(got, want) {
		t.Errorf("trusted = %v, want %v", got, want)
	}

	if (*clientip.Resolver)(nil).Trusted() != nil {
		t.Error("no resolver = trusted proxies, want none")
	}
}
