package errcode

// argRetryAfterSeconds is the argument with the time until the same request can
// succeed.
const argRetryAfterSeconds = "retryAfterSeconds"

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// RegistryBadArchive means that the provider archive fails the unpack check.
	RegistryBadArchive = "registry.bad-archive"
	// RegistryArchiveCorrupt means that a stored plugin archive fails its checksum.
	RegistryArchiveCorrupt = "registry.archive-corrupt"
	// RegistryArchiveSetRefused means that the release check refused the set of archives of the release.
	RegistryArchiveSetRefused = "registry.archive-set-refused"
	// RegistryInvalid means that the registry request is not valid.
	RegistryInvalid = "registry.invalid"
	// RegistryKeyExists means that the signing key exists.
	RegistryKeyExists = "registry.key-exists"
	// RegistryKeyInvalid means that the signing key is not valid.
	RegistryKeyInvalid = "registry.key-invalid"
	// RegistryKeyLimit means that the namespace has the largest number of signing keys.
	RegistryKeyLimit = "registry.key-limit"
	// RegistryModuleArchiveRefused means that the check of the module archive refused the archive.
	RegistryModuleArchiveRefused = "registry.module-archive-refused"
	// RegistryNoKeys means that the namespace has no signing key to check the release.
	RegistryNoKeys = "registry.no-keys"
	// RegistryNotFound means that the registry object does not exist.
	RegistryNotFound = "registry.not-found"
	// RegistryNotStaged means that the release has no staged upload.
	RegistryNotStaged = "registry.not-staged"
	// RegistryPublishBusy means that the registry cannot store the files of the release now. The staged files stay.
	RegistryPublishBusy = "registry.publish-busy"
	// RegistrySignatureInvalid means that the signature of the release, or of a signed file URL, is not valid.
	RegistrySignatureInvalid = "registry.signature-invalid"
	// RegistrySignatureUntrustedKey means that a key that the namespace does not trust signed the release.
	RegistrySignatureUntrustedKey = "registry.signature-untrusted-key"
	// RegistrySpoolsBusy means that all plugin download spools of the server are in use.
	RegistrySpoolsBusy = "registry.spools-busy"
	// RegistryTooLarge means that the upload is over the size limit.
	RegistryTooLarge = "registry.too-large"
	// RegistryVersionRevoked means the requested version is blocked.
	RegistryVersionRevoked = "registry.version-revoked"
	// RegistryVersionExists means that the version of the release exists.
	RegistryVersionExists = "registry.version-exists"
	// RegistryYankUnsupported means that the kind of the release has no yank.
	RegistryYankUnsupported = "registry.yank-unsupported"
)

// registrySpecs are the codes of the private registry.
func registrySpecs() []Spec {
	return []Spec{
		{Code: RegistryBadArchive, Meaning: "the provider archive fails the unpack check", Args: nil},
		{Code: RegistryArchiveCorrupt, Meaning: "a stored plugin archive fails its checksum", Args: nil},
		{
			Code:    RegistryArchiveSetRefused,
			Meaning: "the release check refused the set of archives of the release",
			Args:    nil,
		},
		{Code: RegistryInvalid, Meaning: "the registry request is not valid", Args: nil},
		{Code: RegistryKeyExists, Meaning: "the signing key exists", Args: nil},
		{Code: RegistryKeyInvalid, Meaning: "the signing key is not valid", Args: nil},
		{Code: RegistryKeyLimit, Meaning: "the namespace has the largest number of signing keys", Args: nil},
		{Code: RegistryModuleArchiveRefused, Meaning: "the check of the module archive refused the archive", Args: nil},
		{Code: RegistryNoKeys, Meaning: "the namespace has no signing key to check the release", Args: nil},
		{Code: RegistryNotFound, Meaning: "the registry object does not exist", Args: nil},
		{Code: RegistryNotStaged, Meaning: "the release has no staged upload", Args: nil},
		{
			Code:    RegistryPublishBusy,
			Meaning: "the registry cannot store the files of the release now",
			Args:    []Arg{{Name: argRetryAfterSeconds, Kind: KindQuantity}},
		},
		{
			Code:    RegistrySignatureInvalid,
			Meaning: "the signature of the release, or of a signed file URL, is not valid",
			Args:    nil,
		},
		{
			Code:    RegistrySignatureUntrustedKey,
			Meaning: "a key that the namespace does not trust signed the release",
			Args:    nil,
		},
		{
			Code:    RegistrySpoolsBusy,
			Meaning: "all plugin download spools of the server are in use",
			Args:    []Arg{{Name: argRetryAfterSeconds, Kind: KindQuantity}},
		},
		{Code: RegistryTooLarge, Meaning: "the upload is over the size limit", Args: nil},
		{Code: RegistryVersionRevoked, Meaning: "the version is revoked", Args: nil},
		{Code: RegistryVersionExists, Meaning: "the version of the release exists", Args: nil},
		{Code: RegistryYankUnsupported, Meaning: "a provider or a module version has no yank", Args: nil},
	}
}
