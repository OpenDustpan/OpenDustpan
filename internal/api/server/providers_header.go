package server

import (
	"fmt"
	"net/netip"

	"opendustpan.org/opendustpan/internal/headerauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// providerHeader holds the settings of a provider in the header mode, with the
// values that the preset gives. KeyAllowedRanges are the effective private-network
// ranges that a connection to the key URL may reach. They come from the
// configuration of the server, so a request cannot set them. Algorithms are the
// signature algorithms that the server accepts for the preset. No request sets them.
type providerHeader struct {
	Preset           string   `json:"preset"`
	Name             string   `json:"name"`
	Issuer           string   `json:"issuer"`
	Audience         string   `json:"audience"`
	KeyURL           string   `json:"keyURL"`
	SignerARN        string   `json:"signerArn"`
	ClientID         string   `json:"clientID"`
	TrustedProxies   []string `json:"trustedProxies"`
	KeyAllowedRanges []string `json:"allowedRanges"`
	Algorithms       []string `json:"algorithms"`
}

// providerHeaderChange holds the header settings in a request. A create takes
// the values of the preset for the missing fields. A change keeps the value of
// a missing field. The strict decode refuses each other field, for example a
// mode that reads a header with no signature.
type providerHeaderChange struct {
	Preset         *string   `json:"preset"`
	Name           *string   `json:"name"`
	Issuer         *string   `json:"issuer"`
	Audience       *string   `json:"audience"`
	KeyURL         *string   `json:"keyURL"`
	SignerARN      *string   `json:"signerArn"`
	ClientID       *string   `json:"clientID"`
	TrustedProxies *[]string `json:"trustedProxies"`
}

// orEmpty returns c, or a change with no field for nil.
func (c *providerHeaderChange) orEmpty() providerHeaderChange {
	if c == nil {
		return providerHeaderChange{
			Preset: nil, Name: nil, Issuer: nil, Audience: nil, KeyURL: nil, SignerARN: nil, ClientID: nil,
			TrustedProxies: nil,
		}
	}

	return *c
}

// empty reports whether c changes nothing.
func (c *providerHeaderChange) empty() bool {
	return c.orEmpty() == providerHeaderChange{
		Preset: nil, Name: nil, Issuer: nil, Audience: nil, KeyURL: nil, SignerARN: nil, ClientID: nil,
		TrustedProxies: nil,
	}
}

// proxies returns the trusted proxies of c, or nil when c has none. An entry is
// an IP address or a CIDR range. The error names the place of the entry, and
// not its text.
func (c *providerHeaderChange) proxies() (*[]netip.Prefix, error) {
	// A request with no list changes no list.
	var changed *[]netip.Prefix

	list := c.orEmpty().TrustedProxies
	if list == nil {
		return changed, nil
	}

	out := make([]netip.Prefix, 0, len(*list))

	for i, text := range *list {
		p, ok := parseProxy(text)
		if !ok {
			return nil, fmt.Errorf("%w: entry %d of trustedProxies is not an IP address or a CIDR range",
				session.ErrInvalidProvider, i+1)
		}

		out = append(out, p)
	}

	changed = &out

	return changed, nil
}

// parseProxy returns the range of text: a CIDR range, or an IP address with no
// zone, which is a range of one address.
func parseProxy(text string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(text); err == nil {
		return p, true
	}

	addr, err := netip.ParseAddr(text)
	if err != nil || addr.Zone() != "" {
		return netip.Prefix{}, false
	}

	return netip.PrefixFrom(addr, addr.BitLen()), true
}

// headerOf returns the wire form of the header settings of p, or nil when p is
// not in the header mode. allowedRanges are the effective ranges of the key
// URL of the server.
func headerOf(p *session.ProviderConfig, allowedRanges []string) *providerHeader {
	if p.Mode != session.ModeHeader {
		return nil
	}

	proxies := make([]string, 0, len(p.HeaderTrustedProxies))
	for _, r := range p.HeaderTrustedProxies {
		proxies = append(proxies, r.String())
	}

	return &providerHeader{
		Preset: p.HeaderPreset, Name: p.HeaderName, Issuer: p.HeaderIssuer, Audience: p.HeaderAudience,
		KeyURL: p.HeaderKeyURL, SignerARN: p.HeaderSignerARN, ClientID: p.HeaderClientID, TrustedProxies: proxies,
		KeyAllowedRanges: nonNilRanges(allowedRanges),
		Algorithms:       headerauth.Algorithms(headerauth.Preset(p.HeaderPreset)),
	}
}
