// Package requestfacts reads the facts of an HTTP request that an audit entry
// records: the source address, the user agent, the channel and the request ID.
//
// Every HTTP adapter reads these facts here and nowhere else. The user agent
// in a Facts value is already escaped, and the only way to get a Facts value
// is Read. Its fields are not exported, so an adapter cannot set the user
// agent with its own text, cannot skip the escape and cannot escape it two
// times.
package requestfacts

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
)

// Facts holds the request facts of one audit entry.
type Facts struct {
	sourceIP  string
	userAgent string
	channel   audit.Channel
	requestID string
}

// Read returns the facts of r. The caller gives the channel, because each
// adapter has its own rule for it. A nil request gives an empty address, an
// empty user agent, an empty request ID and the given channel.
func Read(r *http.Request, channel audit.Channel) Facts {
	var f Facts

	f.channel = channel

	if r == nil {
		return f
	}

	f.sourceIP = clientip.String(r)
	f.userAgent = escapeUserAgent(apidesc.Header(r, "User-Agent"))
	f.requestID = requestid.FromContext(r.Context())

	return f
}

// SourceIP returns the client address of the request, as text.
func (f Facts) SourceIP() string { return f.sourceIP }

// UserAgent returns the escaped user agent text of the request.
func (f Facts) UserAgent() string { return f.userAgent }

// Channel returns the channel that the caller gave to Read.
func (f Facts) Channel() audit.Channel { return f.channel }

// RequestID returns the ID of the request.
func (f Facts) RequestID() string { return f.requestID }
