package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Errors of the start-up checks of the serve flags. Each names the flag and
// the environment variable that fix it.
var (
	errOIDCClientID = errors.New(
		"--oidc-client-id (DUSTPAN_OIDC_CLIENT_ID) is empty: set the client ID of the application, " +
			"because --oidc-issuer is set",
	)
	errLDAPGroupBaseDN = errors.New(
		"--ldap-group-base-dn (DUSTPAN_LDAP_GROUP_BASE_DN) is empty: set it, because --ldap-groups is search",
	)
)

// checkSignInFlags refuses a sign-in setting that the server refuses later,
// before the database opens and before the secrets are read, so the error
// names the flag. A process without the api component ignores the settings,
// so it skips the check. The server keeps its own checks.
func (f *serveFlags) checkSignInFlags() error {
	// Defense in depth: check parses --components first; this parse stays so
	// that a caller of this function alone cannot skip the refusal.
	set, err := dustpan.ParseComponents(f.components)
	if err != nil {
		return refuse("components", errComponents, err)
	}

	if !set.Has(dustpan.ComponentAPI) {
		return nil
	}

	if err := f.checkStoredLDAPFlags(); err != nil {
		return err
	}

	if f.oidcIssuer != "" {
		if err := f.checkOIDCFlags(); err != nil {
			return err
		}
	}

	if strings.TrimSpace(f.ldap.url) != "" {
		return f.checkLDAPFlags()
	}

	// Defense in depth: ldapProviders refuses this too. This check stays so that
	// the start stops before the log of the settings shows a value.
	if f.ldap.partial() {
		return fmt.Errorf("%w: unset the other --ldap-* settings, or set the URL", errNoLDAPURL)
	}

	return nil
}

// checkLDAPFlags refuses an LDAP setting that is not complete or not valid.
func (f *serveFlags) checkLDAPFlags() error {
	if !session.ValidProviderID(f.ldap.providerID) {
		return refuse("ldap-provider", errProviderID, nil)
	}

	if session.ReservedProviderID(f.ldap.providerID) {
		return refuse("ldap-provider", errReservedID, nil)
	}

	if f.ldap.groups == "search" && strings.TrimSpace(f.ldap.groupBaseDN) == "" {
		return errLDAPGroupBaseDN
	}

	if err := checkLDAPSubjectFailureLimit(f.ldap.subjectFailureLimit); err != nil {
		return err
	}

	// The password is not read here, so a wrong setting is reported before a
	// missing password, and before the log of the settings shows it. The
	// provider reads the CA file again at the start.
	p, err := f.ldap.provider("", "")
	if err != nil {
		return err
	}

	if err := checkLDAPSettings(p); err != nil {
		return err
	}

	f.passed("ldap-provider", "ldap-ca-file", "ldap-allowed-ranges", "ldap-disabled-mask")

	source := cmp.Or(ldapauth.GroupSource(strings.TrimSpace(p.Groups)), ldapauth.GroupsOff)

	for field, setting := range ldapFieldSettings() {
		if ldapFieldChecked(field, source) {
			f.passed(setting.flag)
		}
	}

	return nil
}

// ldapFieldChecked reports whether ldapauth.CheckSettings reads field when the
// groups come from source. It does not read the setting of another source, so
// such a setting gets no mark.
func ldapFieldChecked(field ldapauth.Field, source ldapauth.GroupSource) bool {
	switch field {
	case ldapauth.FieldGroupBaseDN, ldapauth.FieldGroupNameAttribute:
		return source != ldapauth.GroupsOff
	case ldapauth.FieldGroupFilter, ldapauth.FieldGroupMemberAttribute:
		return source == ldapauth.GroupsSearch
	case ldapauth.FieldGroupMemberOfAttribute:
		return source == ldapauth.GroupsMemberOf
	case ldapauth.FieldURL, ldapauth.FieldBindDN, ldapauth.FieldBaseDN, ldapauth.FieldUserFilter,
		ldapauth.FieldSubject, ldapauth.FieldUserNameAttribute, ldapauth.FieldEmailAttribute,
		ldapauth.FieldNameAttribute, ldapauth.FieldDisabledAttribute, ldapauth.FieldGroups:
		return true
	default:
		// A new field gets no mark, so its value does not show.
		return false
	}
}

// checkLDAPSettings refuses a setting of p that the LDAP method refuses, with
// the name of the setting.
// Defense in depth: ldapauth.NewMethod checks each setting too. This check
// stays so that the start stops before the log of the settings shows the
// value. It does not rely on that check.
func checkLDAPSettings(p dustpan.LDAPProvider) error {
	var cfg ldapauth.Config

	cfg.URL, cfg.StartTLS = p.URL, p.StartTLS
	cfg.BindDN, cfg.BaseDN, cfg.UserFilter = p.BindDN, p.BaseDN, p.UserFilter
	cfg.UserNameAttribute, cfg.EmailAttribute, cfg.NameAttribute = p.UserNameAttribute, p.EmailAttribute, p.NameAttribute
	cfg.Subject = ldapauth.SubjectKind(cmp.Or(p.Subject, string(ldapauth.SubjectEntryUUID)))
	cfg.Disabled = ldapauth.Disabled{Attribute: p.DisabledAttribute, Values: p.DisabledValues, Mask: p.DisabledMask}
	cfg.Groups = ldapauth.Groups{
		Source: ldapauth.GroupsOff, BaseDN: p.GroupBaseDN, Filter: p.GroupFilter,
		MemberAttribute: p.GroupMemberAttribute, MemberOfAttribute: p.GroupMemberOfAttribute,
		NameAttribute: p.GroupNameAttribute,
	}

	if strings.TrimSpace(p.Groups) != "" {
		cfg.Groups.Source = ldapauth.GroupSource(p.Groups)
	}

	err := ldapauth.CheckSettings(cfg)
	if err == nil {
		return nil
	}

	field, ok := errors.AsType[*ldapauth.FieldError](err)
	if !ok {
		return fmt.Errorf("check the --ldap-* settings: %w", err)
	}

	setting, ok := ldapFieldSettings()[field.Field]
	if !ok {
		return fmt.Errorf("check the --ldap-* settings: %w", err)
	}

	return refuse(setting.flag, setting.reason, err)
}

// ldapFieldSetting is the flag of a field of the LDAP method, and what to set.
type ldapFieldSetting struct {
	flag   string
	reason cli.ReasonError
}

// ldapFieldSettings answers the setting of each field that
// ldapauth.CheckSettings checks.
func ldapFieldSettings() map[ldapauth.Field]ldapFieldSetting {
	return map[ldapauth.Field]ldapFieldSetting{
		ldapauth.FieldBindDN:                 {"ldap-bind-dn", errLDAPDN},
		ldapauth.FieldBaseDN:                 {"ldap-base-dn", errLDAPDN},
		ldapauth.FieldGroupBaseDN:            {"ldap-group-base-dn", errLDAPDN},
		ldapauth.FieldUserFilter:             {"ldap-user-filter", errLDAPUserFilter},
		ldapauth.FieldGroupFilter:            {"ldap-group-filter", errLDAPGroupFilter},
		ldapauth.FieldSubject:                {"ldap-subject", errLDAPSubject},
		ldapauth.FieldUserNameAttribute:      {"ldap-user-name-attribute", errLDAPAttribute},
		ldapauth.FieldEmailAttribute:         {"ldap-email-attribute", errLDAPAttribute},
		ldapauth.FieldNameAttribute:          {"ldap-name-attribute", errLDAPAttribute},
		ldapauth.FieldDisabledAttribute:      {"ldap-disabled-attribute", errLDAPDisabled},
		ldapauth.FieldGroups:                 {"ldap-groups", errLDAPGroups},
		ldapauth.FieldGroupMemberAttribute:   {"ldap-group-member-attribute", errLDAPAttribute},
		ldapauth.FieldGroupMemberOfAttribute: {"ldap-group-member-of-attribute", errLDAPAttribute},
		ldapauth.FieldGroupNameAttribute:     {"ldap-group-name-attribute", errLDAPAttribute},
		ldapauth.FieldURL:                    {"ldap-url", errLDAPURL},
	}
}

// checkOIDCFlags refuses an OpenID Connect setting that is not complete.
func (f *serveFlags) checkOIDCFlags() error {
	if !session.ValidProviderID(f.oidcProvider) {
		return refuse("oidc-provider", errProviderID, nil)
	}

	if session.ReservedProviderID(f.oidcProvider) {
		return refuse("oidc-provider", errReservedID, nil)
	}

	if f.oidcClientID == "" {
		return errOIDCClientID
	}

	// The issuer is never printed, not even in part: it may hold a user name,
	// a password, a query or a fragment with a secret. The text of
	// session.ErrIssuer names the rule and holds no issuer.
	if issuerErr := session.CheckIssuer(f.oidcIssuer); issuerErr != nil {
		return refuse("oidc-issuer", errOIDCIssuer, issuerErr)
	}

	f.passed("oidc-provider")

	return nil
}

// checkOriginFlags refuses an --allowed-origins item that the server refuses.
func (f *serveFlags) checkOriginFlags() error {
	for i, o := range splitList(f.origins) {
		if !dustpan.ValidAllowedOrigin(o) {
			return refuse("allowed-origins", errAllowedOrigin, nil).Item(i + 1)
		}
	}

	f.passed("allowed-origins")

	return nil
}

// checkPaths runs the checks of the paths that the start opens and the log of
// the settings shows.
func (f *serveFlags) checkPaths() error {
	if err := f.checkSecretFiles(); err != nil {
		return err
	}

	return f.checkConsoleDir()
}

// checkConsoleDir refuses a --console-dir that the server cannot serve, before
// the log of the settings shows the path. A process without the api component
// does not open it: its log shows the path as set.
//
// Defense in depth: the server opens the directory again when it starts and hides
// the path in its error. This check does not rely on that.
func (f *serveFlags) checkConsoleDir() error {
	if f.runsNoAPI() || f.consoleDir == "" {
		return nil
	}

	if err := openConsoleDir(f.consoleDir); err != nil {
		return refuse("console-dir", errConsoleDir, err)
	}

	f.passed("console-dir")

	return nil
}

// openConsoleDir opens the directory at path and its index.html as the server
// does, and closes the directory.
func openConsoleDir(path string) error {
	root, err := os.OpenRoot(path)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}

	if _, err := root.Stat("index.html"); err != nil {
		return errors.Join(fmt.Errorf("find index.html: %w", err), root.Close())
	}

	if err := root.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}

	return nil
}

// checkConsoleFlags refuses a header of the console that is not printable
// ASCII. It marks each other header only when it has a known form: a value of
// another form starts as before, and the log shows it as set. --console-csp has
// no known form, and its declaration is its check.
//
// Defense in depth: the server refuses the same header when it starts. This
// check stays so that the value does not go in the log of the settings, and it
// does not rely on the server.
//
// A process without the api component does not use the headers. It starts, and
// its log shows them as set.
func (f *serveFlags) checkConsoleFlags() error {
	if f.runsNoAPI() {
		return nil
	}

	for _, item := range []struct{ flag, value string }{
		{"console-content-type-options", f.consoleContentTypeOptions},
		{"console-frame-options", f.consoleFrameOptions},
		{"console-csp", f.consoleCSP},
		{"console-hsts", f.consoleHSTS},
	} {
		if strings.ContainsFunc(item.value, func(r rune) bool { return r < ' ' || r > '~' }) {
			return refuse(item.flag, errConsoleHeader, nil)
		}

		if knownHeader(item.flag, item.value) {
			f.passed(item.flag)
		}
	}

	return nil
}

// knownHeader reports whether value is a known value of the header of the setting
// name, or turns the header off. A browser reads the words without case.
func knownHeader(name, value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == dustpan.ConsoleHeaderOff {
		return true
	}

	switch name {
	case "console-content-type-options":
		return value == "nosniff"
	case "console-frame-options":
		return value == "deny" || value == "sameorigin"
	case "console-hsts":
		return knownHSTS(value)
	default:
		return false
	}
}

// maxAgeDigits is the most digits of a known max-age: more than 300 years.
const maxAgeDigits = 10

// knownHSTS reports whether value, in lower case, is max-age=<digits> with none,
// one or both of includeSubDomains and preload after it.
func knownHSTS(value string) bool {
	age, rest, _ := strings.Cut(value, ";")

	digits, ok := strings.CutPrefix(strings.TrimSpace(age), "max-age=")
	if !ok || digits == "" || len(digits) > maxAgeDigits || strings.Trim(digits, "0123456789") != "" {
		return false
	}

	for directive := range strings.SplitSeq(rest, ";") {
		if d := strings.TrimSpace(directive); d != "" && d != "includesubdomains" && d != "preload" {
			return false
		}
	}

	return true
}

// knownRegion reports whether value has the form of an S3 region: letters, digits
// and hyphens. The S3 service defines the names, so there is no list of them.
func knownRegion(value string) bool {
	return !strings.ContainsFunc(strings.TrimSpace(value), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-'
	})
}

// runsNoAPI reports whether the process runs components and the api component is
// not one of them. Before check reads the components, it answers false, so that
// each check runs.
func (f *serveFlags) runsNoAPI() bool {
	return len(f.selected) > 0 && !slices.Contains(f.selected, cli.ComponentAPI)
}

// checkStorageFlags refuses a blob store, a backup target, an S3 endpoint and a
// port list of the wrong form.
//
// Defense in depth: the open of each store and the options of the server parse
// the same values again. This check stays so that a bad value stops the start
// and the reload before a log line shows it, and it does not rely on them.
func (f *serveFlags) checkStorageFlags() error {
	if err := checkS3Endpoint(f.s3Endpoint); err != nil {
		return err
	}

	switch store := strings.TrimSpace(f.blobStore); store {
	case "", "fs":
	default:
		if _, _, err := parseS3Target(store, refuse("blob-store", errBlobStore, nil)); err != nil {
			return err
		}
	}

	target := strings.TrimSpace(f.backupTarget)
	if dir, ok := strings.CutPrefix(target, "dir:"); target != "" && (!ok || strings.TrimSpace(dir) == "") {
		if _, _, err := parseS3Target(target, refuse("backup-target", errBackupTarget, nil)); err != nil {
			return err
		}
	}

	if _, err := f.sinkPorts(); err != nil {
		return err
	}

	// Another region starts as before, and the log shows it as set.
	if knownRegion(f.s3Region) {
		f.passed("s3-region")
	}

	f.passed("s3-endpoint", "blob-store", "backup-target", "destination-ports")

	return nil
}

// checkSecretFiles refuses a setting that names a key file or a token file that
// the start reads and that cannot be found. It marks the path of each file that
// exists, so that the log can show it.
//
// A direct variable, for example DUSTPAN_ADMIN_TOKEN, wins over the file of its
// _FILE form. The start does not read that file, so it does not have to exist,
// and the log shows the path as set. The start reads the file of a sign-in method
// or of a sink only when that is on, so a path to no file gets no mark, and the
// read refuses it when it comes.
//
// Defense in depth: the start reads each file later and refuses it there. This
// check stays so that the start stops before it opens the store.
func (f *serveFlags) checkSecretFiles() error {
	lookup := cli.LayeredLookup(f.lookup, f.file)

	for i := range f.resolved {
		s := f.resolved[i].Setting

		env, isFile := strings.CutSuffix(s.Env, "_FILE")
		if !isFile || s.Sensitive || s.Flag == "ldap-ca-file" {
			continue
		}

		path := map[string]string{
			"key-encryption-key-file": f.keyFile, "audit-signing-key-file": f.auditSigningKeyFile,
			"audit-verify-keys-file": f.auditVerifyKeysFile,
		}[s.Flag]
		if s.Flag == "" {
			path, _ = lookup(s.Env)
		}

		path = strings.TrimSpace(path)
		if path == "" || cli.ByEnv(env) != nil && hasValue(lookup, env) {
			continue
		}

		name := cmp.Or(s.Flag, s.Env)

		_, err := os.Stat(path)
		if err == nil {
			f.passed(name)
		} else if s.Flag != "" || s.Env == adminTokenFileEnvVar {
			return refuse(name, cli.ErrFileRead, err)
		}
	}

	return nil
}

// checkTLSFiles refuses a --tls-cert or --tls-key file that cannot be found or
// read, before the database opens.
func (f *serveFlags) checkTLSFiles() error {
	for _, item := range []struct{ flag, path string }{{"tls-cert", f.tlsCert}, {"tls-key", f.tlsKey}} {
		if item.path == "" {
			continue
		}

		if err := openAndClose(item.path); err != nil {
			return refuse(item.flag, errTLSFile, err)
		}

		f.passed(item.flag)
	}

	return nil
}

// checkFlagValues runs the checks of the sign-in settings, the allowed origins
// and the trusted proxies.
func (f *serveFlags) checkFlagValues() error {
	if err := f.checkSignInFlags(); err != nil {
		return err
	}

	if err := f.checkOriginFlags(); err != nil {
		return err
	}

	if err := f.checkConsoleFlags(); err != nil {
		return err
	}

	if err := f.checkTLS12Flags(); err != nil {
		return err
	}

	if err := checkProxyFlags(f.trustedProxies, f.trustedProxyHeader); err != nil {
		return err
	}

	f.passed("trusted-proxies", "trusted-proxy-header")

	return nil
}

// checkTLS12Flags refuses a --tls12-destinations key that the TLS version policy
// refuses, before the listener opens.
func (f *serveFlags) checkTLS12Flags() error {
	if _, err := f.buildTLSPolicy(); err != nil {
		return err
	}

	f.passed("tls12-destinations")

	return nil
}

// buildTLSPolicy builds the TLS version policy from --allow-tls12 and
// --tls12-destinations. An error names the setting and the position of the item.
func (f *serveFlags) buildTLSPolicy() (tlspolicy.Policy, error) {
	return buildTLSPolicy(f.allowTLS12, f.tls12Destinations)
}

// buildTLSPolicy builds the TLS version policy of a command that opens the
// store from the values of --allow-tls12 and --tls12-destinations. serve and
// host create-temp-admin use it, so both apply the same rule to the database.
func buildTLSPolicy(allowTLS12 bool, tls12Destinations string) (tlspolicy.Policy, error) {
	items := splitList(tls12Destinations)

	policy, err := tlspolicy.New(allowTLS12, items)
	if err != nil {
		return tlspolicy.Policy{}, refuseItem("tls12-destinations", errTLS12Destinations, err, items,
			func(item string) bool {
				_, itemErr := tlspolicy.New(allowTLS12, []string{item})

				return itemErr == nil
			})
	}

	return policy, nil
}

// openAndClose opens the file at path for reading and closes it, so that the
// check proves that the server can read the file, not only that it exists. It
// opens the directory of the file as a root and the file inside it, so a link
// in the name cannot leave that directory.
func openAndClose(path string) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}

	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return errors.Join(fmt.Errorf("open: %w", err), root.Close())
	}

	return errors.Join(f.Close(), root.Close())
}
