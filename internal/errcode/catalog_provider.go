package errcode

// Codes of the sign-in providers.
const (
	// ProviderDirectoryURLInvalid means that the directory URL is not valid.
	ProviderDirectoryURLInvalid = "provider.directory-url-invalid"
	// ProviderHasPeople means that a provider would take existing accounts.
	ProviderHasPeople = "provider.has-people"
	// ProviderNotDirectory means that the ID does not identify an LDAP directory.
	ProviderNotDirectory = "provider.not-directory"
	// ProviderRebindInvalid means that the rebind body is incomplete or malformed.
	ProviderRebindInvalid = "provider.rebind-invalid"
)

// providerSpecs are the codes of the sign-in providers.
func providerSpecs() []Spec {
	return []Spec{
		{Code: ProviderDirectoryURLInvalid, Meaning: "the directory URL is not valid", Args: nil},
		{
			Code:    ProviderHasPeople,
			Meaning: "the provider ID has accounts that signed in before but no binding",
			Args:    nil,
		},
		{Code: ProviderNotDirectory, Meaning: "the provider ID does not identify an LDAP directory", Args: nil},
		{Code: ProviderRebindInvalid, Meaning: "the request must give a directory URL and a reason", Args: nil},
	}
}
