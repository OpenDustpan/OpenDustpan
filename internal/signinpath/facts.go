package signinpath

import (
	"slices"
	"strings"
)

// providerSeparator separates the provider IDs of Facts.ConfiguredProviders.
// No subject of a principal can hold it.
const providerSeparator = "\n"

// staticEmpty is the text of an empty static value. The empty value is the
// default of the setting: the password sign-in is on while the installation has
// no identity provider. It wins over a stored value, so it is not the same as no
// static value.
const staticEmpty = "default"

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

	switch {
	case static == nil:
	case *static == "":
		f.static = staticEmpty
	default:
		f.static = *static
	}

	return f
}

// ConfiguredProviders returns the IDs of the providers of the configuration as
// one text for a SQL query: each ID has a line feed before it and after it. It
// is empty for a configuration with no provider.
func (f Facts) ConfiguredProviders() string { return f.providers }

// StaticPasswordSignIn returns the static value of localuser.SettingEnabled, or
// "" when the static layer does not set it. An empty static value gives a text
// that is not "false".
func (f Facts) StaticPasswordSignIn() string { return f.static }
