// Package directoryconf holds the settings of a stored sign-in provider that is
// an LDAP directory, as data. The package session checks them.
package directoryconf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"
)

// Settings are the settings of a provider in the ldap mode. PasswordRef
// names where the server reads the password of the service account BindDN. It
// is never the password.
type Settings struct {
	// URL is the address of the directory, in the form of
	// session.NormalizeDirectoryURL. Only a rebind changes it.
	URL string `json:"url,omitempty"`
	// Subject is the attribute that gives the subject of a person:
	// "entryUUID" or "objectGUID". It never changes.
	Subject string `json:"subject"`
	// BindDN is the DN of the service account.
	BindDN string `json:"bindDn"`
	// PasswordRef names the variable or the file with the password of BindDN.
	PasswordRef string `json:"bindPasswordRef"`
	// BaseDN is the base of the search of a user.
	BaseDN string `json:"baseDn"`
	// UserFilter is the filter of the search of a user.
	UserFilter string `json:"userFilter"`
	// UserNameAttribute, EmailAttribute and NameAttribute give the user name,
	// the email and the display name. Each can be empty.
	UserNameAttribute string `json:"userNameAttribute"`
	EmailAttribute    string `json:"emailAttribute"`
	NameAttribute     string `json:"nameAttribute"`
	// CABundle holds the certificate authorities of the directory in PEM.
	// Empty means the system roots.
	CABundle string `json:"caBundle"`
	// DisabledAttribute marks a disabled person: with one of DisabledValues, or
	// with a bit of DisabledMask when the mask is not zero.
	DisabledAttribute string `json:"disabledAttribute"`
	// Groups is "off", "search" or "memberOf". The fields below it are the
	// settings of the read of the groups.
	Groups                 string   `json:"groups"`
	GroupBaseDN            string   `json:"groupBaseDn"`
	GroupFilter            string   `json:"groupFilter"`
	GroupMemberAttribute   string   `json:"groupMemberAttribute"`
	GroupMemberOfAttribute string   `json:"groupMemberOfAttribute"`
	GroupNameAttribute     string   `json:"groupNameAttribute"`
	DisabledValues         []string `json:"disabledValues"`
	DisabledMask           uint64   `json:"disabledMask"`
	// SubjectFailureLimit is the limit of the failed sign-ins of one person
	// from every source.
	SubjectFailureLimit int `json:"subjectFailureLimit"`
	// StartTLS starts TLS on an ldap:// URL before the first bind. An ldaps://
	// URL has TLS from the start, so the setting changes nothing there.
	StartTLS bool `json:"startTLS"`
}

// TransportKey is the audit key of the value that PasswordTransport returns.
const TransportKey = "ldap.bindPasswordTransport"

// PasswordTransport tells how the bind password goes to the directory at url with the
// settings s: "TLS" or "clear text", or an empty text with no password reference. A
// URL of another scheme counts as clear text.
func (s *Settings) PasswordTransport(url string) string {
	switch {
	case s.PasswordRef == "":
		return ""
	case strings.HasPrefix(url, "ldaps://"), strings.HasPrefix(url, "ldap://") && s.StartTLS:
		return "TLS"
	default:
		return "clear text"
	}
}

// SameTrust reports whether s and o agree in each setting that can decide who signs in,
// as which person, with which groups, or over which connection. Each setting is such a
// setting unless this function names it as harmless, so a new field is guarded from the
// start.
func (s *Settings) SameTrust(o *Settings) bool { return reflect.DeepEqual(guarded(*s), guarded(*o)) }

// guarded returns s with no value in the harmless settings.
func guarded(s Settings) Settings {
	// These attributes give only texts that people read. No check uses them. When the
	// server finds a person by a verified email, for example for an on-call shift, the
	// email attribute decides who that person is: guard it then.
	s.UserNameAttribute, s.EmailAttribute, s.NameAttribute = "", "", ""

	// An empty list is the same as no list.
	if len(s.DisabledValues) == 0 {
		s.DisabledValues = nil
	}

	return s
}

// Change is a change of the settings of a provider in the ldap mode. A nil
// field keeps its value. A URL or a Subject that differs from the stored one is
// refused.
type Change struct {
	URL                    *string   `json:"url,omitempty"`
	Subject                *string   `json:"subject,omitempty"`
	BindDN                 *string   `json:"bindDn,omitempty"`
	PasswordRef            *string   `json:"bindPasswordRef,omitempty"`
	BaseDN                 *string   `json:"baseDn,omitempty"`
	UserFilter             *string   `json:"userFilter,omitempty"`
	UserNameAttribute      *string   `json:"userNameAttribute,omitempty"`
	EmailAttribute         *string   `json:"emailAttribute,omitempty"`
	NameAttribute          *string   `json:"nameAttribute,omitempty"`
	CABundle               *string   `json:"caBundle,omitempty"`
	DisabledAttribute      *string   `json:"disabledAttribute,omitempty"`
	Groups                 *string   `json:"groups,omitempty"`
	GroupBaseDN            *string   `json:"groupBaseDn,omitempty"`
	GroupFilter            *string   `json:"groupFilter,omitempty"`
	GroupMemberAttribute   *string   `json:"groupMemberAttribute,omitempty"`
	GroupMemberOfAttribute *string   `json:"groupMemberOfAttribute,omitempty"`
	GroupNameAttribute     *string   `json:"groupNameAttribute,omitempty"`
	DisabledValues         *[]string `json:"disabledValues,omitempty"`
	DisabledMask           *uint64   `json:"disabledMask,omitempty"`
	SubjectFailureLimit    *int      `json:"subjectFailureLimit,omitempty"`
	StartTLS               *bool     `json:"startTLS,omitempty"`
}

// ErrDocument reports a document that is not the JSON form of the settings or of
// a change. Its text never holds a value.
var ErrDocument = errors.New("the settings of the directory are not a valid document")

// maxDocument is the limit of a document in bytes. It is more than the limits of
// all the settings together, with each byte as a JSON escape.
const maxDocument = 1 << 20

// Document returns the JSON form of s. The package session and the stores carry
// the settings in this form. It refuses a text that is not UTF-8, because JSON
// would change it.
func (s *Settings) Document() (json.RawMessage, error) { return encode(s) }

// Document returns the JSON form of c. It refuses a text that is not UTF-8.
func (c *Change) Document() (json.RawMessage, error) { return encode(c) }

// Parse returns the settings of doc. It refuses a document with an unknown field
// or with more than one value.
func Parse(doc json.RawMessage) (*Settings, error) { return decode[Settings](doc) }

// ParseChange returns the change of doc. It refuses a document with an unknown
// field or with more than one value.
func ParseChange(doc json.RawMessage) (*Change, error) { return decode[Change](doc) }

// encode returns the JSON form of v. It reads the form again, so that a text that
// JSON changes is refused.
func encode[T Settings | Change](v *T) (json.RawMessage, error) {
	doc, err := json.Marshal(v)
	if err != nil {
		return nil, ErrDocument
	}

	got, err := decode[T](doc)
	if err != nil {
		return nil, err
	}

	if !reflect.DeepEqual(got, v) {
		return nil, fmt.Errorf("%w: each text must be UTF-8", ErrDocument)
	}

	return doc, nil
}

// decode returns the value of doc. The JSON package puts no value of the document
// in the errors, but an unknown field has its name there, so no error is wrapped.
func decode[T Settings | Change](doc json.RawMessage) (*T, error) {
	if len(doc) > maxDocument || !utf8.Valid(doc) {
		return nil, ErrDocument
	}

	var out *T

	d := json.NewDecoder(bytes.NewReader(doc))
	d.DisallowUnknownFields()

	if err := d.Decode(&out); err != nil || out == nil {
		return nil, ErrDocument
	}

	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, ErrDocument
	}

	return out, nil
}
