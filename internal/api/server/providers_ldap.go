package server

import (
	"encoding/json"
	"fmt"
	"strconv"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// providerLDAPRequest is the LDAP settings of a provider in the body of a create
// or of a change. A missing field takes its default at a create, and keeps its
// value at a change. The body has no field for the bind password and none for the
// address ranges: the operator sets both at the start.
type providerLDAPRequest struct {
	URL                    *string   `json:"url"`
	Subject                *string   `json:"subject"`
	BindDN                 *string   `json:"bindDn"`
	PasswordRef            *string   `json:"bindPasswordRef"`
	BaseDN                 *string   `json:"baseDn"`
	UserFilter             *string   `json:"userFilter"`
	UserNameAttribute      *string   `json:"userNameAttribute"`
	EmailAttribute         *string   `json:"emailAttribute"`
	NameAttribute          *string   `json:"nameAttribute"`
	CABundle               *string   `json:"caBundle"`
	DisabledAttribute      *string   `json:"disabledAttribute"`
	DisabledMask           *string   `json:"disabledMask"`
	Groups                 *string   `json:"groups"`
	GroupBaseDN            *string   `json:"groupBaseDn"`
	GroupFilter            *string   `json:"groupFilter"`
	GroupMemberAttribute   *string   `json:"groupMemberAttribute"`
	GroupMemberOfAttribute *string   `json:"groupMemberOfAttribute"`
	GroupNameAttribute     *string   `json:"groupNameAttribute"`
	DisabledValues         *[]string `json:"disabledValues"`
	SubjectFailureLimit    *int      `json:"subjectFailureLimit"`
	StartTLS               *bool     `json:"startTLS"`
}

// empty reports whether the request sets no directory field. Each field is a
// pointer, so an explicit false, zero or empty string still counts as a change.
func (l *providerLDAPRequest) empty() bool {
	var empty providerLDAPRequest

	return l == nil || *l == empty
}

// refusedURL returns the directory URL of the request for the audit entry of a
// refusal, or nil for a request with none.
func (l *providerLDAPRequest) refusedURL() *string {
	if l == nil {
		return nil
	}

	return l.URL
}

// settings returns the settings of a new provider, with the default of each
// missing field. A missing required field stays empty, and the session layer
// refuses it.
func (l *providerLDAPRequest) settings() (json.RawMessage, error) {
	mask, err := l.mask()
	if err != nil {
		return nil, err
	}

	return directoryDocument(&directoryconf.Settings{
		URL:                    valueOr(l.URL, ""),
		Subject:                valueOr(l.Subject, string(ldapauth.SubjectEntryUUID)),
		BindDN:                 valueOr(l.BindDN, ""),
		PasswordRef:            valueOr(l.PasswordRef, ""),
		BaseDN:                 valueOr(l.BaseDN, ""),
		UserFilter:             valueOr(l.UserFilter, ""),
		UserNameAttribute:      valueOr(l.UserNameAttribute, ""),
		EmailAttribute:         valueOr(l.EmailAttribute, ""),
		NameAttribute:          valueOr(l.NameAttribute, ""),
		CABundle:               valueOr(l.CABundle, ""),
		DisabledAttribute:      valueOr(l.DisabledAttribute, ""),
		Groups:                 valueOr(l.Groups, string(ldapauth.GroupsOff)),
		GroupBaseDN:            valueOr(l.GroupBaseDN, ""),
		GroupFilter:            valueOr(l.GroupFilter, ""),
		GroupMemberAttribute:   valueOr(l.GroupMemberAttribute, ""),
		GroupMemberOfAttribute: valueOr(l.GroupMemberOfAttribute, ""),
		GroupNameAttribute:     valueOr(l.GroupNameAttribute, ""),
		DisabledValues:         valueOr(l.DisabledValues, nil),
		DisabledMask:           mask,
		SubjectFailureLimit:    valueOr(l.SubjectFailureLimit, authgate.DefaultSubjectFailureLimit),
		StartTLS:               valueOr(l.StartTLS, false),
	})
}

// change returns the change of the settings of a directory.
func (l *providerLDAPRequest) change() (json.RawMessage, error) {
	mask, err := l.mask()
	if err != nil {
		return nil, err
	}

	changed := &mask
	if l.DisabledMask == nil {
		changed = nil
	}

	return directoryDocument(&directoryconf.Change{
		URL:                    l.URL,
		Subject:                l.Subject,
		BindDN:                 l.BindDN,
		PasswordRef:            l.PasswordRef,
		BaseDN:                 l.BaseDN,
		UserFilter:             l.UserFilter,
		UserNameAttribute:      l.UserNameAttribute,
		EmailAttribute:         l.EmailAttribute,
		NameAttribute:          l.NameAttribute,
		CABundle:               l.CABundle,
		DisabledAttribute:      l.DisabledAttribute,
		Groups:                 l.Groups,
		GroupBaseDN:            l.GroupBaseDN,
		GroupFilter:            l.GroupFilter,
		GroupMemberAttribute:   l.GroupMemberAttribute,
		GroupMemberOfAttribute: l.GroupMemberOfAttribute,
		GroupNameAttribute:     l.GroupNameAttribute,
		DisabledValues:         l.DisabledValues, DisabledMask: changed, SubjectFailureLimit: l.SubjectFailureLimit,
		StartTLS: l.StartTLS,
	})
}

// directoryDocument returns the document that the session layer takes.
func directoryDocument(v interface {
	Document() (json.RawMessage, error)
},
) (json.RawMessage, error) {
	doc, err := v.Document()
	if err != nil {
		return nil, fmt.Errorf("%w: ldap: %w", session.ErrInvalidProvider, err)
	}

	return doc, nil
}

// mask returns the disabled mask of l as a number. A missing or an empty text is
// zero, which means no mask.
func (l *providerLDAPRequest) mask() (uint64, error) {
	text := valueOr(l.DisabledMask, "")
	if text == "" {
		return 0, nil
	}

	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: ldap.disabledMask must be an unsigned decimal number", session.ErrInvalidProvider)
	}

	return n, nil
}

// directoryOf returns the wire form of the LDAP settings s. It never holds the
// bind password.
func directoryOf(s *LDAPSettings) *providerLDAP {
	return &providerLDAP{
		AllowedRanges: nonNilRanges(s.AllowedRanges), AllowedRangesFlag: s.AllowedRangesFlag,
		BindPasswordRef: s.BindPasswordRef, CABundle: s.CABundle, URL: s.URL, BindDN: s.BindDN, BaseDN: s.BaseDN,
		UserFilter: s.UserFilter, UserNameAttribute: s.UserNameAttribute, EmailAttribute: s.EmailAttribute,
		NameAttribute: s.NameAttribute, Subject: s.Subject, DisabledAttribute: s.DisabledAttribute, Groups: s.Groups,
		GroupBaseDN: s.GroupBaseDN, GroupFilter: s.GroupFilter, GroupMemberAttribute: s.GroupMemberAttribute,
		GroupMemberOfAttribute: s.GroupMemberOfAttribute, GroupNameAttribute: s.GroupNameAttribute, CAFile: s.CAFile,
		DisabledMask: s.DisabledMask, DisabledValues: nonNilRanges(s.DisabledValues), StartTLS: s.StartTLS,
		BindPasswordSet: s.BindPasswordSet, SubjectFailureLimit: s.SubjectFailureLimit,
		SubjectFailureLimitSource: s.SubjectFailureLimitSource,
	}
}

// storedProvider returns the wire form of the stored provider p, with the
// settings of its directory when it is in the ldap mode.
func (h *Handler) storedProvider(p *session.ProviderConfig) providerResponse {
	out := h.storedProviderOf(p)

	if p.Mode == session.ModeLDAP && h.signIn.directories != nil {
		if s, ok := h.signIn.directories.Directory(p); ok {
			out.LDAP = directoryOf(&s)
		}
	}

	return out
}

// directoryCreate returns the input of a new provider in the ldap mode. It
// refuses each field of another mode.
func (req *providerCreateRequest) directoryCreate() (session.ProviderInput, error) {
	var none session.ProviderInput

	if req.LDAP == nil || req.CAS != nil || req.Header != nil {
		return none, errProviderLDAPBody
	}

	if req.hasOAuthFields() {
		return none, errProviderLDAPBody
	}

	settings, err := req.LDAP.settings()
	if err != nil {
		return none, err
	}

	return session.ProviderInput{
		ID:           *req.ID,
		Mode:         session.ModeLDAP,
		Issuer:       "",
		DisplayName:  valueOr(req.DisplayName, *req.ID),
		ClientID:     "",
		ClientSecret: "",
		Scopes:       nil,
		OAuth:        noOAuthSettings(),
		Directory:    settings,
		AutoCreate: valueOr(
			req.AutoCreate,
			true,
		),
		Enabled:              valueOr(req.Enabled, true),
		CASServerURL:         "",
		CASSubjectAttribute:  "",
		HeaderPreset:         "",
		HeaderName:           "",
		HeaderIssuer:         "",
		HeaderAudience:       "",
		HeaderKeyURL:         "",
		HeaderSignerARN:      "",
		HeaderClientID:       "",
		HeaderTrustedProxies: nil,
	}, nil
}

// hasOAuthFields reports whether req sets a field of the oidc or oauth mode.
func (req *providerCreateRequest) hasOAuthFields() bool {
	return req.Issuer != nil || req.ClientID != nil || req.ClientSecret != nil || req.Scopes != nil ||
		req.AuthorizationURL != nil || req.TokenURL != nil || req.UserinfoURL != nil || req.Claims != nil
}

// noOAuthSettings returns the OAuth settings of a provider with none.
func noOAuthSettings() session.OAuthSettings {
	return session.OAuthSettings{
		AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
		EmailClaim: "",
	}
}
