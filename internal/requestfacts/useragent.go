package requestfacts

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
)

// escapedUserAgentPrefix starts each user agent that escapeUserAgent
// escaped. A user agent that starts with it is escaped too, so a stored text
// that starts with it always comes from one escaped value.
const escapedUserAgentPrefix = "escaped-user-agent:"

// escapeUserAgent makes the user agent text of an entry from the value of a
// User-Agent header. It never refuses a value, because the server must still
// record the action of a request whatever its header holds.
//
// Only Read calls it, once for each request. It is not exported, so no
// adapter can call it a second time on its result.
//
// A value that holds no hidden rune (ident.HasHidden), is valid UTF-8 and
// does not start with the escaped prefix is cut to audit.MaxUserAgentLen
// bytes on a rune boundary and returned. Any other value is returned as the
// escaped prefix and the strconv.QuoteToASCII form of the value, cut to
// audit.MaxUserAgentLen bytes. The result is ASCII, so no hidden rune stays
// in it and a clean value can never give the same text.
func escapeUserAgent(s string) string {
	if utf8.ValidString(s) && !ident.HasHidden(s) && !strings.HasPrefix(s, escapedUserAgentPrefix) {
		return cutUserAgent(s)
	}

	return cutUserAgent(escapedUserAgentPrefix + strconv.QuoteToASCII(s))
}

// cutUserAgent cuts s to at most audit.MaxUserAgentLen bytes on a UTF-8 rune
// boundary, so a multi-byte rune is never split. A shorter s is returned
// unchanged.
func cutUserAgent(s string) string {
	if len(s) <= audit.MaxUserAgentLen {
		return s
	}

	cut := audit.MaxUserAgentLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut]
}
