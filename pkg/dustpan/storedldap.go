package dustpan

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/egress/plainconn"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// Start flags of the LDAP providers that the API keeps. The answers and the audit
// entries name them, because only the operator sets them.
const (
	storedLDAPRangesFlag = "--stored-ldap-allowed-ranges"
	storedLDAPRefsFlag   = "--stored-ldap-password-refs"
)

// LDAPPasswords gives the bind passwords of the LDAP providers that the API
// keeps. A provider holds only a reference to its password. Each method takes the
// URL of the directory that would get the password, because a site administrator
// chooses this URL and the operator does not.
type LDAPPasswords interface {
	// Allows reports whether the operator listed ref for the directory at
	// directoryURL. The scheme, the host and the port must agree.
	Allows(directoryURL, ref string) bool
	// Password returns the password of ref for the directory at directoryURL. It
	// returns an error for a reference that the operator did not list for this
	// directory and for a value that is not a password. The error never holds the
	// value.
	Password(directoryURL, ref string) (session.Password, error)
}

// StoredLDAP holds the settings of the operator for the LDAP providers that the
// API keeps. A site administrator cannot change them. AllowedRanges are the
// ranges of a private network that a connection to a directory may reach.
// Passwords gives the bind passwords. Nil refuses each LDAP provider.
type StoredLDAP struct {
	Passwords     LDAPPasswords
	AllowedRanges []netip.Prefix
}

// WithStoredLDAP sets what the LDAP providers of the API may use of the host: the
// private ranges and the bind passwords.
func WithStoredLDAP(s StoredLDAP) Option {
	return func(o *settings) { o.storedLDAP = s }
}

// directories checks the LDAP providers that the API keeps, and makes their
// sign-in methods.
type directories struct {
	cfg   *settings
	admin *session.ProviderAdmin
	// settings reads egress.allowPlainConnections. Nil reads it as off.
	settings *setting.Service
}

// The directories are the stored LDAP providers of the handler.
var _ serverapi.StoredDirectories = (*directories)(nil)

// newDirectories returns the directories of cfg. It refuses a range that is too
// wide.
func newDirectories(cfg *settings) (*directories, error) {
	// Defense in depth: the flag parser refuses a range that is too wide, and the
	// egress rules never open loopback or metadata addresses. This check stays so
	// that an embedder cannot pass a wide range.
	for _, r := range cfg.storedLDAP.AllowedRanges {
		if err := egress.CheckAllowedRange(r); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", errLDAPSetup, storedLDAPRangesFlag, err)
		}
	}

	return &directories{cfg: cfg, admin: nil, settings: nil}, nil
}

// hostAddr returns the IP address host. It reports true for a DNS name.
func hostAddr(host string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(host)

	return addr, err != nil
}

// PasswordProvider implements serverapi.StoredDirectories. It reads the provider
// at each sign-in, so a change applies at once.
func (d *directories) PasswordProvider(ctx context.Context, id string) (serverapi.PasswordProvider, bool, error) {
	var none serverapi.PasswordProvider

	// Defense in depth: the API refuses to store a reserved ID, and the
	// configuration refuses them too. This check stays for a database that holds
	// such a row from before, so that the row never signs a person in.
	if !session.ValidProviderID(id) || session.ReservedProviderID(id) || d.admin.Static(id) {
		return none, false, nil
	}

	p, err := d.admin.Get(ctx, id)
	if errors.Is(err, session.ErrProviderNotFound) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("read sign-in provider: %w", err)
	}

	if !p.Enabled || p.Mode != session.ModeLDAP {
		return none, false, nil
	}

	s, err := directoryconf.Parse(p.Directory)
	if err != nil {
		return none, false, fmt.Errorf("sign-in provider %s: %w: %w", p.ID, session.ErrInvalidProvider, err)
	}

	return serverapi.PasswordProvider{
		Method: &storedDirectory{directories: d, provider: p, settings: s}, LDAP: d.shown(s), ID: p.ID,
		DisplayName: p.DisplayName, AutoCreate: p.AutoCreate, SubjectFailureLimit: s.SubjectFailureLimit,
		Stored: p.Used(),
	}, true, nil
}

// Directory implements serverapi.StoredDirectories.
func (d *directories) Directory(p *session.ProviderConfig) (serverapi.LDAPSettings, bool) {
	s, err := directoryconf.Parse(p.Directory)
	if err != nil {
		var none serverapi.LDAPSettings

		return none, false
	}

	return d.shown(s), true
}

// check is the Directory check of session.ProviderAdminConfig.
func (d *directories) check(ctx context.Context, p session.ProviderConfig) error {
	s, err := directoryconf.Parse(p.Directory)
	if err != nil {
		return fmt.Errorf("%w: %w", session.ErrInvalidProvider, err)
	}

	if s.SubjectFailureLimit < authgate.MinSubjectFailureLimit ||
		s.SubjectFailureLimit > authgate.MaxSubjectFailureLimit {
		return fmt.Errorf("%w: ldap.subjectFailureLimit must be %d to %d", session.ErrInvalidProvider,
			authgate.MinSubjectFailureLimit, authgate.MaxSubjectFailureLimit)
	}

	cfg, err := d.config(&p, s)
	if err != nil {
		return fmt.Errorf("%w: %w", session.ErrInvalidProvider, err)
	}

	if err := ldapauth.CheckSettings(cfg); err != nil {
		return fmt.Errorf("%w: %w", session.ErrInvalidProvider, err)
	}

	if err := d.checkAddress(s.URL); err != nil {
		return err
	}

	// Defense in depth: each connection reads the setting too, and checks the resolved
	// address. This check stays so that the administrator gets the reason at once. It
	// does not rely on that check. Only a loopback IP address needs no setting: a name
	// such as localhost can resolve to another address.
	if address, plain := ldapauth.Plain(cfg); plain && !plainconn.PlainAllowed(ctx, d.settings) {
		return fmt.Errorf("%w: a connection to %s has no TLS: use ldaps:// or ldap.startTLS, or set %s to true",
			session.ErrInvalidProvider, address, plainconn.SettingAllowPlainConnections)
	}

	if err := d.checkStatic(s.URL); err != nil {
		return err
	}

	return d.checkPassword(s)
}

// checkPassword refuses a password reference that the operator did not list for
// the directory URL of s.
func (d *directories) checkPassword(s *directoryconf.Settings) error {
	passwords := d.cfg.storedLDAP.Passwords
	if passwords != nil && passwords.Allows(s.URL, s.PasswordRef) {
		return nil
	}

	return fmt.Errorf("%w: %w: ldap.bindPasswordRef must be on the list of the operator together with ldap.url, "+
		"and the operator sets the list with %s", session.ErrInvalidProvider, session.ErrDirectoryPassword,
		storedLDAPRefsFlag)
}

// checkAddress refuses the directory URL raw when its host is an address that the
// egress rules refuse, or a name of the local host.
//
// Defense in depth: each connection checks the resolved address too. This check
// stays so that the administrator gets the reason at once. It does not rely on
// that check, and it cannot see the address of a DNS name.
func (d *directories) checkAddress(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: ldap.url is not a URL", session.ErrInvalidProvider)
	}

	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("%w: the server never connects to the loopback address %s", session.ErrInvalidProvider, host)
	}

	addr, isName := hostAddr(host)
	if isName {
		// A resolver can read a host such as 127.1 or 0x7f000001 as an address. The
		// rule of the host is the same for each scheme.
		if err = d.rules().CheckURL("https://"+host, egress.HTTPSOnly); err != nil {
			return fmt.Errorf("%w: ldap.url: %w", session.ErrInvalidProvider, err)
		}

		return nil
	}

	err = d.rules().CheckAddr(addr)

	switch {
	case err == nil:
		return nil
	case addr.Unmap().IsPrivate():
		return fmt.Errorf("%w: %s is a private address, and the operator allows its range only with %s",
			session.ErrInvalidProvider, addr, storedLDAPRangesFlag)
	case addr.Unmap().IsLoopback():
		return fmt.Errorf("%w: the server never connects to the loopback address %s", session.ErrInvalidProvider, addr)
	default:
		return fmt.Errorf("%w: ldap.url: %w", session.ErrInvalidProvider, err)
	}
}

// checkStatic refuses the directory URL of an LDAP provider of the configuration:
// one person would get two accounts.
func (d *directories) checkStatic(raw string) error {
	for i := range d.cfg.ldapProviders {
		p := &d.cfg.ldapProviders[i]
		if n, err := session.NormalizeDirectoryURL(p.URL); err == nil && n == raw {
			return fmt.Errorf("%w: %s, from the configuration of the server", session.ErrDirectoryInUse, p.ID)
		}
	}

	return nil
}

// rules returns the egress rules of the connections to the directories.
func (d *directories) rules() egress.Rules {
	return egress.Rules{Allow: d.cfg.storedLDAP.AllowedRanges, LoopbackForTests: d.cfg.ldapLoopback}
}

// config returns the configuration of the method of p, which has the settings s,
// with no bind password.
func (d *directories) config(p *session.ProviderConfig, s *directoryconf.Settings) (ldapauth.Config, error) {
	// No bundle means the system roots: a nil pool.
	var roots *x509.CertPool

	if s.CABundle != "" {
		pool, err := bundleRoots(s.CABundle)
		if err != nil {
			return ldapauth.Config{}, err
		}

		roots = pool
	}

	cfg := ldapConfig(d.cfg, &LDAPProvider{
		RootCAs: roots, AllowedRanges: d.cfg.storedLDAP.AllowedRanges, ID: p.ID, DisplayName: p.DisplayName, URL: s.URL,
		BindDN: s.BindDN, BindPassword: session.NewPassword(""), BaseDN: s.BaseDN, UserFilter: s.UserFilter,
		UserNameAttribute: s.UserNameAttribute, EmailAttribute: s.EmailAttribute, NameAttribute: s.NameAttribute,
		Subject: s.Subject, DisabledAttribute: s.DisabledAttribute, Groups: s.Groups, GroupBaseDN: s.GroupBaseDN,
		GroupFilter: s.GroupFilter, GroupMemberAttribute: s.GroupMemberAttribute,
		GroupMemberOfAttribute: s.GroupMemberOfAttribute, GroupNameAttribute: s.GroupNameAttribute,
		DisabledValues: s.DisabledValues, DisabledMask: s.DisabledMask, CAFile: "",
		// An ldaps:// URL has TLS from the start.
		StartTLS:   s.StartTLS && strings.HasPrefix(s.URL, "ldap://"),
		AutoCreate: p.AutoCreate, SubjectFailureLimit: s.SubjectFailureLimit, SubjectFailureLimitSource: "",
	}, ldapauth.SubjectKind(s.Subject), d.settings)
	cfg.Enabled = enabledOf(d.admin, p.ID)

	return cfg, nil
}

// shown returns the form of s that the API shows.
func (d *directories) shown(s *directoryconf.Settings) serverapi.LDAPSettings {
	passwords := d.cfg.storedLDAP.Passwords

	return serverapi.LDAPSettings{
		AllowedRanges: rangeTexts(d.cfg.storedLDAP.AllowedRanges), AllowedRangesFlag: storedLDAPRangesFlag,
		BindPasswordRef: s.PasswordRef, BindPasswordSet: passwords != nil && passwords.Allows(s.URL, s.PasswordRef),
		URL: s.URL, BindDN: s.BindDN, BaseDN: s.BaseDN, UserFilter: s.UserFilter,
		UserNameAttribute: s.UserNameAttribute, EmailAttribute: s.EmailAttribute, NameAttribute: s.NameAttribute,
		Subject: s.Subject, DisabledAttribute: s.DisabledAttribute, Groups: s.Groups, GroupBaseDN: s.GroupBaseDN,
		GroupFilter: s.GroupFilter, GroupMemberAttribute: s.GroupMemberAttribute,
		GroupMemberOfAttribute: s.GroupMemberOfAttribute, GroupNameAttribute: s.GroupNameAttribute,
		StartTLS: s.StartTLS, CAFile: "", CABundle: s.CABundle, DisabledMask: maskText(s.DisabledMask),
		DisabledValues: slices.Clone(s.DisabledValues), SubjectFailureLimit: s.SubjectFailureLimit,
		SubjectFailureLimitSource: providerLimitSource,
	}
}

// providerLimitSource is the layer of the failure limit of a stored provider: its
// own record.
const providerLimitSource = "provider"

// storedDirectory is the sign-in method of one stored LDAP provider. It reads the
// bind password at each sign-in, so a new password in a file needs no restart, and
// it keeps no password.
type storedDirectory struct {
	directories *directories
	provider    session.ProviderConfig
	settings    *directoryconf.Settings
}

// Kind implements session.PasswordMethod.
func (m *storedDirectory) Kind() session.MethodKind { return session.MethodLDAP }

// Verify implements session.PasswordMethod. A bind password that cannot be read
// and a setting that is not valid return an error that matches
// session.ErrMethodUnavailable, before any connection.
func (m *storedDirectory) Verify(
	ctx context.Context, c session.Credentials, gate session.BindGate,
) (session.Assertion, error) {
	var none session.Assertion

	method, err := m.method()
	if err != nil {
		return none, fmt.Errorf("%w: %w", session.ErrMethodUnavailable, err)
	}

	a, err := method.Verify(ctx, c, gate)
	if err != nil {
		// The Assertion of session.ErrSubjectDisabled names the person.
		return a, fmt.Errorf("stored directory: %w", err)
	}

	return a, nil
}

// method makes the LDAP method of m with the bind password of now.
func (m *storedDirectory) method() (*ldapauth.Method, error) {
	passwords := m.directories.cfg.storedLDAP.Passwords
	if passwords == nil {
		return nil, fmt.Errorf("%w: the operator sets no list with %s", errLDAPSetup, storedLDAPRefsFlag)
	}

	cfg, err := m.directories.config(&m.provider, m.settings)
	if err != nil {
		return nil, err
	}

	// Defense in depth: the create, the change and the rebind of a provider
	// compare the reference and the URL with the list too. This check stays so that
	// a row of another list, of a restore or of a direct write never sends a
	// password to another directory. It does not rely on those checks, and it takes
	// the URL that the method connects to.
	cfg.BindPassword, err = passwords.Password(cfg.URL, m.settings.PasswordRef)
	if err != nil {
		return nil, fmt.Errorf("read the bind password: %w", err)
	}

	method, err := ldapauth.NewMethod(cfg)
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", m.provider.ID, err)
	}

	return method, nil
}

// errBundle reports a certificate bundle that the server refuses.
var errBundle = errors.New("ldap.caBundle must hold only certificates in PEM, and no private key")

// bundleRoots returns the certificate authorities of the PEM text bundle.
// It refuses each other block, so that a private key never reaches the database or an answer. The error never
// holds a part of the text.
func bundleRoots(bundle string) (*x509.CertPool, error) {
	pool, rest, found := x509.NewCertPool(), []byte(bundle), 0

	for rest = bytes.TrimSpace(rest); len(rest) > 0; rest = bytes.TrimSpace(rest) {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, errBundle
		}
		var block *pem.Block

		block, rest = pem.Decode(rest)
		if block == nil || len(block.Headers) != 0 {
			return nil, errBundle
		}

		cert, err := x509.ParseCertificate(block.Bytes)
		if block.Type != "CERTIFICATE" || err != nil {
			return nil, errBundle
		}

		pool.AddCert(cert)

		found++
	}

	// The decoder skips a block that it cannot read, so count the block starts.
	if found == 0 || strings.Count(bundle, "-----BEGIN") != found {
		return nil, errBundle
	}

	return pool, nil
}
