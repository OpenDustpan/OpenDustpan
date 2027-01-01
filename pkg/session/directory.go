package session

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/internal/ident"
)

// Errors of the providers in ModeLDAP.
var (
	// ErrDirectoryURLFixed reports a change of the directory URL of a stored
	// provider. Whoever controls the new directory can sign in as each person
	// of the provider, so only a rebind changes it.
	ErrDirectoryURLFixed = errors.New("a change cannot set another directory URL")
	// ErrDirectorySubjectFixed reports a change of the subject attribute of a
	// stored provider. Each person would get a new account.
	ErrDirectorySubjectFixed = errors.New("a change cannot set another subject attribute")
	// ErrDirectoryAddress reports a directory at an address that the egress
	// rules refuse, for example a private address outside the allowed ranges.
	// A method returns it together with ErrMethodUnavailable.
	ErrDirectoryAddress = errors.New("the egress rules refuse the address of the directory")
	// ErrDirectoryPlain reports a connection with no TLS to a directory that the
	// installation does not allow. A method returns it together with ErrMethodUnavailable.
	ErrDirectoryPlain = errors.New("a connection with no TLS to the directory is not allowed")
	// ErrDirectoryPassword reports a password reference that the operator did not
	// list for the directory URL of the provider. The password of one directory
	// never goes to another one.
	ErrDirectoryPassword = errors.New("the operator did not list the bind password reference for this directory URL")
	// ErrDirectoryInUse reports a directory URL that another stored provider
	// has. One person would get two accounts.
	ErrDirectoryInUse = errors.New("another sign-in provider has this directory URL")
)

// DirectoryInUse returns the refusal of the provider id whose directory URL the
// provider other has. It matches ErrDirectoryInUse and names both IDs.
func DirectoryInUse(id, other string) error {
	return fmt.Errorf("%w: sign-in provider %s has it, so sign-in provider %s cannot have it too",
		ErrDirectoryInUse, other, id)
}

// Limits of the settings of a provider in ModeLDAP.
const (
	maxDirectoryText   = 1024
	maxDirectoryCA     = 64 << 10
	maxDisabledValues  = 16
	maxDirectoryFields = 256
)

// directoryText is one text setting of a directory with its name in the API.
type directoryText struct {
	value    *string
	change   func(*directoryconf.Change) *string
	name     string
	limit    int
	required bool
}

// directoryTexts returns the text settings of s in the order of the audit entry.
func directoryTexts(s *directoryconf.Settings) []directoryText {
	return []directoryText{
		{&s.URL, func(c *directoryconf.Change) *string { return c.URL }, "url", maxDirectoryText, true},
		{&s.Subject, func(c *directoryconf.Change) *string { return c.Subject }, "subject", maxDirectoryFields, true},
		{&s.BindDN, func(c *directoryconf.Change) *string { return c.BindDN }, "bindDn", maxDirectoryText, true},
		{
			&s.PasswordRef, func(c *directoryconf.Change) *string { return c.PasswordRef },
			"bindPasswordRef", maxDirectoryText, true,
		},
		{&s.BaseDN, func(c *directoryconf.Change) *string { return c.BaseDN }, "baseDn", maxDirectoryText, true},
		{
			&s.UserFilter,
			func(c *directoryconf.Change) *string { return c.UserFilter },
			"userFilter",
			maxDirectoryText,
			true,
		},
		{
			&s.UserNameAttribute, func(c *directoryconf.Change) *string { return c.UserNameAttribute },
			"userNameAttribute", maxDirectoryFields, false,
		},
		{
			&s.EmailAttribute, func(c *directoryconf.Change) *string { return c.EmailAttribute },
			"emailAttribute", maxDirectoryFields, false,
		},
		{
			&s.NameAttribute, func(c *directoryconf.Change) *string { return c.NameAttribute },
			"nameAttribute", maxDirectoryFields, false,
		},
		{
			&s.DisabledAttribute, func(c *directoryconf.Change) *string { return c.DisabledAttribute },
			"disabledAttribute", maxDirectoryFields, false,
		},
		{&s.Groups, func(c *directoryconf.Change) *string { return c.Groups }, "groups", maxDirectoryFields, true},
		{
			&s.GroupBaseDN,
			func(c *directoryconf.Change) *string { return c.GroupBaseDN },
			"groupBaseDn",
			maxDirectoryText,
			false,
		},
		{
			&s.GroupFilter,
			func(c *directoryconf.Change) *string { return c.GroupFilter },
			"groupFilter",
			maxDirectoryText,
			false,
		},
		{
			&s.GroupMemberAttribute, func(c *directoryconf.Change) *string { return c.GroupMemberAttribute },
			"groupMemberAttribute", maxDirectoryFields, false,
		},
		{
			&s.GroupMemberOfAttribute, func(c *directoryconf.Change) *string { return c.GroupMemberOfAttribute },
			"groupMemberOfAttribute", maxDirectoryFields, false,
		},
		{
			&s.GroupNameAttribute, func(c *directoryconf.Change) *string { return c.GroupNameAttribute },
			"groupNameAttribute", maxDirectoryFields, false,
		},
	}
}

// validateDirectorySettings returns ErrInvalidProvider when a setting of s is missing, too long
// or holds a hidden character, or when the URL or the subject attribute is not
// valid. No error holds a value.
func validateDirectorySettings(s *directoryconf.Settings) error {
	for _, f := range directoryTexts(s) {
		if f.required && *f.value == "" {
			return fmt.Errorf("%w: ldap.%s is required", ErrInvalidProvider, f.name)
		}

		if !validDirectoryText(*f.value, f.limit) {
			return fmt.Errorf("%w: ldap.%s must have at most %d bytes of UTF-8 text and no hidden character",
				ErrInvalidProvider, f.name, f.limit)
		}
	}

	if err := validateDirectoryBinding(s); err != nil {
		return err
	}

	return validateDirectoryValues(s)
}

// validateDirectoryValues checks the settings of s that are not one text.
func validateDirectoryValues(s *directoryconf.Settings) error {
	switch {
	case len(s.CABundle) > maxDirectoryCA || !utf8.ValidString(s.CABundle):
		return fmt.Errorf(
			"%w: ldap.caBundle must have at most %d bytes of PEM text",
			ErrInvalidProvider,
			maxDirectoryCA,
		)
	case len(s.DisabledValues) > maxDisabledValues:
		return fmt.Errorf("%w: ldap.disabledValues has more than %d values", ErrInvalidProvider, maxDisabledValues)
	case slices.ContainsFunc(s.DisabledValues, func(v string) bool { return v == "" || !validDirectoryText(v, maxDirectoryFields) }):
		return fmt.Errorf("%w: each value of ldap.disabledValues must have 1 to %d bytes and no hidden character",
			ErrInvalidProvider, maxDirectoryFields)
	case s.SubjectFailureLimit < 1:
		return fmt.Errorf("%w: ldap.subjectFailureLimit must be 1 or more", ErrInvalidProvider)
	default:
		return nil
	}
}

// validateDirectoryBinding checks the URL and the subject attribute of s. A URL in
// another form than the recorded one is refused, so two forms of one URL are
// never two providers.
func validateDirectoryBinding(s *directoryconf.Settings) error {
	n, err := NormalizeDirectoryURL(s.URL)

	switch {
	case err != nil:
		return fmt.Errorf("%w: ldap.url: %w", ErrInvalidProvider, err)
	case n != s.URL:
		return fmt.Errorf("%w: ldap.url is not in its normal form", ErrInvalidProvider)
	case !ValidDirectoryHost(n):
		return fmt.Errorf("%w: ldap.url: %w", ErrInvalidProvider, errDirectoryHost)
	case !ValidDirectorySubject(s.Subject):
		return fmt.Errorf("%w: %w", ErrInvalidProvider, ErrDirectorySubject)
	default:
		return nil
	}
}

// validDirectoryText reports whether v has at most limit bytes, is UTF-8 and holds no
// hidden character.
func validDirectoryText(v string, limit int) bool {
	return len(v) <= limit && utf8.ValidString(v) && !ident.HasHidden(v)
}

// checkFixedDirectory refuses a change of the URL or of the subject attribute of the
// provider id with the settings s.
func checkFixedDirectory(id string, old, change json.RawMessage) error {
	s, c, err := parseDirectoryChange(old, change)
	if err != nil {
		return err
	}

	if c.URL != nil {
		n, err := NormalizeDirectoryURL(*c.URL)
		if err != nil {
			return fmt.Errorf("%w: ldap.url: %w", ErrInvalidProvider, err)
		}

		if n != s.URL {
			return fmt.Errorf("%w: sign-in provider %q keeps its directory, so call "+
				"POST /api/server/sign-in-providers/%s/rebind to change it", ErrDirectoryURLFixed, id, id)
		}
	}

	if c.Subject != nil && *c.Subject != s.Subject {
		return fmt.Errorf("%w: sign-in provider %q keeps %s, because each person would get a new account, so make "+
			"a new provider with a new ID", ErrDirectorySubjectFixed, id, s.Subject)
	}

	return nil
}

// applyDirectory sets the fields of c that are set in s. It never changes the URL
// and the subject attribute.
//
// Defense in depth: checkFixedDirectory refuses another URL or another attribute. This
// function ignores them, so that a caller with no such check cannot change them.
// It does not rely on it.
func applyDirectory(s *directoryconf.Settings, c *directoryconf.Change) {
	for _, f := range directoryTexts(s) {
		if v := f.change(c); v != nil && f.value != &s.URL && f.value != &s.Subject {
			*f.value = *v
		}
	}

	if c.CABundle != nil {
		s.CABundle = *c.CABundle
	}

	if c.DisabledValues != nil {
		s.DisabledValues = slices.Clone(*c.DisabledValues)
	}

	if c.DisabledMask != nil {
		s.DisabledMask = *c.DisabledMask
	}

	if c.SubjectFailureLimit != nil {
		s.SubjectFailureLimit = *c.SubjectFailureLimit
	}

	if c.StartTLS != nil {
		s.StartTLS = *c.StartTLS
	}
}

// normalizedDirectory returns the settings of doc with the URL in its normal form,
// or nil for no document.
func normalizedDirectory(doc json.RawMessage) (json.RawMessage, error) {
	if doc == nil {
		return nil, nil
	}

	s, err := directoryconf.Parse(doc)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidProvider, err)
	}

	return directoryDocument(s, s.URL)
}

// directoryAt returns the settings of doc with the URL raw in its normal form.
func directoryAt(doc json.RawMessage, raw string) (json.RawMessage, error) {
	s, err := directoryconf.Parse(doc)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidProvider, err)
	}

	return directoryDocument(s, raw)
}

// directoryDocument returns the document of s with the URL raw in its normal
// form. A URL that is not valid stays, and validateDirectorySettings refuses it.
func directoryDocument(s *directoryconf.Settings, raw string) (json.RawMessage, error) {
	s.URL = raw
	if n, err := NormalizeDirectoryURL(raw); err == nil {
		s.URL = n
	}

	doc, err := s.Document()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidProvider, err)
	}

	return doc, nil
}

// changedDirectory returns the settings of old with the fields of the change that
// are set, or old for no change.
func changedDirectory(old, change json.RawMessage) (json.RawMessage, error) {
	if change == nil {
		return old, nil
	}

	s, c, err := parseDirectoryChange(old, change)
	if err != nil {
		return nil, err
	}

	applyDirectory(s, c)

	return directoryDocument(s, s.URL)
}

// parseDirectoryChange returns the settings of old and the change of change.
func parseDirectoryChange(old, change json.RawMessage) (*directoryconf.Settings, *directoryconf.Change, error) {
	s, err := directoryconf.Parse(old)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrInvalidProvider, err)
	}

	c, err := directoryconf.ParseChange(change)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrInvalidProvider, err)
	}

	return s, c, nil
}

// directoryFields returns the recorded fields of the settings of a directory,
// by their names in the API. The certificate bundle is long, so the entry has the
// fingerprints of its certificates.
func directoryFields() []providerField {
	var names directoryconf.Settings

	texts := directoryTexts(&names)
	out := make([]providerField, 0, len(texts)+maxDirectoryExtra)

	for i, f := range texts {
		out = append(
			out,
			directoryField(f.name, func(s *directoryconf.Settings) string { return *directoryTexts(s)[i].value }),
		)
	}

	return append(
		out,
		directoryField("caBundle", func(s *directoryconf.Settings) string { return bundleText(s.CABundle) }),
		directoryField("disabledValues", func(s *directoryconf.Settings) string { return quoted(s.DisabledValues) }),
		directoryField(
			"disabledMask",
			func(s *directoryconf.Settings) string { return strconv.FormatUint(s.DisabledMask, 10) },
		),
		directoryField(
			"subjectFailureLimit",
			func(s *directoryconf.Settings) string { return strconv.Itoa(s.SubjectFailureLimit) },
		),
		directoryField("startTLS", func(s *directoryconf.Settings) string { return strconv.FormatBool(s.StartTLS) }),
		// Not a setting: the entry has it so that a reader sees a change to clear text.
		providerField{key: directoryconf.TransportKey, optional: true, value: transportOf},
	)
}

// systemRoots is the recorded value of an empty certificate bundle.
const systemRoots = "system roots"

// maxFingerprints is the number of certificates that one recorded value names.
const maxFingerprints = 8

// bundleText returns the SHA-256 fingerprints of the certificates of the bundle
// text, sorted, or systemRoots for no bundle. A bundle with more than
// maxFingerprints certificates, or with none that can be read, also gets the digest
// of the whole text, so that two bundles with other certificates never have the same
// value.
func bundleText(text string) string {
	if text == "" {
		return systemRoots
	}

	digest := fmt.Sprintf("bundle sha256:%x", sha256.Sum256([]byte(text)))
	prints := bundleFingerprints(text)

	switch n := len(prints) - maxFingerprints; {
	case len(prints) == 0:
		return digest
	case n > 0:
		return fmt.Sprintf("%s and %d more, %s", strings.Join(prints[:maxFingerprints], " "), n, digest)
	default:
		return strings.Join(prints, " ")
	}
}

// bundleFingerprints returns the sorted fingerprints of the certificates of text.
func bundleFingerprints(text string) []string {
	var out []string

	for rest := []byte(text); ; {
		var block *pem.Block

		block, rest = pem.Decode(rest)
		if block == nil {
			slices.Sort(out)

			return slices.Compact(out)
		}

		out = append(out, fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes)))
	}
}

// quoted returns values as one text in which each value has quotes, so that two
// different lists never have the same text.
func quoted(values []string) string {
	if len(values) == 0 {
		return ""
	}

	return fmt.Sprintf("%q", values)
}

// transportOf returns how the bind password of p goes to the directory. A provider of
// another mode has no value.
func transportOf(p ProviderConfig) string {
	s, err := directoryconf.Parse(p.Directory)
	if err != nil {
		return ""
	}

	return s.PasswordTransport(s.URL)
}

// maxDirectoryExtra is the number of the recorded fields that are not texts.
const maxDirectoryExtra = 6

// directoryField returns the recorded field key of the settings of a directory.
// A provider of another mode has no value.
func directoryField(key string, value func(*directoryconf.Settings) string) providerField {
	return providerField{key: "ldap." + key, optional: true, value: func(p ProviderConfig) string {
		s, err := directoryconf.Parse(p.Directory)
		if err != nil {
			return ""
		}

		return value(s)
	}}
}

// errDirectoryHost reports a directory URL whose host has another form.
var errDirectoryHost = errors.New("the host must be an IP address or a DNS name of ASCII letters, digits, hyphens " +
	"and underscores, for example the xn-- form of an international name")

// The limits of a DNS name and of one label of it, in bytes.
const (
	maxHostName  = 253
	maxHostLabel = 63
)

// ValidDirectoryHost reports whether the host of the normalized directory URL
// rawURL is an IP address with no zone or a DNS name in ASCII. The host goes
// into the record, the audit entry and the alert.
func ValidDirectoryHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}

	host := u.Hostname()
	if addr, addrErr := netip.ParseAddr(host); addrErr == nil {
		return addr.Zone() == ""
	}

	if len(host) > maxHostName {
		return false
	}

	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > maxHostLabel || strings.ContainsFunc(label, notHostRune) ||
			strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}

	return true
}

// notHostRune reports whether c is outside the allowlist of a DNS label.
func notHostRune(c rune) bool {
	letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')

	return !letter && (c < '0' || c > '9') && c != '-' && c != '_'
}
