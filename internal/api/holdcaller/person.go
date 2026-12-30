// Package holdcaller checks the caller of HTTP operations on a change hold.
package holdcaller

import (
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Person checks the authenticated principal and rejects any declared agent
// channel. The normalized audit channel retains only API or console. A header
// may restrict a request, but cannot grant authority or supply trusted facts.
func Person(r *http.Request, p identity.Principal, by *audit.Entry) bool {
	if !changehold.ReleasePerson(p, by) || changehold.AgentChannel(audit.ChannelFrom(r.Context())) {
		return false
	}
	for _, line := range apidesc.HeaderValues(r, "Dustpan-Channel") {
		for channel := range strings.SplitSeq(line, ",") {
			if changehold.AgentChannel(audit.Channel(strings.ToLower(strings.TrimSpace(channel)))) {
				return false
			}
		}
	}

	return true
}
