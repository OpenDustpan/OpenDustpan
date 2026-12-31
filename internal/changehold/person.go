package changehold

import (
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// ReleasePerson checks a principal and the resolved channel of a release.
// ActsAsPerson also accepts an unknown kind. Release needs an explicit
// person, with neither a job mark nor an agent acting on the person's behalf.
func ReleasePerson(p identity.Principal, by *audit.Entry) bool {
	if by == nil || p.Kind != identity.KindPerson || p.ClaimsJob() {
		return false
	}
	if by.Origin != nil && (by.Origin.Run() != "" || by.Origin.Session() != "") {
		return false
	}
	if AgentChannel(by.Channel) {
		return false
	}

	return p.Credential == "" || p.Credential == identity.CredentialAccessToken ||
		p.Credential == identity.CredentialSession
}

// AgentChannel reports whether the request came through an agent.
func AgentChannel(c audit.Channel) bool {
	return c == audit.ChannelAgent || c == audit.ChannelMCP || c == audit.ChannelMCPProxy
}
