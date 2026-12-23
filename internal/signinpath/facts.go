package signinpath

import (
	"slices"
	"strings"
)

// providerSeparator separates the provider IDs of Facts.ConfiguredProviders.
// No subject of a principal can hold it.
const providerSeparator = "\n"

// Facts are the values of the configuration of the server that decide who can
// sign in, and that the database does not hold: the IDs of the identity
// providers of the configuration, and the value of localuser.SettingEnabled in
// the static layer. A store needs them to count the site administrators that can
// sign in.
//
// The zero value is a configuration with no provider and no static value. A
// store with the zero value never counts a person of a provider that it does not
// know.
type Facts struct {
	providers string
	static    string
}

// NewFacts returns the facts of a configuration: the IDs of its OIDC and LDAP
// providers, and the static value of localuser.SettingEnabled, or nil when the
// static layer does not set it.
func NewFacts(providers []string, static *string) Facts {
	f := Facts{providers: "", static: ""}

	if len(providers) > 0 {
		f.providers = providerSeparator +
			strings.Join(slices.Sorted(slices.Values(providers)), providerSeparator) + providerSeparator
	}

	if static != nil {
		f.static = *static
	}

	return f
}

// ConfiguredProviders returns the IDs of the providers of the configuration as
// one text for a SQL query: each ID has a line feed before it and after it. It
// is empty for a configuration with no provider.
func (f Facts) ConfiguredProviders() string { return f.providers }

// StaticPasswordSignIn returns the static value of localuser.SettingEnabled, or
// "" when the static layer does not set it.
func (f Facts) StaticPasswordSignIn() string { return f.static }
