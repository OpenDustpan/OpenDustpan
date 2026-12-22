package main

import (
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/session"
)

// Variables of the password of the service account of the LDAP sign-in. A
// flag shows in process listings, so the password has no flag and no file
// key. They hold the names of the variables, not a value.
const (
	ldapBindEnvVar     = "DUSTPAN_LDAP_BIND_PASSWORD"
	ldapBindFileEnvVar = "DUSTPAN_LDAP_BIND_PASSWORD_FILE"
)

// Errors of the LDAP sign-in settings.
var (
	errNoLDAPPassword = errors.New("the LDAP sign-in needs the password of the service account")
	errNoLDAPURL      = errors.New("an LDAP setting needs --ldap-url")
)

// ldapFlags are the settings of the LDAP sign-in provider.
type ldapFlags struct {
	url                    string
	providerID             string
	displayName            string
	caFile                 string
	allowedRanges          string
	bindDN                 string
	baseDN                 string
	userFilter             string
	userNameAttribute      string
	emailAttribute         string
	nameAttribute          string
	subject                string
	disabledAttribute      string
	disabledMask           string
	disabledValues         string
	groups                 string
	groupBaseDN            string
	groupFilter            string
	groupMemberAttribute   string
	groupMemberOfAttribute string
	groupNameAttribute     string
	subjectFailureLimit    int64
	startTLS               bool
	noAutoCreate           bool
	// subjectFailureLimitSet reports that a flag, variable or file sets the
	// limit, so that an LDAP setting with no URL fails the start.
	subjectFailureLimitSet bool
}

// register binds the LDAP flags of fs to l. It returns the error of each bool
// variable that holds a value that is not a bool.
func (l *ldapFlags) register(fs *flag.FlagSet) error {
	for _, s := range []struct {
		flag string
		into *string
	}{
		{"ldap-url", &l.url},
		{"ldap-provider", &l.providerID},
		{"ldap-display-name", &l.displayName},
		{"ldap-ca-file", &l.caFile},
		{"ldap-allowed-ranges", &l.allowedRanges},
		{"ldap-bind-dn", &l.bindDN},
		{"ldap-base-dn", &l.baseDN},
		{"ldap-user-filter", &l.userFilter},
		{"ldap-user-name-attribute", &l.userNameAttribute},
		{"ldap-email-attribute", &l.emailAttribute},
		{"ldap-name-attribute", &l.nameAttribute},
		{"ldap-subject", &l.subject},
		{"ldap-disabled-attribute", &l.disabledAttribute},
		{"ldap-disabled-mask", &l.disabledMask},
		{"ldap-disabled-values", &l.disabledValues},
		{"ldap-groups", &l.groups},
		{"ldap-group-base-dn", &l.groupBaseDN},
		{"ldap-group-filter", &l.groupFilter},
		{"ldap-group-member-attribute", &l.groupMemberAttribute},
		{"ldap-group-member-of-attribute", &l.groupMemberOfAttribute},
		{"ldap-group-name-attribute", &l.groupNameAttribute},
	} {
		cli.ByFlag(s.flag).String(fs, s.into)
	}

	startTLSErr := cli.ByFlag("ldap-start-tls").Bool(fs, &l.startTLS)
	noAutoCreateErr := cli.ByFlag("ldap-no-auto-create").Bool(fs, &l.noAutoCreate)
	cli.ByFlag(ldapSubjectFailureLimitFlag).Int64(fs, &l.subjectFailureLimit)

	return errors.Join(startTLSErr, noAutoCreateErr)
}

// partial reports whether l sets a setting of a provider with no URL. The
// subject and the groups have defaults, so they do not count.
func (l *ldapFlags) partial() bool {
	for _, v := range []string{
		l.providerID, l.displayName, l.caFile, l.allowedRanges, l.bindDN, l.baseDN, l.userFilter, l.userNameAttribute,
		l.emailAttribute, l.nameAttribute, l.disabledAttribute, l.disabledMask, l.disabledValues, l.groupBaseDN,
		l.groupFilter, l.groupMemberAttribute, l.groupMemberOfAttribute, l.groupNameAttribute,
	} {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}

	return l.startTLS || l.noAutoCreate || l.subjectFailureLimitSet
}

// ldapOptions returns the LDAP sign-in option of the serve flags: one provider
// when --ldap-url is set, else none. A process without the api component gets
// none and does not read the password. The password comes only from
// DUSTPAN_LDAP_BIND_PASSWORD or the file of DUSTPAN_LDAP_BIND_PASSWORD_FILE.
// getenv reads the variables of the process and unsetenv clears the password
// variable after the read, so a child process does not inherit it. The server
// checks every other setting when it starts.
func (f *serveFlags) ldapOptions(
	getenv func(string) (string, bool), unsetenv func(string) error,
) ([]dustpan.Option, error) {
	providers, err := f.ldapProviders(getenv, unsetenv)
	if err != nil {
		return nil, err
	}

	opts := make([]dustpan.Option, 0, len(providers))
	for i := range providers {
		opts = append(opts, dustpan.WithLDAPProvider(providers[i]))
	}

	if len(opts) == 0 {
		return nil, nil
	}

	return opts, nil
}

// ldapProviders returns the LDAP providers of the serve flags for
// ldapOptions: one provider when --ldap-url is set, else none. The tests
// read the bind password of the provider through it.
func (f *serveFlags) ldapProviders(
	getenv func(string) (string, bool), unsetenv func(string) error,
) ([]dustpan.LDAPProvider, error) {
	set, err := dustpan.ParseComponents(f.components)
	if err != nil {
		return nil, refuse("components", errComponents, err)
	}

	if !set.Has(dustpan.ComponentAPI) {
		return nil, nil
	}

	l := &f.ldap

	source, limitSet := ldapSubjectFailureLimitSource(f.resolved)
	l.subjectFailureLimitSet = limitSet

	if strings.TrimSpace(l.url) == "" {
		if l.partial() {
			return nil, fmt.Errorf("%w: unset the other --ldap-* settings, or set the URL", errNoLDAPURL)
		}

		return nil, nil
	}

	if limitErr := checkLDAPSubjectFailureLimit(l.subjectFailureLimit); limitErr != nil {
		return nil, limitErr
	}

	password, err := secretFrom(getenv, ldapBindEnvVar, ldapBindFileEnvVar, errNoLDAPPassword)
	if err != nil {
		return nil, err
	}

	if _, inVar := getenv(ldapBindEnvVar); inVar {
		if unsetErr := unsetenv(ldapBindEnvVar); unsetErr != nil {
			return nil, fmt.Errorf("%s: clear variable: %w", ldapBindEnvVar, unsetErr)
		}
	}

	p, err := l.provider(string(password), source)
	if err != nil {
		return nil, err
	}

	return []dustpan.LDAPProvider{p}, nil
}

// ldapValues are the parsed values of the LDAP settings that have a form of
// their own.
type ldapValues struct {
	mask   uint64
	ranges []netip.Prefix
}

// parsed checks the mask, the subject and the address ranges of l and answers
// their values. It needs no password.
func (l *ldapFlags) parsed() (ldapValues, error) {
	var out ldapValues

	if text := strings.TrimSpace(l.disabledMask); text != "" {
		mask, err := strconv.ParseUint(text, 10, 64)
		if err != nil || mask == 0 {
			return ldapValues{}, refuse("ldap-disabled-mask", errLDAPMask, nil)
		}

		out.mask = mask
	}

	if err := l.checkSubject(); err != nil {
		return ldapValues{}, err
	}

	ranges, err := parseRanges("ldap-allowed-ranges", l.allowedRanges)
	if err != nil {
		return ldapValues{}, err
	}

	out.ranges = ranges

	return out, nil
}

// provider returns the provider of l with the password of the service account
// and the layer that sets the lockout limit.
func (l *ldapFlags) provider(password, limitSource string) (dustpan.LDAPProvider, error) {
	var (
		none  dustpan.LDAPProvider
		roots *x509.CertPool
	)

	values, err := l.parsed()
	if err != nil {
		return none, err
	}

	// No CA file means the system roots: a nil pool.
	if strings.TrimSpace(l.caFile) != "" {
		if roots, err = ldapRoots(l.caFile); err != nil {
			return none, err
		}
	}

	return dustpan.LDAPProvider{
		RootCAs:                   roots,
		CAFile:                    strings.TrimSpace(l.caFile),
		AllowedRanges:             values.ranges,
		ID:                        l.providerID,
		DisplayName:               l.displayName,
		URL:                       strings.TrimSpace(l.url),
		BindDN:                    l.bindDN,
		BindPassword:              session.NewPassword(password),
		BaseDN:                    l.baseDN,
		UserFilter:                l.userFilter,
		UserNameAttribute:         l.userNameAttribute,
		EmailAttribute:            l.emailAttribute,
		NameAttribute:             l.nameAttribute,
		Subject:                   l.subject,
		DisabledAttribute:         l.disabledAttribute,
		Groups:                    l.groups,
		GroupBaseDN:               l.groupBaseDN,
		GroupFilter:               l.groupFilter,
		GroupMemberAttribute:      l.groupMemberAttribute,
		GroupMemberOfAttribute:    l.groupMemberOfAttribute,
		GroupNameAttribute:        l.groupNameAttribute,
		DisabledValues:            splitList(l.disabledValues),
		DisabledMask:              values.mask,
		StartTLS:                  l.startTLS,
		AutoCreate:                !l.noAutoCreate,
		SubjectFailureLimit:       int(l.subjectFailureLimit),
		SubjectFailureLimitSource: limitSource,
	}, nil
}

// checkSubject refuses a subject attribute that is not entryUUID or
// objectGUID.
func (l *ldapFlags) checkSubject() error {
	// Defense in depth: NewServer and ldapauth.NewMethod check the subject
	// attribute too. This check stays so that the start stops at the flag,
	// with the name of the flag. It does not rely on those checks.
	if l.subject == "" {
		return nil
	}

	// Refuse a space around the name. Do not trim it: the allowlist check
	// runs on the exact value.
	if l.subject != strings.TrimSpace(l.subject) {
		return refuse("ldap-subject", errLDAPSubjectSpace, ldapauth.ErrSubjectAttribute)
	}

	taken := []string{l.userNameAttribute, l.emailAttribute, l.nameAttribute}
	if _, err := ldapauth.ParseSubject(l.subject, taken...); err != nil {
		return refuse("ldap-subject", errLDAPSubject, err)
	}

	return nil
}

// ldapRoots returns the certificate authorities of the file path. It opens
// the directory of the file as a root and reads the file inside it, so a link
// in the name cannot leave that directory. A file that cannot be read or that
// holds no PEM certificate fails the start.
func ldapRoots(path string) (*x509.CertPool, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, refuse("ldap-ca-file", errTLSFile, err)
	}

	pem, err := root.ReadFile(filepath.Base(path))
	if closeErr := root.Close(); err == nil && closeErr != nil {
		err = closeErr
	}

	if err != nil {
		return nil, refuse("ldap-ca-file", errTLSFile, err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, refuse("ldap-ca-file", errNoPEM, errNoCertificates)
	}

	return pool, nil
}

// unwrapPathError returns the cause of a path error. The path error holds
// only the last element of the path, and the caller names the whole path.
func unwrapPathError(err error) error {
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		return pathErr.Err
	}

	return err
}
