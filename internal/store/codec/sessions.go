package codec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// SessionPolicyRow is the column representation of the session policy.
// TokenFreshnessSet is false for a NULL token_freshness_ms: the policy then
// has session.DefaultFreshAuth.
type SessionPolicyRow struct {
	IdleMs            int64
	MaxLengthMs       int64
	UpdatedAtMs       int64
	TokenFreshnessMs  int64
	TokenFreshnessSet bool
}

// FromSessionPolicyRow converts a row into the policy. An update time of 0
// is the zero time: the seeded defaults.
func FromSessionPolicyRow(row SessionPolicyRow) session.Policy {
	p := session.Policy{
		UpdatedAt: FromOptionalMillis(row.UpdatedAtMs),
		Limits: session.Limits{
			Idle:      time.Duration(row.IdleMs) * time.Millisecond,
			MaxLength: time.Duration(row.MaxLengthMs) * time.Millisecond,
		},
		FreshAuth:        session.DefaultFreshAuth,
		FreshAuthDefault: !row.TokenFreshnessSet,
	}

	if row.TokenFreshnessSet {
		p.FreshAuth = time.Duration(row.TokenFreshnessMs) * time.Millisecond
	}

	return p
}

// ToSessionPolicyRow converts the policy into its columns.
func ToSessionPolicyRow(p session.Policy) SessionPolicyRow {
	return SessionPolicyRow{
		IdleMs:            p.Limits.Idle.Milliseconds(),
		MaxLengthMs:       p.Limits.MaxLength.Milliseconds(),
		UpdatedAtMs:       OptionalMillis(p.UpdatedAt),
		TokenFreshnessMs:  p.FreshAuth.Milliseconds(),
		TokenFreshnessSet: !p.FreshAuthDefault,
	}
}

// ProviderConfigRow is the column representation of a sign-in provider.
// Scopes and HeaderTrustedProxies are JSON lists. The CAS fields and the Header
// fields are empty for a provider of another mode, and ClientSecret is empty,
// never nil, for a provider with no client.
// DirectorySettings holds the LDAP settings as JSON for a directory provider.
type ProviderConfigRow struct {
	DirectoryURL         string
	DirectorySettings    string
	ProviderID           string
	Mode                 string
	Issuer               string
	DisplayName          string
	ClientID             string
	Scopes               string
	ClientSecret         []byte
	OAuth                session.OAuthSettings
	CASServerURL         string
	CASSubjectAttribute  string
	HeaderPreset         string
	HeaderName           string
	HeaderIssuer         string
	HeaderAudience       string
	HeaderKeyURL         string
	HeaderSignerARN      string
	HeaderClientID       string
	HeaderTrustedProxies string
	CreatedAtMs          int64
	UpdatedAtMs          int64
	Version              int64
	AutoCreate           bool
	Enabled              bool
}

// ToProviderConfigRow converts a provider into its columns.
func ToProviderConfigRow(p session.ProviderConfig) (ProviderConfigRow, error) {
	scopes := p.Scopes
	if scopes == nil {
		scopes = []string{}
	}

	data, err := json.Marshal(scopes)
	if err != nil {
		return ProviderConfigRow{}, fmt.Errorf("encode the scopes of sign-in provider %s: %w", p.ID, err)
	}

	list := p.HeaderTrustedProxies
	if list == nil {
		list = []netip.Prefix{}
	}

	proxies, err := json.Marshal(list)
	if err != nil {
		return ProviderConfigRow{}, fmt.Errorf("encode the trusted proxies of sign-in provider %s: %w", p.ID, err)
	}

	// The column is NOT NULL, and a driver writes a nil slice as NULL.
	clientSecret := p.SealedSecret
	if clientSecret == nil {
		clientSecret = []byte{}
	}

	directory, err := toDirectoryColumns(p.Directory)
	if err != nil {
		return ProviderConfigRow{}, fmt.Errorf("encode the directory of sign-in provider %s: %w", p.ID, err)
	}

	return ProviderConfigRow{
		DirectoryURL: directory.url, DirectorySettings: directory.settings,
		ProviderID: p.ID, Mode: string(p.Mode), Issuer: p.Issuer, DisplayName: p.DisplayName, ClientID: p.ClientID,
		Scopes: string(data), ClientSecret: clientSecret, OAuth: p.OAuth, CASServerURL: p.CASServerURL,
		CASSubjectAttribute: p.CASSubjectAttribute,
		HeaderPreset:        p.HeaderPreset, HeaderName: p.HeaderName, HeaderIssuer: p.HeaderIssuer,
		HeaderAudience: p.HeaderAudience, HeaderKeyURL: p.HeaderKeyURL, HeaderSignerARN: p.HeaderSignerARN,
		HeaderClientID: p.HeaderClientID, HeaderTrustedProxies: string(proxies), CreatedAtMs: Millis(p.CreatedAt),
		UpdatedAtMs: Millis(p.UpdatedAt), Version: p.Version, AutoCreate: p.AutoCreate, Enabled: p.Enabled,
	}, nil
}

// FromProviderConfigRow converts a row into the provider. A list that does not
// decode is empty, and its name is in Unreadable, which refuses each sign-in.
func FromProviderConfigRow(row ProviderConfigRow) session.ProviderConfig {
	var unreadable []string

	scopes := []string{}
	if err := json.Unmarshal([]byte(row.Scopes), &scopes); err != nil || scopes == nil {
		scopes, unreadable = []string{}, append(unreadable, session.SettingScopes)
	}

	// One entry that is not a CIDR range drops the whole list, so a changed row
	// never gives a shorter or a wider list.
	var proxies []netip.Prefix
	if err := json.Unmarshal([]byte(row.HeaderTrustedProxies), &proxies); err != nil || proxies == nil {
		proxies, unreadable = nil, append(unreadable, session.SettingTrustedProxies)
	}

	// One LDAP provider whose settings this version cannot read must not stop the
	// read of the others, or its own disable. It has no settings then, and
	// session.ProviderConfig.SettingsRefused reports it.
	directory, err := fromDirectoryColumns(row.DirectoryURL, row.DirectorySettings)
	if err != nil {
		unreadable = append(unreadable, session.SettingDirectory)
	}

	return session.ProviderConfig{
		CreatedAt: FromMillis(row.CreatedAtMs), UpdatedAt: FromMillis(row.UpdatedAtMs), ID: row.ProviderID,
		Mode: session.ProviderMode(row.Mode), Issuer: row.Issuer, DisplayName: row.DisplayName, ClientID: row.ClientID,
		Directory:    directory,
		SealedSecret: bytes.Clone(row.ClientSecret), Scopes: scopes, OAuth: row.OAuth, CASServerURL: row.CASServerURL,
		CASSubjectAttribute: row.CASSubjectAttribute,
		HeaderPreset:        row.HeaderPreset, HeaderName: row.HeaderName, HeaderIssuer: row.HeaderIssuer,
		HeaderAudience: row.HeaderAudience, HeaderKeyURL: row.HeaderKeyURL, HeaderSignerARN: row.HeaderSignerARN,
		HeaderClientID: row.HeaderClientID, HeaderTrustedProxies: proxies,
		Unreadable: unreadable,
		Version:    row.Version,
		AutoCreate: row.AutoCreate, Enabled: row.Enabled,
	}
}

// FromSessionAccountsRow converts the account columns of the access token
// policy that a session lookup joins into the account policy of a session.
func FromSessionAccountsRow(inactivityMs int64, disable bool) session.AccountPolicy {
	return session.AccountPolicy{
		Inactivity:      time.Duration(inactivityMs) * time.Millisecond,
		DisableAccounts: disable,
	}
}
