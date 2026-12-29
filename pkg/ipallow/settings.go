package ipallow

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/setting"
)

// Keys of the installation settings of the IP allowlist. The settings
// resource shows the effective value and the source of each one.
const (
	// SettingEnabled turns the installation list on or off.
	SettingEnabled = "ipAllowlist.enabled"
	// SettingInstallation is the installation list: CIDRs or addresses joined
	// with ",". Empty means that no one set a list.
	SettingInstallation = "ipAllowlist.installation"
	// SettingNamespace is the list of one namespace: CIDRs or addresses
	// joined with ",". A namespace with no value has no list.
	SettingNamespace = "ipAllowlist.namespace"
)

// MaxListBytes is the largest encoded IP list that the service
// stores. The longest list that the grammar admits is 64 IPv6 CIDRs of 43
// bytes and the 63 commas between them, which is 2815 bytes, so 4096 leaves
// room for a wider format.
const MaxListBytes = 4096

// SettingDeclarations returns the declarations of the installation settings of
// the IP allowlist. The database layer holds each one.
func SettingDeclarations() []setting.Declaration {
	return []setting.Declaration{
		{
			Key: SettingEnabled, Level: setting.LevelInstallation, Kind: setting.KindBool, Default: "false",
			Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive, Check: nil,
			// Turning the feature off lets each address in.
			ReducesSecurity: func(old, next string) bool { return old == "true" && next != "true" },
			Doc:             "Check the installation list on each console sign-in and each request with a credential.",
			Limit:           0,
		},
		{
			Key: SettingInstallation, Level: setting.LevelInstallation, Kind: setting.KindString, Default: "",
			Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive,
			Check: checkList,
			// Clearing the list lets each address in, and a list that admits
			// an address that the old list did not admit widens the access.
			ReducesSecurity: listReducesSecurity,
			Doc: fmt.Sprintf("The installation list: at most %d CIDRs or addresses, joined with a comma.",
				MaxEntries),
			Limit: MaxListBytes,
		},
	}
}

// NamespaceSettingDeclarations returns the declaration of the namespace list.
// The database layer holds it in the settings of each namespace.
func NamespaceSettingDeclarations() []setting.Declaration {
	return []setting.Declaration{
		{
			Key: SettingNamespace, Level: setting.LevelNamespace, Kind: setting.KindString, Default: "",
			Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive,
			Check: checkNamespaceList,
			// The first list of a namespace narrows the access. A clear, or a
			// list that admits an address that the old list did not admit,
			// widens it.
			ReducesSecurity: namespaceListReducesSecurity,
			Doc: fmt.Sprintf("The list of the namespace: at most %d CIDRs or addresses, joined with a comma. "+
				"Delete the value to remove the list. While the list is active, the server does not "+
				"redact its plans and job logs at the end of their retention period.", MaxEntries),
			Limit: MaxListBytes,
		},
	}
}

// namespaceListReducesSecurity reports whether the change of the list of a
// namespace from old to next lets in an address that the old list refused. A
// namespace with no list lets each address in, so its first list never
// widens the access.
func namespaceListReducesSecurity(old, next string) bool {
	if old == "" {
		return false
	}

	return listReducesSecurity(old, next)
}

// checkNamespaceList accepts a list that ParseList accepts. It refuses an
// empty value: the namespace scope holds no empty list, and the delete of the
// value removes the list.
func checkNamespaceList(value string) error {
	if value == "" {
		return fmt.Errorf("%w: no addresses, delete the value to remove the list", ErrInvalidList)
	}

	_, err := DecodeList(value)

	return err
}

// listReducesSecurity reports whether the change of the installation list
// from old to next lets in an address that the old list refused: a clear of a
// list, or a next list with an entry that no entry of the old list covers.
// Fail closed: a value that does not decode counts as a reduction.
func listReducesSecurity(old, next string) bool {
	if old != "" && next == "" {
		return true
	}

	oldList, err := DecodeList(old)
	if err != nil {
		return true
	}

	nextList, err := DecodeList(next)
	if err != nil {
		return true
	}

	return !oldList.Covers(nextList)
}

// checkList accepts an empty value and a list that ParseList accepts. The
// reason names the entry that fails.
func checkList(value string) error {
	_, err := DecodeList(value)

	return err
}
