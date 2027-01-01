package main

import (
	"slices"

	"opendustpan.org/opendustpan/internal/cli"
)

// The reasons for a value of a serve setting that serve refuses. Each one says
// what to set. The error of a refused value is a cli.RefusalError: it names the
// setting, the source and the reason, never the value.
const (
	errInstallationName = cli.ReasonError(
		"use 1 to 100 letters, digits, '-', '_' and '.', and do not start with '.' or '-'",
	)
	errInstanceName = cli.ReasonError(
		"use 1 to 64 lowercase letters, digits, '.' and '-', start and end with a letter " +
			"or a digit, and do not start with 'ins-'",
	)
	errPublicURL = cli.ReasonError("use an absolute http or https URL with a host, no query and no fragment, " +
		"for example https://dustpan.example.com")
	errComponents = cli.ReasonError("the valid components are all, api and worker, separated by commas")
	errAuditChain = cli.ReasonError("use on or off")
	errLogLevel   = cli.ReasonError("use debug, info, warn or error")
	errLogFormat  = cli.ReasonError("use json or text")
	errRetention  = cli.ReasonError("use a duration of at least 1h, for example 720h")
	errRanges     = cli.ReasonError(
		"use CIDRs, for example 10.20.0.0/16. A range that is too wide, and one that starts in a " +
			"loopback, link-local or metadata address, is refused",
	)
	errNetworks = cli.ReasonError(
		"use entries of the form <CIDR range or host:port>=<namespace IDs or *>, joined with a " +
			"semicolon, for example vault.internal:8200=ns-a1b2",
	)
	errCACertificates = cli.ReasonError("use the base64 text of a PEM bundle of CA certificates")
	errProxies        = cli.ReasonError(
		"use CIDRs with no host bits, or IP addresses. A range that covers every address is refused",
	)
	errProxyHeader = cli.ReasonError("use x-forwarded-for or forwarded")
	errProviderID  = cli.ReasonError("use 1 to 32 lower-case letters, digits and '-', and start with a letter")
	errReservedID  = cli.ReasonError("the ID is reserved: use another ID")
	errOIDCIssuer  = cli.ReasonError("use the https URL of the issuer, or http for a loopback host, with no user " +
		"information, query or fragment")
	errAllowedOrigin = cli.ReasonError("use http:// or https:// with a host and an optional port, in lower case, " +
		"with no path, query or fragment, for example https://console.example.com")
	errTLSFile           = cli.ReasonError("the TLS file cannot be found or read: set the path of a readable PEM file")
	errTLS12Destinations = cli.ReasonError(
		"use exact host:port keys, for example ldap.example.com:636, each one time, " +
			"with no wildcard and no CIDR",
	)
	errConsoleDir = cli.ReasonError("the program cannot open the directory of the console, or it has no index.html: " +
		"set the path of the directory that holds a built console")
	errConsoleHeader = cli.ReasonError("use printable ASCII only, with no line break")
	errBackupTarget  = cli.ReasonError("use dir:/path or s3://<bucket>[/<prefix>]")
	errBlobStore     = cli.ReasonError("use fs or s3://<bucket>[/<prefix>]")
	errS3Endpoint    = cli.ReasonError(
		"use an http or https URL with a host, and no user information, query or fragment",
	)
	errDirectory = cli.ReasonError("the program cannot make or open the directory: set a path that it can write to")

	errDestinationPorts = cli.ReasonError("each item is a port number from 1 to 65535")
	errLDAPMask         = cli.ReasonError("use an unsigned decimal number that is not 0")
	errLDAPSubject      = cli.ReasonError(
		"use entryUUID or objectGUID, with no space, and not the attribute of the user name, " +
			"the email or the display name",
	)
	errNoPEM = cli.ReasonError("the file holds no PEM certificate")
	// errFileTooLarge names secretfile.MaxBytes.
	errFileTooLarge   = cli.ReasonError("the secret file is too large: it can hold 65536 bytes")
	errFileNotRegular = cli.ReasonError("the secret file is not a regular file")
	// errKeyEncryption is a key-encryption key of the wrong form.
	errKeyEncryption = cli.ReasonError("the key is not the base64 text of 32 bytes. To make a key file, run: " +
		"opendustpan key generate --out <path>")
	errLDAPURL        = cli.ReasonError("use ldaps://<host>[:<port>], or ldap://<host>[:<port>] with --ldap-start-tls")
	errLDAPDN         = cli.ReasonError("set a distinguished name, for example ou=people,dc=example,dc=com")
	errLDAPUserFilter = cli.ReasonError(
		"the filter must be an LDAP filter that holds {user}, for example (uid={user})",
	)
	errLDAPGroupFilter = cli.ReasonError("set an LDAP filter, for example (objectClass=groupOfNames)")
	errLDAPAttribute   = cli.ReasonError("set the name of an LDAP attribute, for example cn")
	errLDAPDisabled    = cli.ReasonError("set the name of an LDAP attribute, and with it --ldap-disabled-mask or " +
		"--ldap-disabled-values")
	errLDAPGroups     = cli.ReasonError("use off, search or memberOf")
	errStoredLDAPRefs = cli.ReasonError("use <directory URL>=<reference> entries, with a reference " +
		"env:DUSTPAN_LDAP_PASSWORD_<NAME> or file:<absolute path>")
	errBrandingPreset = cli.ReasonError("use lower-case letters, digits and hyphens, at most 32 characters")
	errIssuerBaseURL  = cli.ReasonError(
		"use an absolute https URL with a host, and no user information, query, fragment or " +
			"trailing slash",
	)
	errSQLitePathURL = cli.ReasonError("the text after sqlite: is a URL. Write the path of a file, " +
		"for example sqlite:/var/lib/opendustpan/dustpan.db, or remove sqlite: before a PostgreSQL URL")
	errSQLiteInUse    = cli.ReasonError("another process holds the SQLite database file. Stop the server that uses it")
	errSQLiteFileMode = cli.ReasonError("the database file and its -wal and -shm files must be regular files with " +
		"one link, and with no access for the group or others: run chmod 600 on each one, or change the mount " +
		"permissions of the volume (Docker or Kubernetes)")
	errSQLiteOpen = cli.ReasonError("the program cannot open the database file. Set the path of a database file of " +
		"opendustpan, in a directory that exists and that the program can write to")

	errUnknownBackend   = cli.ReasonError("it must start with sqlite: or postgres://")
	errLDAPSubjectSpace = cli.ReasonError("the name has a space at its start or its end: use entryUUID or objectGUID")
	errKeyBase64        = cli.ReasonError("the key is not valid base64")
	errKeyInvalid       = cli.ReasonError("the key does not have the right size")
	errKeyFileLine      = cli.ReasonError("the file has a line that is not a base64 Ed25519 public key")

	errSinkKind = cli.ReasonError("the sink has an unknown kind: use file:<path>, syslog+udp://, syslog+tcp:// or " +
		"syslog+tls:// with <host>:<port>, webhook:<https URL>, otlp:<https URL> or blob:<prefix>")
	errSinkFile = cli.ReasonError("the program cannot open the file of a file: sink")
	errSinkURL  = cli.ReasonError(
		"the URL of a webhook: or otlp: sink is refused: use an https URL with no user information " +
			"and no fragment, and set the allowed ranges for a host in a private network",
	)
	errSinkSyslog = cli.ReasonError(
		"a syslog sink needs <host>:<port>, a facility from 0 to 23 and a max-size in its range",
	)
	errSinkCAFile = cli.ReasonError("the ca-file of a syslog sink cannot be read or holds no PEM certificate")
	errSinkPrefix = cli.ReasonError("the prefix of a blob: sink is not valid. The prefixes namespaces, pulumi and " +
		"audit-checkpoints belong to the server")
	errSinkNoBlob = cli.ReasonError("this setting has no blob store: use file, syslog, webhook or otlp")
	errSinkSecret = cli.ReasonError("the secret variables of the sink are not valid")
	errSinkTwice  = cli.ReasonError("two log sinks have the same name: give each a name, for example app=file:<path>")
)

// refuse answers the refusal of the setting name, a flag or a variable. The
// source is not known here: nameSource adds it.
func refuse(name string, reason cli.ReasonError, cause error) *cli.RefusalError {
	setting := cli.ByEnv(name)
	if setting == nil {
		setting = cli.ByFlag(name)
	}

	return setting.Refuse(cli.SourceDefault, reason, cause)
}

// refuseItem is refuse for the first item of a list that valid refuses. When
// valid accepts each item alone, the refusal names no item.
func refuseItem(name string, reason cli.ReasonError, cause error, items []string, valid func(item string) bool) error {
	bad := slices.IndexFunc(items, func(item string) bool { return !valid(item) })

	return refuse(name, reason, cause).Item(bad + 1)
}

// nameSource gives each refusal in err the source of its value.
func (f *serveFlags) nameSource(err error) error {
	return cli.NameSource(err, func(s *cli.Setting) cli.Source {
		if s.Flag != "" {
			return cli.ResolvedSource(f.resolved, s.Flag)
		}

		return cli.ResolvedSource(f.resolved, s.Env)
	})
}
