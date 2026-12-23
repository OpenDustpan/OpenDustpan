package server

// The part of the installation settings that no setting holds: the address that
// the server uses for its limits, and the limits of the passkey sign-in. The
// values are fixed or come from the static configuration, so no PATCH changes
// them, and the answer to a PATCH does not hold them.

import (
	"net/netip"
	"time"
)

// SignInProtection is what the server knows about its limits for callers who
// have not signed in.
type SignInProtection struct {
	// LastUntrustedForwarder returns the peer and the time of the last request
	// with a forwarding header from a peer that is not a trusted proxy, and
	// false when there was none. Nil means none.
	LastUntrustedForwarder func() (netip.Addr, time.Time, bool)
	// TrustedProxyHeader is the forwarding header that the server reads.
	TrustedProxyHeader string
	// TrustedProxies are the proxies whose header the server reads.
	TrustedProxies []netip.Prefix
	// Passkey holds the limits of the passkey sign-in. Nil means that the
	// server has no passkey sign-in.
	Passkey *PasskeyLimits
}

// PasskeyLimits are the limits of the passkey sign-in.
type PasskeyLimits struct {
	StartRefill       time.Duration
	StartDelay        time.Duration
	FailureWindow     time.Duration
	CheckWait         time.Duration
	Starts            int
	Failures          int
	CommonPlaces      int
	BreakGlassPlaces  int
	LookupsPerAddress int
	Lookups           int
	WaitingPerAddress int
	Waiting           int
	BreakGlassReload  time.Duration
	UsedChallenges    int
}

// clientAddressBody is how the server finds the address of a client.
// UntrustedForwarder is null when no such request came since the start of the
// process that answers.
type clientAddressBody struct {
	UntrustedForwarder *untrustedForwarderBody `json:"untrustedForwarder"`
	TrustedProxyHeader string                  `json:"trustedProxyHeader"`
	TrustedProxies     []string                `json:"trustedProxies"`
}

// untrustedForwarderBody is the last request with a forwarding header from a
// peer that is not a trusted proxy. The server may then see all callers of that
// peer as one address. Each caller can send such a header.
type untrustedForwarderBody struct {
	LastSeenAt time.Time `json:"lastSeenAt"`
	Peer       string    `json:"peer"`
}

// passkeyLimitsBody are the limits of the passkey sign-in, which are for one
// address unless the name says another thing.
type passkeyLimitsBody struct {
	Starts               int   `json:"starts"`
	StartRefillSeconds   int64 `json:"startRefillSeconds"`
	StartDelaySeconds    int64 `json:"startDelaySeconds"`
	Failures             int   `json:"failures"`
	FailureWindowSeconds int64 `json:"failureWindowSeconds"`
	LookupsAtOnce        int   `json:"lookupsAtOnce"`
	AllLookupsAtOnce     int   `json:"lookupsAtOnceOfServer"`
	Waiting              int   `json:"waitingFinishes"`
	AllWaiting           int   `json:"waitingFinishesOfServer"`
	BreakGlassReload     int64 `json:"breakGlassReloadSeconds"`
	ChecksAtOnce         int   `json:"checksAtOnceOfServer"`
	BreakGlassChecks     int   `json:"breakGlassChecksAtOnceOfServer"`
	CheckWaitSeconds     int64 `json:"checkWaitSeconds"`
	UsedChallenges       int   `json:"usedChallengesOfServer"`
}

// installationSettingsBody is the read of the settings of the installation.
// Both added members are null when the server does not know them.
type installationSettingsBody struct {
	Revision      int64              `json:"revision"`
	Settings      []settingBody      `json:"settings"`
	ClientAddress *clientAddressBody `json:"clientAddress"`
	PasskeySignIn *passkeyLimitsBody `json:"passkeySignInLimits"`
}

// SetSignInProtection sets what GET /api/dustpan/v1/settings shows about the
// limits for callers who have not signed in. The server sets it once, before the
// handler serves a request.
func (h *Handler) SetSignInProtection(p *SignInProtection) {
	h.protection = p
}

// installationSettings adds the limits of the server to body.
func (h *Handler) installationSettings(body settingsBody) installationSettingsBody {
	out := installationSettingsBody{
		Revision: body.Revision, Settings: body.Settings, ClientAddress: nil, PasskeySignIn: nil,
	}

	p := h.protection
	if p == nil {
		return out
	}

	out.ClientAddress = &clientAddressBody{
		UntrustedForwarder: nil, TrustedProxyHeader: p.TrustedProxyHeader,
		TrustedProxies: make([]string, 0, len(p.TrustedProxies)),
	}
	for _, proxy := range p.TrustedProxies {
		out.ClientAddress.TrustedProxies = append(out.ClientAddress.TrustedProxies, proxy.String())
	}

	if p.LastUntrustedForwarder != nil {
		if peer, at, ok := p.LastUntrustedForwarder(); ok {
			out.ClientAddress.UntrustedForwarder = &untrustedForwarderBody{LastSeenAt: at.UTC(), Peer: peer.String()}
		}
	}

	if l := p.Passkey; l != nil {
		out.PasskeySignIn = &passkeyLimitsBody{
			Starts:               l.Starts,
			StartRefillSeconds:   seconds(l.StartRefill),
			StartDelaySeconds:    seconds(l.StartDelay),
			Failures:             l.Failures,
			FailureWindowSeconds: seconds(l.FailureWindow),
			LookupsAtOnce:        l.LookupsPerAddress,
			AllLookupsAtOnce:     l.Lookups,
			Waiting:              l.WaitingPerAddress,
			AllWaiting:           l.Waiting,
			BreakGlassReload:     seconds(l.BreakGlassReload),
			ChecksAtOnce:         l.CommonPlaces,
			BreakGlassChecks:     l.BreakGlassPlaces,
			CheckWaitSeconds:     seconds(l.CheckWait),
			UsedChallenges:       l.UsedChallenges,
		}
	}

	return out
}
