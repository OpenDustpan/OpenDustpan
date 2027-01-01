package signinpath

import (
	"slices"
	"strings"
)

// separator separates the IDs of JoinIDs. No subject and no ID of a principal can
// hold it.
const separator = "\n"

// JoinIDs returns ids as one text for a SQL query: each ID has a line feed before
// it and after it, so an ID never matches a part of another one. It is empty for
// no ID.
func JoinIDs(ids []string) string {
	if len(ids) == 0 {
		return ""
	}

	return separator + strings.Join(ids, separator) + separator
}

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
	f := Facts{providers: JoinIDs(slices.Sorted(slices.Values(providers))), static: ""}

	switch {
	case static == nil:
	case *static == "":
		f.static = staticEmpty
	default:
		f.static = *static
	}

	return f
}
