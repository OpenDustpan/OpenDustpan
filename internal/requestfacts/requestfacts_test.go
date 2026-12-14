package requestfacts_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
)

func newRequest(t *testing.T, agent string) *http.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	r.Header.Set("User-Agent", agent)

	ctx := clientip.WithAddr(requestid.WithContext(r.Context(), "req-1"), netip.MustParseAddr("192.0.2.7"))

	return r.WithContext(ctx)
}

// TestReadEscapesTheUserAgentExactlyOnce checks that a value with a carriage
// return, a line feed and a control character is escaped one time: the text
// after the prefix is the quoted form of the raw value and no more.
func TestReadEscapesTheUserAgentExactlyOnce(t *testing.T) {
	t.Parallel()

	raw := "curl/8.0\r\nX-Forged: 1\x01end"

	got := requestfacts.Read(newRequest(t, raw), audit.ChannelAPI).UserAgent()

	if want := escapedPrefix + strconv.QuoteToASCII(raw); got != want {
		t.Fatalf("user agent = %q, want the single escape %q", got, want)
	}

	if strings.Contains(got, `\\r`) || strings.Contains(got, `\\n`) || strings.Contains(got, `\\x`) {
		t.Fatalf("user agent = %q holds a second escape", got)
	}

	back, err := strconv.Unquote(strings.TrimPrefix(got, escapedPrefix))
	if err != nil || back != raw {
		t.Fatalf("one unquote gives %q, %v; want the raw value %q", back, err, raw)
	}
}

// TestReadKeepsACleanUserAgent checks that a clean value stays as it is.
func TestReadKeepsACleanUserAgent(t *testing.T) {
	t.Parallel()

	if got := requestfacts.Read(newRequest(t, "curl/8.0"), audit.ChannelAPI).UserAgent(); got != "curl/8.0" {
		t.Fatalf("user agent = %q, want curl/8.0", got)
	}
}

// TestReadFacts checks the other facts of a request and the channel that the
// caller gives.
func TestReadFacts(t *testing.T) {
	t.Parallel()

	f := requestfacts.Read(newRequest(t, "curl/8.0"), audit.ChannelConsole)

	if f.SourceIP() != "192.0.2.7" || f.RequestID() != "req-1" || f.Channel() != audit.ChannelConsole {
		t.Fatalf(
			"facts = %q %q %q, want 192.0.2.7 req-1 %q",
			f.SourceIP(),
			f.RequestID(),
			f.Channel(),
			audit.ChannelConsole,
		)
	}
}

// TestReadWithoutARequest checks that a nil request gives empty facts and the
// channel of the caller.
func TestReadWithoutARequest(t *testing.T) {
	t.Parallel()

	f := requestfacts.Read(nil, audit.ChannelAPI)

	if f.SourceIP() != "" || f.UserAgent() != "" || f.RequestID() != "" || f.Channel() != audit.ChannelAPI {
		t.Fatalf("facts = %q %q %q %q, want empty facts with the API channel",
			f.SourceIP(), f.UserAgent(), f.RequestID(), f.Channel())
	}
}
