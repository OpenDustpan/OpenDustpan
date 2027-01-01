package errcode

import (
	"maps"
	"slices"
)

// Codes of the sign-in providers.
const (
	// ProviderChanged means that the provider has another version than the change read.
	ProviderChanged = "provider.changed"
	// ProviderExists means that a stored provider has the ID.
	ProviderExists = "provider.exists"
	// ProviderInUse means that principals of the provider exist, so a delete is refused.
	ProviderInUse = "provider.in-use"
	// ProviderInvalid means that the body or a setting of a create or a change is not valid.
	ProviderInvalid = "provider.invalid"
	// ProviderIssuerChanged means that the ID belongs to another issuer or directory.
	ProviderIssuerChanged = "provider.issuer-changed"
	// ProviderNotFound means that no stored provider has the ID.
	ProviderNotFound = "provider.not-found"
	// ProviderStatic means that the provider comes from the configuration of the server, so the API cannot change it.
	ProviderStatic = "provider.static"
	// ProviderDirectoryFixed means that a change names another directory URL: only a rebind moves a provider.
	ProviderDirectoryFixed = "provider.directory-fixed"
	// ProviderDirectoryInUse means that another provider has the directory URL.
	ProviderDirectoryInUse = "provider.directory-in-use"
	// ProviderDirectoryURLInvalid means that the directory URL is not valid.
	ProviderDirectoryURLInvalid = "provider.directory-url-invalid"
	// ProviderHasPeople means that a provider would take existing accounts.
	ProviderHasPeople = "provider.has-people"
	// ProviderNotDirectory means that the ID does not identify an LDAP directory.
	ProviderNotDirectory = "provider.not-directory"
	// ProviderPasswordOtherDirectory means that the operator did not list the bind password reference of the
	// provider for the new directory URL.
	ProviderPasswordOtherDirectory = "provider.password-other-directory"
	// ProviderRebindInvalid means that the rebind body is incomplete or malformed.
	ProviderRebindInvalid = "provider.rebind-invalid"
	// ProviderSubjectFixed means that the recorded subject cannot change.
	ProviderSubjectFixed = "provider.subject-fixed"
)

// providerSpecs are the codes of the sign-in providers.
func providerSpecs() []Spec {
	return append(storedProviderSpecs(), []Spec{
		{
			Code:    ProviderDirectoryFixed,
			Meaning: "the change names another directory URL, and only a rebind moves a provider",
			Args:    nil,
		},
		{Code: ProviderDirectoryInUse, Meaning: "another sign-in provider has the directory URL", Args: nil},
		{Code: ProviderDirectoryURLInvalid, Meaning: "the directory URL is not valid", Args: nil},
		{
			Code:    ProviderHasPeople,
			Meaning: "the provider ID has accounts that signed in before but no binding",
			Args:    nil,
		},
		{Code: ProviderNotDirectory, Meaning: "the provider ID does not identify an LDAP directory", Args: nil},
		{
			Code:    ProviderPasswordOtherDirectory,
			Meaning: "the operator did not list the bind password reference of the provider for the new directory URL",
			Args:    nil,
		},
		{Code: ProviderRebindInvalid, Meaning: "the rebind body or subject attribute is not valid", Args: nil},
		{
			Code:    ProviderSubjectFixed,
			Meaning: "the provider has another recorded subject attribute, which never changes",
			Args:    nil,
		},
	}...)
}

// storedProviderSpecs are the codes of the changes of a stored provider. None has an
// argument.
func storedProviderSpecs() []Spec {
	meanings := map[string]string{
		ProviderChanged:       "the provider has another version than the change read, so read it again",
		ProviderExists:        "a stored provider has the ID",
		ProviderInUse:         "principals of the provider exist, so the server refuses the delete",
		ProviderInvalid:       "the body or a setting of the provider is not valid",
		ProviderIssuerChanged: "the ID belongs to another issuer or directory URL",
		ProviderNotFound:      "no stored provider has the ID",
		ProviderStatic:        "the provider comes from the configuration of the server, so the API cannot change it",
	}

	out := make([]Spec, 0, len(meanings))
	for _, code := range slices.Sorted(maps.Keys(meanings)) {
		out = append(out, Spec{Code: code, Meaning: meanings[code], Args: nil})
	}

	return out
}
