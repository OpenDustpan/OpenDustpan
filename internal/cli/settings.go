package cli

import (
	"strconv"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/setting"
)

// retentionDefault is the default of the retention settings: 400 days. A
// test proves it equals history.DefaultRetention.
const retentionDefault = "9600h"

// unsafeAllowDevBackupsFlag is the flag that lets a production installation
// restore a backup of a dev installation. The name says that the choice is
// unsafe. The flag has no variable and no configuration file key.
const unsafeAllowDevBackupsFlag = "unsafe-allow-restoring-dev-installation-backups-into-production"

// UnsafeAllowDevBackupsFlag is the name of the flag that lets a production
// installation restore a backup of a dev installation.
const UnsafeAllowDevBackupsFlag = unsafeAllowDevBackupsFlag

// defaultFalse is the default of the bool declarations: no opt-in without
// an explicit flag or variable.
const defaultFalse = "false"

// referenceNone marks a reference default of no value: the setting stays
// empty unless the operator sets it.
const referenceNone = "(none)"

// stringSetting declares a string setting: the flag, the variable, the
// default, the --help text and the reference default.
func stringSetting(flag, env, def, help, reference string) *Setting {
	return &Setting{
		Flag:                 flag,
		Env:                  env,
		Default:              def,
		Help:                 help,
		Reference:            reference,
		Doc:                  "",
		File:                 "",
		Kind:                 KindString,
		Sensitive:            false,
		FreeText:             "",
		UnknownForm:          "",
		URL:                  false,
		StaticCredentialHost: false,
		StepInput:            false,

		NoPasswordInFile: false,
		ReducesSecurity:  false,
		FilePath:         false,
	}
}

// boolSetting declares a bool setting: the flag, the variable, the --help
// text and the reference default. The default is always false: no opt-in
// without an explicit flag or variable.
func boolSetting(flag, env, help, reference string) *Setting {
	return &Setting{
		Flag:                 flag,
		Env:                  env,
		Default:              defaultFalse,
		Help:                 help,
		Reference:            reference,
		Doc:                  "",
		File:                 "",
		Kind:                 KindBool,
		Sensitive:            false,
		FreeText:             "",
		UnknownForm:          "",
		URL:                  false,
		StaticCredentialHost: false,
		StepInput:            false,

		NoPasswordInFile: false,
		ReducesSecurity:  false,
		FilePath:         false,
	}
}

// intSetting declares an int64 setting in decimal: the flag, the variable,
// the default, the --help text and the reference default.
func intSetting(flag, env, def, help, reference string) *Setting {
	return &Setting{
		Flag:                 flag,
		Env:                  env,
		Default:              def,
		Help:                 help,
		Reference:            reference,
		Doc:                  "",
		File:                 "",
		Kind:                 KindInt,
		Sensitive:            false,
		FreeText:             "",
		UnknownForm:          "",
		URL:                  false,
		StaticCredentialHost: false,
		StepInput:            false,

		NoPasswordInFile: false,
		ReducesSecurity:  false,
		FilePath:         false,
	}
}

// envSetting declares a setting with no flag: the variable and its
// reference description. Flags show in process listings, so tokens and keys
// never get one.
func envSetting(env, doc string) *Setting {
	return &Setting{
		Flag:                 "",
		Env:                  env,
		Default:              "",
		Help:                 "",
		Reference:            "",
		Doc:                  doc,
		File:                 "",
		Kind:                 KindString,
		Sensitive:            false,
		FreeText:             "",
		UnknownForm:          "",
		URL:                  false,
		StaticCredentialHost: false,
		StepInput:            false,

		NoPasswordInFile: false,
		ReducesSecurity:  false,
		FilePath:         false,
	}
}

// Settings holds one declaration for each setting of the binary: the flag,
// the environment variable, the default and the help. The same declaration
// registers the flag, prints --help and generates the settings reference,
// so the three never drift. A flag wins over its variable.
//
// Three flags share one declaration across commands with one help text that
// covers each use: --listen and --tls-cert (serve and health) and --backup
// (backup check and restore). Every other flag keeps the help text it had
// before the table.
//
//nolint:gochecknoglobals // The table is the single declaration list the issue orders; callers never mutate it.
var Settings = []*Setting{
	stringSetting("tool", "", "", "the tool code: pulumi or opentofu", referenceNone),
	stringSetting("project", "", "", "the Pulumi project pattern. Use * for OpenTofu", referenceNone),
	stringSetting("stack", "", "", "the stack or workspace name pattern", referenceNone),
	stringSetting("collection", "", "", "the collection name or stable ID", referenceNone),
	intSetting("position", "", "0", "the rule position, from 1. Omit to append the rule", "(append)"),
	stringSetting(
		"config", "DUSTPAN_CONFIG", "",
		"YAML configuration file; a flag and a variable win over it (DUSTPAN_CONFIG)",
		referenceNone,
	).WithFilePath(),
	stringSetting(
		"database",
		"DUSTPAN_DATABASE",
		"",
		"sqlite:<path> or postgres://..., required (DUSTPAN_DATABASE)",
		"(none: `serve` stops without it). `sqlite:<path>` or `postgres://...` for PostgreSQL 18 or later. The server checks the failover settings of the URL, for example `target_session_attrs` and `pool_max_conn_lifetime`. It sets a default for each one that the URL does not name: see [Database settings for a failover](../guides/several-instances.md#database-settings-for-a-failover)."+
			" The server refuses `sslmode=prefer`, `sslmode=allow` and a URL with no `sslmode`, because these modes can fall back to plain text: "+
			"set `sslmode=verify-full`, see [TLS versions](tls.md#postgresql-urls-that-can-fall-back-to-plain-text)."+
			" Without `--allow-insecure-database`, it also refuses each host that does not use `sslmode=verify-full`, "+
			"see [TLS versions](tls.md#postgresql-transport)."+
			" With `sqlite:<path>`, the server makes the database file with mode 0600. It refuses to start when "+
			"the group or others can access the database file, `<path>-wal` or `<path>-shm`. The error names the "+
			"file. Run `chmod 600` on each of the three files. You can also change the mount permissions of the "+
			"volume (Docker or Kubernetes), so that only the owner can access the files. `serve` with "+
			"`--database-allow-wide-file-mode` starts anyway. The host command has no such flag."+
			" The server also checks each file that SQLite opens (the database file, `<path>-wal` and each "+
			"rollback journal) on the open file, not only on the path. So a file that another process puts at "+
			"the path after the check is refused too.",
	).WithFile("database").WithStaticCredentialHost().WithSensitive().WithNoPasswordInFile(),
	boolSetting(
		"database-allow-wide-file-mode", "DUSTPAN_DATABASE_ALLOW_WIDE_FILE_MODE",
		"start on a SQLite database file that the group or others can access (DUSTPAN_DATABASE_ALLOW_WIDE_FILE_MODE)",
		"(none: off). Set `true` only when you accepted the risk and cannot change the mode, for example on a "+
			"volume with fixed permissions. The server then starts on a database file, `<path>-wal` or "+
			"`<path>-shm` that the group or others can access. It writes one warning with the path and the mode "+
			"of each such file at each start. Every other file check stays. The server still makes a new file "+
			"with mode 0600. It still refuses a file that is not a regular file. It still refuses a link in "+
			"place of the `-wal` or `-shm` file. It still refuses a staged restore file with a wider mode. It "+
			"has no effect with a PostgreSQL database",
	).WithFile("database-allow-wide-file-mode"),
	boolSetting(
		AllowInsecureDatabaseFlag, "DUSTPAN_ALLOW_INSECURE_DATABASE",
		"open a PostgreSQL database with sslmode verify-ca, require or disable, or on a Unix socket "+
			"(DUSTPAN_ALLOW_INSECURE_DATABASE)",
		"(none: off). Without it, `serve` and `host create-temp-admin` refuse to start unless each host of a "+
			"PostgreSQL `--database` URL uses `sslmode=verify-full`. Set `true` only for a local test database or "+
			"a trusted network: the server then accepts `sslmode=verify-ca`, `sslmode=require`, "+
			"`sslmode=disable` and a Unix socket. It never accepts `sslmode=allow`, `sslmode=prefer` or a URL "+
			"with no `sslmode`. The server writes a warning to the log at each start with it. The settings "+
			"resource shows the effective mode as `database.postgres.tlsMode`. It has no effect with a SQLite "+
			"database",
	).WithFile("database.allowInsecureTransport").WithReducesSecurity(),
	stringSetting(
		"installation", "DUSTPAN_INSTALLATION", "local",
		"name of this installation, the primary installation of the namespaces it creates (DUSTPAN_INSTALLATION)",
		"`local`",
	).WithFile("installation"),
	stringSetting(
		"components", "DUSTPAN_COMPONENTS", "all",
		"components this process runs: all, or a comma-separated list of api and worker (DUSTPAN_COMPONENTS)",
		"`all` (or a comma-separated list of `api` and `worker`). `api` runs each HTTP route and starts "+
			"durable operations, but never claims one. `worker` runs the durable operations, the schedules, "+
			"the audit shipper and the audit chain check. A process that runs `worker` without `api` answers 404 "+
			"on each route except the probes and the metrics route. An unknown name stops the start. "+
			"See the several instances guide (docs/guides/several-instances.md)",
	).WithFile("components"),
	stringSetting(
		"instance-name", "DUSTPAN_INSTANCE_NAME", "",
		"stable name of this server process for its instance version row (DUSTPAN_INSTANCE_NAME)",
		referenceNone+": the version row uses the instance ID, which each start makes new. 1 to 64 lowercase "+
			"letters, digits, dots and dashes. The name starts and ends with a letter or a digit, and does not "+
			"start with `ins-`. With a name, the version row of the process uses the name in place of the "+
			"instance ID. So a restart after a crash replaces its own row. Give each process its own name, for "+
			"example its pod name. Two processes that run with the same name replace and delete the row of the "+
			"other. The leases and the claims of the process keep the instance ID of each start. "+
			"See the several instances guide (docs/guides/several-instances.md)",
	).WithFile("instance-name"),
	stringSetting(
		"listen", "DUSTPAN_LISTEN", ":8080",
		"listen address of the server (DUSTPAN_LISTEN)",
		"`:8080`",
	).WithFile("listen"),
	stringSetting(
		"console-dir", "DUSTPAN_CONSOLE_DIR", "",
		"serve a built web console from this directory (DUSTPAN_CONSOLE_DIR)",
		referenceNone,
	).WithFile("console-dir").WithFilePath(),
	stringSetting(
		"allowed-origins", "DUSTPAN_ALLOWED_ORIGINS", "",
		"comma-separated console origins allowed to call the API (DUSTPAN_ALLOWED_ORIGINS)",
		referenceNone+". A comma-separated list. Each origin is a scheme (`http` or `https`), a host and an "+
			"optional port, in lower case with an ASCII (punycode) host. The host is an IP address or a DNS name of "+
			"letters, digits and hyphens. The port is a number from 1 to 65535. It has no default port, user "+
			"information, path, query or fragment. The server refuses `null` and `*`. A listed origin gets CORS headers on `/api/`, with "+
			"`Access-Control-Expose-Headers: Retry-After, ETag, Idempotent-Replayed` on answers to requests.",
	).WithFile("allowed-origins"),
	stringSetting(
		"console-content-type-options",
		"DUSTPAN_CONSOLE_CONTENT_TYPE_OPTIONS",
		"",
		"X-Content-Type-Options header of the console files: a value, or off (see the reference) (DUSTPAN_CONSOLE_CONTENT_TYPE_OPTIONS)",
		"(none: the server sends `nosniff`). A value is sent as given. `off` (in any case) sends no header. It applies to the console files only.",
	).WithFile("console-content-type-options").
		WithUnknownForm("the server sends the text as given, also a value that it does not know"),
	stringSetting(
		"console-frame-options",
		"DUSTPAN_CONSOLE_FRAME_OPTIONS",
		"",
		"X-Frame-Options header of the console files: a value, or off (see the reference) (DUSTPAN_CONSOLE_FRAME_OPTIONS)",
		"(none: the server sends `DENY`). A value is sent as given. `off` (in any case) sends no header. It applies to the console files only.",
	).WithFile("console-frame-options").
		WithUnknownForm("the server sends the text as given, also a value that it does not know"),
	stringSetting(
		"console-csp",
		"DUSTPAN_CONSOLE_CSP",
		"",
		"Content-Security-Policy header of the console files: a value, or off (see the reference) (DUSTPAN_CONSOLE_CSP)",
		"(none: the server sends `default-src 'self'; connect-src 'self' <each allowed origin>; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`). `connect-src` follows `--allowed-origins`: a console that calls another API origin needs that origin listed there. A value is sent as given. `off` (in any case) sends no header. It applies to the console files only.",
	).WithFile("console-csp").
		WithFreeText("a policy is a text with many forms, and each answer of the console sends it to the browser"),
	stringSetting(
		"console-hsts",
		"DUSTPAN_CONSOLE_HSTS",
		"",
		"Strict-Transport-Security header of the console files: a value, or off (see the reference) (DUSTPAN_CONSOLE_HSTS)",
		"(none: the server sends `max-age=31536000` when it serves TLS, and nothing without TLS). A value is sent as given. `off` (in any case) sends no header. The server never sends it without `--tls-cert`. It applies to the console files only.",
	).WithFile("console-hsts").
		WithUnknownForm("the server sends the text as given, also a value that it does not know"),
	stringSetting(
		"tls-cert", "DUSTPAN_TLS_CERT", "",
		"certificate file for HTTPS, with --tls-key; the health probe uses HTTPS when it is set "+
			"(DUSTPAN_TLS_CERT)",
		"(none, with `--tls-key`)",
	).WithFile("tls-cert").WithFilePath(),
	stringSetting(
		"tls-key", "DUSTPAN_TLS_KEY", "",
		"key file for HTTPS, with --tls-cert (DUSTPAN_TLS_KEY)",
		"(none, with `--tls-cert`)",
	).WithFile("tls-key").WithFilePath(),
	stringSetting(
		"public-url", "DUSTPAN_PUBLIC_URL", "",
		"external base URL, for example https://dustpan.example (DUSTPAN_PUBLIC_URL)",
		referenceNone,
	).WithFile("public-url").WithURL(),
	boolSetting(
		AllowPlainHTTPFlag, "DUSTPAN_ALLOW_PLAIN_HTTP",
		"serve plain HTTP on an address that is not loopback, with no TLS and no https --public-url "+
			"(DUSTPAN_ALLOW_PLAIN_HTTP)",
		"(none: off). Without it, `serve` refuses to start when `--listen` is not a loopback address, "+
			"`--tls-cert` is not set and `--public-url` is not an `https` URL. Set `true` only in a trusted "+
			"network: tokens and state then go over the network with no encryption. The server writes a warning "+
			"to the log at each start with it. `dev` does not read it",
	).WithFile(AllowPlainHTTPFlag),
	boolSetting(
		"allow-tls12",
		"DUSTPAN_ALLOW_TLS12",
		"allow TLS 1.2 on the listener and outgoing connections (DUSTPAN_ALLOW_TLS12)",
		"(none: off, so the listener uses TLS 1.3 only). Set `true` to allow TLS 1.2 on the listener and on all outgoing connections of the server. "+
			"These are PostgreSQL, the S3 blob store and backup target, outgoing HTTPS requests, "+
			"the OpenID Connect and OAuth sign-in clients, LDAP and syslog. "+
			"The server never retries a connection with TLS 1.2 by itself. "+
			"The [TLS reference page](tls.md) lists the connections that this covers.",
	).WithFile("tls.allowTLS12"),
	stringSetting(
		"tls12-destinations", "DUSTPAN_TLS12_DESTINATIONS", "",
		"keys of outgoing connections for TLS 1.2, as exact host:port keys, comma-separated; "+
			"the server checks the keys at start (DUSTPAN_TLS12_DESTINATIONS)",
		"(none). Each key is an exact `host:port`, for example `ldap.corp.example:636`. "+
			"Each key allows TLS 1.2 for that destination. "+
			"The server refuses a wildcard, a CIDR range or a key with no port, and stops at start. "+
			"A key does not change the listener. The [TLS reference page](tls.md) lists the connections that this covers.",
	).WithFile("tls.tls12Destinations"),
	stringSetting(
		"issuer-base-url", "DUSTPAN_ISSUER_BASE_URL", "",
		"host of the OIDC issuer URL of each namespace, for example https://issuer.example.com; "+
			"empty means --public-url (DUSTPAN_ISSUER_BASE_URL)",
		"(none: the issuer uses `--public-url`. With neither setting, the issuer is off)",
	).WithFile("issuer-base-url").WithURL(),
	stringSetting(
		"trusted-proxies", "DUSTPAN_TRUSTED_PROXIES", "",
		"comma-separated CIDRs of trusted proxies, "+
			"empty means none (DUSTPAN_TRUSTED_PROXIES)",
		"(none: the server uses the address of the TCP peer only)",
	).WithFile("trusted-proxies"),
	stringSetting(
		"trusted-proxy-header", "DUSTPAN_TRUSTED_PROXY_HEADER", "x-forwarded-for",
		"forwarding header the server reads from trusted proxies: x-forwarded-for or forwarded "+
			"(DUSTPAN_TRUSTED_PROXY_HEADER)",
		"`x-forwarded-for` (or `forwarded`)",
	).WithFile("trusted-proxy-header"),
	boolSetting(
		"ip-allowlists", "DUSTPAN_IP_ALLOWLISTS",
		"lock the switch of the IP allowlists (the setting ipAllowlist.enabled) to on or to off "+
			"(DUSTPAN_IP_ALLOWLISTS)",
		"(none: no lock). Without the option, an administrator turns the lists on with the setting "+
			"`ipAllowlist.enabled`. `true` locks the switch on and `false` locks it off, so the setting "+
			"does not change until the next start. A namespace opts in with its own list. "+
			"The list applies to the bootstrap admin token too. "+
			"The server needs `--trusted-proxies` and `--trusted-proxy-header` when a proxy sits in front of it, "+
			"or every client reads as the address of the proxy. "+
			"See Recovery in docs/explanation/security-model.md for the recovery path.",
	).WithFile("ipAllowlist.enabled"),
	boolSetting(
		"fresh-auth-enabled", "DUSTPAN_FRESH_AUTH_ENABLED",
		"lock the setting freshAuthEnabled, which asks a person for a fresh authentication, to on or to off "+
			"(DUSTPAN_FRESH_AUTH_ENABLED)",
		"(none: no lock). Without the option, an administrator changes the setting `freshAuthEnabled`, which is "+
			"off by default. `true` locks the setting on and `false` locks it off, and the settings API then "+
			"refuses a change of it. A server with no console sign-in refuses the change from on to off "+
			"through the API. Use this option to turn the setting off there. "+
			"See Recovery in docs/explanation/security-model.md for the recovery path.",
	).WithFile(setting.SettingFreshAuthEnabled),
	stringSetting(
		"git-host-allowed-ranges", "DUSTPAN_GIT_HOST_ALLOWED_RANGES", "",
		"comma-separated CIDRs that a connection to a Git host may reach, in addition to public addresses "+
			"(DUSTPAN_GIT_HOST_ALLOWED_RANGES)",
		"(none: a connection reaches public addresses only). Set the range of a GitHub Enterprise Server on a "+
			"private network, for example `10.20.0.0/16`. A range opens private-network addresses only. "+
			"These are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range "+
			"has at least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and "+
			"multicast addresses, also inside a range. It checks this when a person sets an address and at each call.",
	).WithFile("git-host-allowed-ranges"),
	boolSetting(
		"allow-plain-connections", "DUSTPAN_ALLOW_PLAIN_CONNECTIONS",
		"allow LDAP and SMTP connections with no TLS, except to loopback (DUSTPAN_ALLOW_PLAIN_CONNECTIONS)",
		"(none: off). Set `true` only in a trusted network. An LDAP bind or an SMTP login then sends its "+
			"password with no encryption. The settings resource also holds it, and a value from a flag, a "+
			"variable or this file locks it",
	).WithFile("egress.allowPlainConnections"),
	stringSetting(
		"profile-provider-networks", "DUSTPAN_PROFILE_PROVIDER_NETWORKS", "",
		"private destinations that a profile provider can reach, each with its namespace IDs "+
			"(DUSTPAN_PROFILE_PROVIDER_NETWORKS)",
		"(none: a profile provider reaches public addresses only). Entries joined with `;`. Each entry is a "+
			"CIDR range or a `host:port`, then `=` and the namespaces that can use it. Give the namespace IDs "+
			"joined with `,`, or `*` for each namespace, for example `vault.internal:8200=ns-a1b2;10.20.0.0/16=*`. "+
			"An entry opens "+
			"private-network addresses only. These are RFC 1918 and unique local addresses. An IPv4 range has at "+
			"least 8 bits, and an IPv6 range has at least 32 bits. The server always refuses loopback, link-local, "+
			"cloud metadata, unspecified and multicast addresses, also inside a range. It checks the resolved "+
			"address of each connection. A change that opens a destination for a namespace needs a fresh "+
			"sign-in step. The settings resource also holds it, and a value from a flag, a variable or this file "+
			"locks it. This version stores the setting. No profile provider calls the network yet.",
	).WithFile("profileProviderNetworks"),
	stringSetting(
		"profile-ca-certificates", "DUSTPAN_PROFILE_CA_CERTIFICATES", "",
		"base64 PEM bundle of CA certificates that each profile provider call trusts in addition to the "+
			"system roots (DUSTPAN_PROFILE_CA_CERTIFICATES)",
		"(none: a profile provider call trusts the system roots only). A PEM bundle of at most 16 CA "+
			"certificates, encoded with base64 on one line, for example the output of `base64 -w0 ca.pem`. "+
			"The server refuses a block that is not a certificate, a certificate that is not a CA and text "+
			"outside the blocks. There is no option to skip the check of a certificate. A change that adds a "+
			"certificate needs a fresh sign-in step. The settings resource also holds it, and a value from a "+
			"flag, a variable or this file locks it. This version stores the setting. No profile provider calls "+
			"the network yet.",
	).WithFile("profileCACertificates"),
	boolSetting(
		"egress-public-only", "DUSTPAN_EGRESS_PUBLIC_ONLY",
		"refuse private addresses for a model URL, also when the egress allowlist has a rule for them "+
			"(DUSTPAN_EGRESS_PUBLIC_ONLY)",
		"(none: off). This version stores the flag. The flag has no effect yet.",
	).WithFile("egress-public-only"),
	stringSetting(
		"branding-preset", "DUSTPAN_BRANDING_PRESET", "",
		"name of the branding preset of the installation, for example high-contrast (DUSTPAN_BRANDING_PRESET)",
		"(none: the console shows its standard palette). A name of lower-case letters, digits and hyphens, "+
			"at most 32 characters. The settings resource also holds it, and a value from a flag, a variable or "+
			"this file locks it",
	).WithFile("branding.preset"),
	stringSetting(
		"log-level", "DUSTPAN_LOG_LEVEL", "info",
		"log level: debug, info, warn or error (DUSTPAN_LOG_LEVEL)",
		"`info` (or `debug`, `warn`, `error`)",
	).WithFile("log-level"),
	stringSetting(
		"log-format", "DUSTPAN_LOG_FORMAT", "json",
		"log format: json or text (DUSTPAN_LOG_FORMAT)",
		"`json` (or `text`)",
	).WithFile("log-format"),
	stringSetting(
		"blob-dir", "DUSTPAN_BLOB_DIR", "",
		"directory for state content (DUSTPAN_BLOB_DIR, default blobs next to the database)",
		"`blobs` next to the SQLite file, or `./blobs` for PostgreSQL",
	).WithFile("blob-dir").WithFilePath().
		WithFreeText("a path of this host can hold any text, and the server makes the directory when it starts"),
	stringSetting(
		"blob-store", "DUSTPAN_BLOB_STORE", "fs",
		"blob store fs with --blob-dir, or s3://<bucket>[/<prefix>] (DUSTPAN_BLOB_STORE)",
		"`fs` (the directory in `--blob-dir`), or `s3://<bucket>[/<prefix>]`",
	).WithFile("blob-store").WithStaticCredentialHost().WithURL(),
	intSetting(
		"blob-cache-bytes", "DUSTPAN_BLOB_CACHE_BYTES", "0",
		"bytes of OpenTofu state blobs to keep in memory, 0 means no cache (DUSTPAN_BLOB_CACHE_BYTES)",
		"`0`: no cache. The cache keeps only blobs that are written once: OpenTofu state versions. "+
			"One blob takes at most one eighth of the cache",
	).WithFile("blob-cache-bytes"),
	stringSetting(
		"s3-endpoint", "DUSTPAN_S3_ENDPOINT", "",
		"S3 endpoint URL, empty means AWS (DUSTPAN_S3_ENDPOINT)",
		"(none: AWS)",
	).WithFile("s3-endpoint").WithStaticCredentialHost().WithURL(),
	stringSetting(
		"s3-region", "DUSTPAN_S3_REGION", "",
		"S3 region, empty means us-east-1 (DUSTPAN_S3_REGION)",
		"`us-east-1`",
	).WithFile("s3-region").
		WithUnknownForm("the S3 service defines the region names, so the server has no list of them"),
	stringSetting(
		"backup-target", "DUSTPAN_BACKUP_TARGET", "",
		"backup target dir:/path or s3://<bucket>[/<prefix>], empty means no backups (DUSTPAN_BACKUP_TARGET)",
		"(none: no backups), or `dir:/path` or `s3://<bucket>[/<prefix>]`",
	).WithFile("backup-target").WithStaticCredentialHost().WithURL(),
	stringSetting(
		"key-encryption-key-file", "DUSTPAN_KEY_ENCRYPTION_KEY_FILE", "",
		"file holding the base64 key-encryption key, required without DUSTPAN_KEY_ENCRYPTION_KEY"+
			" (DUSTPAN_KEY_ENCRYPTION_KEY_FILE). To make a key file, run: opendustpan key generate --out <path>. "+
			"An operator who loses the key file "+
			"loses every secret that the key encrypts, and nobody can recover them",
		"(none: `serve` stops without a key). Make a file with `opendustpan key generate --out <path>`",
	).WithFile("key-encryption-key-file").WithFilePath().
		WithDoc("A file that holds that value. Only its owner can read it."),
	intSetting(
		"password-hash-memory-budget-kib", "DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB", "81920",
		"memory in KiB that the password hashes of one instance share, at least 65536 "+
			"(DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB)",
		"`81920` (80 MiB). At least `65536` (64 MiB), so one hash at the highest memory cost always fits. "+
			"A password sign-in that finds no room waits at most 2 seconds and then answers `429`",
	).WithFile("password.hashMemoryBudgetKiB"),
	intSetting(
		"max-checkpoint-bytes", "DUSTPAN_MAX_CHECKPOINT_BYTES", "33554432",
		"largest checkpoint in bytes, 0 means the default of 33554432 (32 MiB) (DUSTPAN_MAX_CHECKPOINT_BYTES)",
		"`33554432` (32 MiB), the largest Pulumi checkpoint. `0` means the same as `33554432`.",
	).WithFile("max-checkpoint-bytes"),
	intSetting(
		"max-secret-batch-bytes",
		"DUSTPAN_MAX_SECRET_BATCH_BYTES",
		"33554432",
		"largest secrets batch in bytes, 0 means the default of 33554432 (32 MiB) (DUSTPAN_MAX_SECRET_BATCH_BYTES)",
		"`33554432` (32 MiB), the largest batch of Pulumi secrets. `0` means the same as `33554432`. A batch also has at most 100,000 values, and no setting changes this.",
	).WithFile("max-secret-batch-bytes"),
	intSetting(
		"max-state-bytes", "DUSTPAN_MAX_STATE_BYTES", "33554432",
		"largest OpenTofu state in bytes, 0 means the default of 33554432 (32 MiB) (DUSTPAN_MAX_STATE_BYTES)",
		"`33554432` (32 MiB), the largest OpenTofu state. `0` means the same as `33554432`.",
	).WithFile("max-state-bytes"),
	intSetting(
		"max-body-bytes-in-flight", "DUSTPAN_MAX_BODY_BYTES_IN_FLIGHT", "134217728",
		"concurrent large bodies in bytes, 0 means the default of 134217728 (128 MiB) "+
			"(DUSTPAN_MAX_BODY_BYTES_IN_FLIGHT)",
		"`134217728` (128 MiB) of large request bodies of the Pulumi CLI and OpenTofu at the same time. "+
			"The server can use several times this memory, because it also holds the decoded values and the answers. "+
			"The budget covers OpenTofu state uploads as well, and the read of the state in the delete of an "+
			"OpenTofu workspace. An upload whose OpenTofu state has a large outputs "+
			"document asks for more budget as the document grows. One encrypted state with 16 MiB of outputs takes "+
			"about 72 MiB of the budget. Installations with large outputs should raise this value. An upload "+
			"that can never fit answers 413. One person gets at most one half of the budget, but the only running "+
			"request of a person can use more.",
	).WithFile("max-body-bytes-in-flight"),
	intSetting(
		"max-plugin-spools", "DUSTPAN_MAX_PLUGIN_SPOOLS", "8",
		"concurrent plugin downloads that hold a spool file, 0 means the default of 8 plugin downloads, "+
			"a negative value stops the start (DUSTPAN_MAX_PLUGIN_SPOOLS)",
		"`8` plugin downloads at the same time. `0` means the same as `8`. Each download holds a temporary "+
			"file of up to 512 MiB until the send ends. The spools hold up to 4 GiB of disk with the default: the number "+
			"of slots times 512 MiB. A download over the bound answers 503 with `Retry-After`.",
	).WithFile("max-plugin-spools"),
	intSetting(
		"max-plugin-spools-per-principal", "DUSTPAN_MAX_PLUGIN_SPOOLS_PER_PRINCIPAL", "2",
		"concurrent plugin downloads of one principal that hold a spool file, 0 means the default of 2 "+
			"plugin downloads, a negative value stops the start (DUSTPAN_MAX_PLUGIN_SPOOLS_PER_PRINCIPAL)",
		"`2` plugin downloads at the same time for each principal. `0` means the same as `2`. "+
			"A value above `--max-plugin-spools` has no more effect than that bound. A principal that holds all of its slots "+
			"gets 503 with `Retry-After`, and the other principals keep the free slots. "+
			"A download with a signed URL has no principal and counts against `--max-plugin-spools` only.",
	).WithFile("max-plugin-spools-per-principal"),
	stringSetting(
		"soft-delete-retention", "DUSTPAN_SOFT_DELETE_RETENTION", "720h",
		"how long a deleted stack, workspace or profile stays before its final delete, at least 1h "+
			"(DUSTPAN_SOFT_DELETE_RETENTION)",
		"`720h` (30 days). A Go duration of at least `1h`, for example `168h`. A delete records "+
			"the end of its retention, so a change applies to later deletes",
	).WithFile("soft-delete-retention"),
	intSetting(
		"checkpoint-delta-cutoff", "DUSTPAN_CHECKPOINT_DELTA_CUTOFF", "1048576",
		"checkpoint size in bytes from which the CLI sends delta uploads, "+
			"0 turns delta uploads off (DUSTPAN_CHECKPOINT_DELTA_CUTOFF)",
		"`1048576` (1 MiB). `0` turns delta checkpoint uploads off",
	).WithFile("checkpoint-delta-cutoff"),
	boolSetting(
		"disable-pulumi-journaling", "DUSTPAN_DISABLE_PULUMI_JOURNALING",
		"answer journalVersion 0 at the start of a Pulumi update, so the CLI saves checkpoints "+
			"(DUSTPAN_DISABLE_PULUMI_JOURNALING=true)",
		"(none: journaling on). Set `true` to make the Pulumi CLI save checkpoints",
	).WithFile("disable-pulumi-journaling"),
	boolSetting(
		"disable-host-recovery", "DUSTPAN_DISABLE_HOST_RECOVERY",
		"turn the host command off, so it makes no temporary administrator (DUSTPAN_DISABLE_HOST_RECOVERY=true)",
		"(none: the host command is on). Set `true` or `1` in the environment of the operator account to turn "+
			"it off. `false`, `0` and an empty value keep it on. The host command refuses any other value",
	),
	stringSetting(
		"recovery-mode", "DUSTPAN_RECOVERY_MODE", "bootstrap",
		"break-glass recovery mode of the installation: bootstrap, signed-request or none (DUSTPAN_RECOVERY_MODE)",
		"`bootstrap`: recovery through the bootstrap administrator or the host command. `signed-request`: "+
			"recovery with a request signed with an offline operator key. `none`: no break-glass, the operator "+
			"restores from a backup, and the host command refuses to run",
	),
	stringSetting(
		"out",
		"",
		"",
		"path of a new file that the command creates: the key file of key generate, or the recovery file of job unstored-state read",
		referenceNone,
	).WithFilePath(),
	stringSetting(
		"reason", "", "",
		"reason for the temporary administrator, at most 500 characters, stored in the audit entry of the create",
		referenceNone,
	),
	stringSetting(
		"audit-chain", "DUSTPAN_AUDIT_CHAIN", "on",
		"hash chain of the audit log: on or off. A change starts the server in maintenance mode "+
			"until a person approves it in the console (DUSTPAN_AUDIT_CHAIN)",
		"`on`. `off` turns the chain off. A change starts the server in maintenance mode until a person "+
			"approves it in the console",
	).WithFile("audit-chain"),
	boolSetting(
		"audit-checkpoints", "DUSTPAN_AUDIT_CHECKPOINTS",
		"sign a checkpoint of the audit chain of each scope every hour and store it in the blob store; "+
			"needs --audit-chain=on and --audit-signing-key-file (DUSTPAN_AUDIT_CHECKPOINTS=true)",
		"(none: off). Set `true` to sign checkpoints. Needs `--audit-chain=on` and a signing key file",
	).WithFile("audit-checkpoints"),
	stringSetting(
		"audit-signing-key-file", "DUSTPAN_AUDIT_SIGNING_KEY_FILE", "",
		"file holding the base64 32-byte Ed25519 seed that signs audit checkpoints "+
			"(DUSTPAN_AUDIT_SIGNING_KEY_FILE)",
		referenceNone,
	).WithFile("audit-signing-key-file").WithFilePath().
		WithDoc("A file that holds the base64 32-byte Ed25519 seed. Only its owner can read it."),
	stringSetting(
		"log-sink", "DUSTPAN_LOG_SINK", "",
		"a target of the application log instead of stderr; repeat the flag for more targets. Each is "+
			"[<name>=]stderr, stdout, file:<path>, syslog+udp://, syslog+tcp:// or syslog+tls://<host>:<port>, "+
			"or webhook:<https URL> (DUSTPAN_LOG_SINK, targets separated by white space)",
		"(none: stderr). For example `stderr syslog+tls://logs.example:6514`",
	).WithFile("log-sink").WithStaticCredentialHost().WithSensitive(),
	stringSetting(
		"audit-sink", "DUSTPAN_AUDIT_SINK", "",
		"a sink that gets a copy of each audit entry; repeat the flag for more sinks. Each is "+
			"[<name>=]file:<path>, syslog+udp://, syslog+tcp:// or syslog+tls://<host>:<port>, "+
			"webhook:<https URL>, otlp:<https URL> or blob:<prefix> (DUSTPAN_AUDIT_SINK, sinks separated by white space)",
		"(none: no sink). For example `siem=syslog+tls://logs.example:6514 blob:audit`",
	).WithFile("audit-sink").WithStaticCredentialHost().WithSensitive(),
	stringSetting(
		"audit-sink-allowed-ranges", "DUSTPAN_AUDIT_SINK_ALLOWED_RANGES", "",
		"comma-separated CIDRs that an audit or log sink may reach, in addition to public addresses "+
			"(DUSTPAN_AUDIT_SINK_ALLOWED_RANGES)",
		"(none: a sink reaches public addresses only). Set the range of a receiver on a private network, "+
			"for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and "+
			"unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. "+
			"The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, "+
			"also inside a range. It checks this at the start and at each connection. The setting applies to "+
			"`--audit-sink` and `--log-sink`.",
	).WithFile("audit-sink-allowed-ranges"),
	stringSetting(
		"audit-verify-keys-file", "DUSTPAN_AUDIT_VERIFY_KEYS_FILE", "",
		"file of base64 Ed25519 public keys, one on each line, that may verify audit checkpoints "+
			"but never sign them, for example the key before a key change (DUSTPAN_AUDIT_VERIFY_KEYS_FILE)",
		referenceNone,
	).WithFile("audit-verify-keys-file").WithFilePath(),
	stringSetting(
		"destination-ports", "DUSTPAN_DESTINATION_PORTS", "",
		"comma-separated ports, besides 443, that a notification destination may use; a webhook or chat "+
			"destination on any other port is refused when a person saves it and again before each send "+
			"(DUSTPAN_DESTINATION_PORTS)",
		"(none: port 443 only). For example `8443,9443`",
	).WithFile("destination-ports"),
	stringSetting(
		"cas-allowed-ranges", "DUSTPAN_CAS_ALLOWED_RANGES", "",
		"comma-separated CIDRs that a connection to a CAS server of the sign-in may reach, in addition to public "+
			"addresses (DUSTPAN_CAS_ALLOWED_RANGES)",
		"(none: a connection reaches public addresses only). Set the range of a CAS server on a private network, "+
			"for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and "+
			"unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. "+
			"The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, "+
			"also inside a range. It checks this when a person sets the server address and at each connection.",
	).WithFile("cas.allowedRanges"),
	stringSetting(
		"header-allowed-ranges", "DUSTPAN_HEADER_ALLOWED_RANGES", "",
		"comma-separated CIDRs that a connection to the trusted-header sign-in provider of the console may reach, "+
			"in addition to public addresses (DUSTPAN_HEADER_ALLOWED_RANGES)",
		"(none: a connection reaches public addresses only). Set the range of the trusted-header sign-in provider "+
			"on a private network, for example `10.20.0.0/16`. A range opens private-network addresses only. These "+
			"are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at "+
			"least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and "+
			"multicast addresses, also inside a range. It checks this when a person sets the provider and at each "+
			"connection.",
	).WithFile("header.allowedRanges"),
	stringSetting(
		"oidc-issuer", "DUSTPAN_OIDC_ISSUER", "",
		"issuer URL of the OpenID Connect provider of the console sign-in, with https; the sign-in also needs "+
			"--oidc-provider, --oidc-client-id, the client secret and --public-url. To use another issuer, "+
			"also set a new --oidc-provider (DUSTPAN_OIDC_ISSUER)",
		"(none: no console sign-in). The identity of a person does not hold the issuer. To use another "+
			"issuer, also set a new `--oidc-provider`. Else a person of the new issuer gets the principal of a "+
			"person of the old issuer with the same `sub`. The issuer has no user name or password, no query and no "+
			"fragment.",
	).WithFile("oidc-issuer").WithStaticCredentialHost().WithURL().WithSensitive(),
	stringSetting(
		"oidc-provider", "DUSTPAN_OIDC_PROVIDER", "",
		"ID of the OpenID Connect provider: 1 to 32 lower-case letters, digits and hyphens. It is part of the "+
			"identity of each person who signs in: the subject <provider ID>:<sub>. Never change the ID after "+
			"the first sign-in, and never use it for another issuer (DUSTPAN_OIDC_PROVIDER)",
		"(none). The ID is part of the identity of each person who signs in: the subject "+
			"`<provider ID>:<sub>`. A principal with that subject, a local one too, is the principal of that "+
			"person. Never change the ID after the first sign-in. A new issuer needs a new ID. The IDs `dev`, "+
			"`housekeeping`, `identity-provider`, `local`, `namespace-principal`, `scim-token`, `sign-in`, "+
			"`system` and `token` are reserved: the server refuses them at start.",
	).WithFile("oidc-provider"),
	stringSetting(
		"oidc-display-name", "DUSTPAN_OIDC_DISPLAY_NAME", "",
		"name of the OpenID Connect provider that the console shows (DUSTPAN_OIDC_DISPLAY_NAME)",
		"(the provider ID)",
	).WithFile("oidc-display-name").
		WithFreeText("a name for people"),
	stringSetting(
		"oidc-client-id", "DUSTPAN_OIDC_CLIENT_ID", "",
		"client ID of the server at the OpenID Connect provider (DUSTPAN_OIDC_CLIENT_ID)",
		referenceNone,
	).WithFile("oidc-client-id").
		WithUnknownForm("the OpenID Connect provider makes the client ID, and a client secret in its place looks the same"),
	stringSetting(
		"oidc-scopes", "DUSTPAN_OIDC_SCOPES", "profile,email",
		"comma-separated scopes to ask in addition to openid (DUSTPAN_OIDC_SCOPES)",
		"`profile,email`",
	).WithFile("oidc-scopes").
		WithFreeText("the OpenID Connect provider defines the scope names"),
	boolSetting(
		"oidc-no-auto-create", "DUSTPAN_OIDC_NO_AUTO_CREATE",
		"refuse the sign-in of a person who has no principal yet, instead of making one with no grant "+
			"(DUSTPAN_OIDC_NO_AUTO_CREATE)",
		"false",
	).WithFile("oidc-no-auto-create"),
	stringSetting(
		"ldap-url",
		"DUSTPAN_LDAP_URL",
		"",
		"address of the LDAP directory of the sign-in: ldaps://host[:port], or ldap://host[:port] with --ldap-start-tls; no path, query or user information. The sign-in also needs --ldap-provider, --ldap-bind-dn, --ldap-base-dn and --ldap-user-filter (DUSTPAN_LDAP_URL)",
		"(none: no LDAP sign-in). The server binds to this host as the service account and as each person who signs in. A connection with no TLS is refused, also to a loopback IP address: use ldaps:// or StartTLS. With `egress.allowPlainConnections` on, a connection with no TLS to a host that the egress rules allow is accepted.",
	).WithFile("ldap.url").WithStaticCredentialHost().WithURL(),
	stringSetting(
		"ldap-provider",
		"DUSTPAN_LDAP_PROVIDER",
		"",
		"ID of the LDAP provider: 1 to 32 lower-case letters, digits and hyphens. It is part of the identity of each person who signs in: the subject <provider ID>:<subject>. Never change the ID after the first sign-in (DUSTPAN_LDAP_PROVIDER)",
		"(none). The ID is part of the identity of each person who signs in: the subject `<provider ID>:<subject>`. Never change the ID after the first sign-in. Another directory needs another ID. The IDs `dev`, `housekeeping`, `identity-provider`, `local`, `namespace-principal`, `scim-token`, `sign-in`, `system` and `token` are reserved: the server refuses them at start.",
	).WithFile("ldap.provider"),
	stringSetting(
		"ldap-display-name", "DUSTPAN_LDAP_DISPLAY_NAME", "",
		"name of the LDAP provider that the console shows (DUSTPAN_LDAP_DISPLAY_NAME)",
		"(the provider ID)",
	).WithFile("ldap.displayName").
		WithFreeText("a name for people"),
	boolSetting(
		"ldap-start-tls", "DUSTPAN_LDAP_START_TLS",
		"start TLS on an ldap:// URL before the first bind; not allowed with ldaps:// (DUSTPAN_LDAP_START_TLS)",
		"false",
	).WithFile("ldap.startTLS"),
	stringSetting(
		"ldap-ca-file", "DUSTPAN_LDAP_CA_FILE", "",
		"PEM bundle of the certificate authorities of the LDAP directory (DUSTPAN_LDAP_CA_FILE)",
		"(none: the system roots)",
	).WithFile("ldap.caFile").WithFilePath(),
	stringSetting(
		"ldap-allowed-ranges", "DUSTPAN_LDAP_ALLOWED_RANGES", "",
		"comma-separated CIDRs that a connection to the LDAP directory may reach, in addition to public addresses "+
			"(DUSTPAN_LDAP_ALLOWED_RANGES)",
		"(none: a connection reaches public addresses only). Set the range of a directory on a private network, "+
			"for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and "+
			"unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. "+
			"The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, "+
			"also inside a range. It checks the address at each connection.",
	).WithFile("ldap.allowedRanges"),
	stringSetting(
		"ldap-bind-dn", "DUSTPAN_LDAP_BIND_DN", "",
		"DN of the service account of the LDAP sign-in (DUSTPAN_LDAP_BIND_DN)",
		referenceNone,
	).WithFile("ldap.bindDN"),
	stringSetting(
		"ldap-base-dn", "DUSTPAN_LDAP_BASE_DN", "",
		"base DN of the user search of the LDAP sign-in; the entry of a person must be below it (DUSTPAN_LDAP_BASE_DN)",
		referenceNone,
	).WithFile("ldap.baseDN"),
	stringSetting(
		"ldap-user-filter",
		"DUSTPAN_LDAP_USER_FILTER",
		"",
		"filter of the user search of the LDAP sign-in; it holds {user} at least once, for example (&(objectClass=person)(uid={user})) (DUSTPAN_LDAP_USER_FILTER)",
		"(none). The server escapes the user name before it puts it in place of `{user}`.",
	).WithFile("ldap.userFilter"),
	stringSetting(
		"ldap-user-name-attribute",
		"DUSTPAN_LDAP_USER_NAME_ATTRIBUTE",
		"",
		"attribute that gives the user name of a person, for example uid (DUSTPAN_LDAP_USER_NAME_ATTRIBUTE)",
		"(none: no user name). The server never takes the name that the person typed as the user name of the directory.",
	).WithFile("ldap.userNameAttribute"),
	stringSetting(
		"ldap-email-attribute", "DUSTPAN_LDAP_EMAIL_ATTRIBUTE", "",
		"attribute that gives the email of a person, for example mail (DUSTPAN_LDAP_EMAIL_ATTRIBUTE)",
		"(none: no email)",
	).WithFile("ldap.emailAttribute"),
	stringSetting(
		"ldap-name-attribute", "DUSTPAN_LDAP_NAME_ATTRIBUTE", "",
		"attribute that gives the display name of a person, for example cn (DUSTPAN_LDAP_NAME_ATTRIBUTE)",
		"(none: no name)",
	).WithFile("ldap.nameAttribute"),
	stringSetting(
		"ldap-subject",
		"DUSTPAN_LDAP_SUBJECT",
		"entryUUID",
		"attribute that gives the subject of a person: entryUUID or objectGUID, and no other attribute (DUSTPAN_LDAP_SUBJECT)",
		"`entryUUID`. Use `objectGUID` for Active Directory. The server refuses each other attribute. The subject must not change when a person changes a name or an email.",
	).WithFile("ldap.subject"),
	intSetting(
		"ldap-subject-failure-limit",
		"DUSTPAN_LDAP_SUBJECT_FAILURE_LIMIT",
		strconv.Itoa(authgate.DefaultSubjectFailureLimit),
		"limit of failed LDAP sign-ins of one person from every source before the server locks the person: 1 to 100 (DUSTPAN_LDAP_SUBJECT_FAILURE_LIMIT)",
		"`"+strconv.Itoa(authgate.DefaultSubjectFailureLimit)+"`. A value from "+
			strconv.Itoa(authgate.MinSubjectFailureLimit)+" to "+strconv.Itoa(authgate.MaxSubjectFailureLimit)+
			". The count of one person from one source locks the person after 10 failures. The count from every "+
			"source locks the person after this limit.",
	).WithFile("ldap.subjectFailureLimit"),
	stringSetting(
		"ldap-disabled-attribute",
		"DUSTPAN_LDAP_DISABLED_ATTRIBUTE",
		"",
		"attribute that marks a disabled person, for example userAccountControl or nsAccountLock (DUSTPAN_LDAP_DISABLED_ATTRIBUTE)",
		"(none: the server reads no such value)",
	).WithFile("ldap.disabledAttribute"),
	stringSetting(
		"ldap-disabled-mask",
		"DUSTPAN_LDAP_DISABLED_MASK",
		"",
		"bit mask of the disabled attribute, as a decimal number, for example 2 for userAccountControl (DUSTPAN_LDAP_DISABLED_MASK)",
		"(none: compare the values of `ldap.disabledValues`)",
	).WithFile("ldap.disabledMask"),
	stringSetting(
		"ldap-disabled-values",
		"DUSTPAN_LDAP_DISABLED_VALUES",
		"",
		"comma-separated values of the disabled attribute that mark a disabled person, for example true for nsAccountLock (DUSTPAN_LDAP_DISABLED_VALUES)",
		"(none)",
	).WithFile("ldap.disabledValues").
		WithFreeText("the directory defines the values of its attributes"),
	stringSetting(
		"ldap-groups",
		"DUSTPAN_LDAP_GROUPS",
		"off",
		"where the LDAP sign-in reads the groups of a person: off, search or memberOf; this version reads the groups but applies no membership (DUSTPAN_LDAP_GROUPS)",
		"`off`. With groups on, a person with no group cannot sign in. This version reads the groups and applies no membership.",
	).WithFile("ldap.groups"),
	stringSetting(
		"ldap-group-base-dn", "DUSTPAN_LDAP_GROUP_BASE_DN", "",
		"base DN of the groups of the LDAP sign-in (DUSTPAN_LDAP_GROUP_BASE_DN)",
		referenceNone,
	).WithFile("ldap.groupBaseDN"),
	stringSetting(
		"ldap-group-filter",
		"DUSTPAN_LDAP_GROUP_FILTER",
		"",
		"filter of a group entry for ldap.groups search, for example (objectClass=groupOfNames) (DUSTPAN_LDAP_GROUP_FILTER)",
		referenceNone,
	).WithFile("ldap.groupFilter"),
	stringSetting(
		"ldap-group-member-attribute",
		"DUSTPAN_LDAP_GROUP_MEMBER_ATTRIBUTE",
		"",
		"attribute of a group that holds the DN of a member, for ldap.groups search, for example member (DUSTPAN_LDAP_GROUP_MEMBER_ATTRIBUTE)",
		referenceNone,
	).WithFile("ldap.groupMemberAttribute"),
	stringSetting(
		"ldap-group-member-of-attribute",
		"DUSTPAN_LDAP_GROUP_MEMBER_OF_ATTRIBUTE",
		"",
		"attribute of an entry that holds the DN of its groups, for ldap.groups memberOf, for example memberOf (DUSTPAN_LDAP_GROUP_MEMBER_OF_ATTRIBUTE)",
		referenceNone,
	).WithFile("ldap.groupMemberOfAttribute"),
	stringSetting(
		"ldap-group-name-attribute", "DUSTPAN_LDAP_GROUP_NAME_ATTRIBUTE", "",
		"attribute of a group that gives the group name, for example cn (DUSTPAN_LDAP_GROUP_NAME_ATTRIBUTE)",
		referenceNone,
	).WithFile("ldap.groupNameAttribute"),
	boolSetting(
		"ldap-no-auto-create",
		"DUSTPAN_LDAP_NO_AUTO_CREATE",
		"refuse the LDAP sign-in of a person who has no principal yet, instead of making one with no grant (DUSTPAN_LDAP_NO_AUTO_CREATE)",
		"false",
	).WithFile("ldap.noAutoCreate"),
	stringSetting(
		"stored-ldap-allowed-ranges", "DUSTPAN_STORED_LDAP_ALLOWED_RANGES", "",
		"comma-separated CIDRs that a connection to a directory of an LDAP provider of the API may reach, in addition "+
			"to public addresses (DUSTPAN_STORED_LDAP_ALLOWED_RANGES)",
		"(none: a connection reaches public addresses only). An administrator who makes an LDAP provider through the "+
			"API cannot change this list. The limits of a range are those of `--ldap-allowed-ranges`.",
	).WithFile("storedLDAP.allowedRanges"),
	stringSetting(
		"stored-ldap-password-refs",
		"DUSTPAN_STORED_LDAP_PASSWORD_REFS",
		"",
		"comma-separated bind passwords that an LDAP provider of the API may use, each as <directory URL>=<reference>, "+
			"for example ldaps://ldap.example.org=env:DUSTPAN_LDAP_PASSWORD_CORP; a reference is "+
			"env:DUSTPAN_LDAP_PASSWORD_<name> or file:<absolute path> (DUSTPAN_STORED_LDAP_PASSWORD_REFS)",
		"(none: the server refuses each LDAP provider of the API). Each entry has the form "+
			"`<directory URL>=<reference>`, and the password goes only to a directory with this scheme, host and port. "+
			"The list holds references and no password. The "+
			"server reads each variable at the start and clears it. It reads a file at each sign-in, so a new "+
			"password in a file needs no restart. The start log does not show the list, because an operator can write a "+
			"password there by mistake.",
	).WithFile("storedLDAP.passwordRefs").WithSensitive(),
	stringSetting(
		"server", "DUSTPAN_SERVER", "",
		"base URL of the server, for example https://dustpan.example (DUSTPAN_SERVER)",
		referenceNone,
	).WithURL(),
	stringSetting(
		"ca-file", "", "",
		"PEM bundle of extra CA certificates to trust with the system store",
		referenceNone,
	).WithFilePath(),
	stringSetting(
		"namespace", "", "",
		"namespace that the command reads on the server",
		referenceNone,
	),
	stringSetting(
		"deleted-at",
		"",
		"",
		"exact UTC deletedAt value from deleted inventory, only for a deleted unit",
		referenceNone,
	),
	boolSetting("yes", "", "show the holds and release them without prompting", referenceNone),
	stringSetting(
		"output", "", "",
		"the value json prints the result as json",
		referenceNone,
	),
	stringSetting(
		"attempt", "", "",
		"server-derived attempt ID of a recovery file",
		referenceNone,
	),
	stringSetting(
		"invocation", "", "",
		"server-derived invocation ID of a recovery file",
		referenceNone,
	),
	stringSetting(
		"sha256", "", "",
		"reviewed lower-case SHA-256 of the recovery file to store",
		referenceNone,
	),
	stringSetting(
		"version", "", "",
		"expected current state version for the recovery file store, or empty for no state",
		referenceNone,
	),
	stringSetting(
		"backup", "", "",
		"backup ID to check or restore, for example bkp-aaa",
		referenceNone,
	),
	stringSetting(
		"target", "", "",
		"store to check: blobs for the live blob store, backup for the backup target. The server reads its own "+
			"store; the command never takes an address",
		referenceNone,
	),
	boolSetting(
		unsafeAllowDevBackupsFlag, "",
		"let a production installation restore a backup of a dev installation; the restore deletes the dev "+
			"users and their data. We do not recommend this. Only this flag sets it: no variable, no "+
			"configuration file key and no API setting",
		"false. Only the flag sets it. No variable and no configuration file key sets it. "+
			"The server writes one warning to the log at each start with the flag. Without it, a production "+
			"installation refuses to restore a backup of a dev installation. A restore of any backup "+
			"deletes the dev users and their data from the staged data",
	),
	boolSetting(
		"check-only", "",
		"run the restore checks and apply nothing",
		"false",
	),
	boolSetting(
		"force", "",
		"cancel active updates and runs first, then restore",
		"false",
	),
	envSetting(
		"DUSTPAN_ADMIN_TOKEN",
		"Required when you set no token file. At least 32 bytes. Comma-separated tokens sign in as "+
			"distinct administrators: `admin`, `admin-2`, and so on. A list has at most 32 tokens. `serve` "+
			"refuses to start when a token moved to another position of the list. Give each CI job or runner that writes "+
			"OpenTofu state its own token, because the server checks the lock holder by subject. Each token "+
			"is a full administrator, and a change to the list needs a restart. The server clears the "+
			"variable from its environment after the read.",
	).WithSensitive(),
	envSetting(
		"DUSTPAN_ADMIN_TOKEN_FILE",
		"A file that holds the tokens, one per line or comma-separated. Only its owner can read it. "+
			"When you set both, `DUSTPAN_ADMIN_TOKEN` wins.",
	).WithFile("admin-token-file").WithFilePath(),
	envSetting(
		"DUSTPAN_OIDC_CLIENT_SECRET",
		"The client secret of the server at the OpenID Connect provider. Required when you set "+
			"`--oidc-issuer` and no secret file. A space at the start or at the end is part of the secret. "+
			"The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. "+
			"A value of white space only counts as not set, and the server then reads the file variable. "+
			"When you set both, this variable wins over `DUSTPAN_OIDC_CLIENT_SECRET_FILE`.",
	).WithSensitive(),
	envSetting(
		"DUSTPAN_LDAP_BIND_PASSWORD",
		"The password of the service account of the LDAP sign-in. Required when you set `--ldap-url` and "+
			"no password file. No flag and no configuration file key sets it. A space at the start or at the end "+
			"is part of the password. The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. "+
			"A value of white space only counts as not set, and the server then reads the file variable.",
	).WithSensitive(),
	envSetting(
		"DUSTPAN_LDAP_BIND_PASSWORD_FILE",
		"A file that holds the password of the service account of the LDAP sign-in. Only its owner can "+
			"read it. A space at the start or at the end is part of the password. The server ignores one final "+
			"line ending (LF or CR LF) of the file. It refuses a password with a control character or a hidden character such as a byte order mark in it. "+
			"When you set both, `DUSTPAN_LDAP_BIND_PASSWORD` wins.",
	).WithFilePath(),
	envSetting(
		"DUSTPAN_OIDC_CLIENT_SECRET_FILE",
		"A file that holds the OpenID Connect client secret. Only its owner can read it. "+
			"A space at the start or at the end is part of the secret. The server ignores one final line "+
			"ending (LF or CR LF) of the file. It refuses a secret with a control character or a hidden character such as a byte order mark in it. "+
			"When you set both, `DUSTPAN_OIDC_CLIENT_SECRET` wins.",
	).WithFilePath(),
	envSetting(
		"DUSTPAN_AUDIT_WEBHOOK_SECRET",
		"The key of the HMAC-SHA256 signature of each request of a `webhook:` audit sink. "+
			"Required when `--audit-sink` names a webhook and you set no secret file. A space at the start or at the end "+
			"is part of the secret. The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. "+
			"A value of white space only counts as not set, and the server then reads the file variable.",
	).WithSensitive(),
	envSetting(
		"DUSTPAN_AUDIT_WEBHOOK_SECRET_FILE",
		"A file that holds the webhook secret. Only its owner can read it. "+
			"A space at the start or at the end is part of the secret. The server ignores one final line "+
			"ending (LF or CR LF) of the file. It refuses a secret with a control character or a hidden character such as a byte order mark in it. "+
			"When you set both, `DUSTPAN_AUDIT_WEBHOOK_SECRET` wins.",
	).WithFilePath(),
	envSetting(
		"DUSTPAN_LOG_WEBHOOK_SECRET",
		"The key of the HMAC-SHA256 signature of each request of a `webhook:` log sink. "+
			"Required when `--log-sink` names a webhook and you set no secret file. A space at the start or at the end "+
			"is part of the secret. The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. "+
			"A value of white space only counts as not set, and the server then reads the file variable.",
	).WithSensitive(),
	envSetting(
		"DUSTPAN_LOG_WEBHOOK_SECRET_FILE",
		"A file that holds the log webhook secret. Only its owner can read it. "+
			"A space at the start or at the end is part of the secret. The server ignores one final line "+
			"ending (LF or CR LF) of the file. It refuses a secret with a control character or a hidden character such as a byte order mark in it. "+
			"When you set both, `DUSTPAN_LOG_WEBHOOK_SECRET` wins.",
	).WithFilePath(),
	envSetting(
		"DUSTPAN_AUDIT_OTLP_HEADERS",
		"Extra headers of each request of an `otlp:` audit sink, as `Name=Value` items separated by "+
			"commas or line breaks. Percent-encode a value. Optional.",
	).WithSensitive(),
	envSetting(
		"DUSTPAN_AUDIT_OTLP_HEADERS_FILE",
		"A file that holds those headers. Only its owner can read it. "+
			"When you set both, `DUSTPAN_AUDIT_OTLP_HEADERS` wins.",
	).WithFilePath(),
	envSetting(
		"DUSTPAN_LOG_OTLP_HEADERS",
		"Extra headers of each request of an `otlp:` log sink, in the same form. Optional.",
	).WithSensitive(),
	envSetting(
		"DUSTPAN_LOG_OTLP_HEADERS_FILE",
		"A file that holds those headers. Only its owner can read it. "+
			"When you set both, `DUSTPAN_LOG_OTLP_HEADERS` wins.",
	).WithFilePath(),
	envSetting(
		"DUSTPAN_KEY_ENCRYPTION_KEY",
		"Required when you set no key file. The base64 text of 32 random bytes. `serve` stops before it opens the database when it has no key.",
	).WithSensitive(),
	envSetting(
		DevDataDirEnv,
		"The parent of the data directory of `dev`. The data directory is `dev` in it. `--ephemeral` "+
			"ignores it, and `--data-dir` wins over it.",
	).WithFilePath(),
	envSetting(
		DevAdminTokenEnv,
		"The administrator token of `dev`, in place of a token that `dev` makes. At least 32 bytes. "+
			"`dev` clears the variable from its environment after the read, and `dev.env` takes "+
			"the token from the variable in the shell that loads it.",
	).WithSensitive(),

	stringSetting(
		history.PlanRetentionFlag, history.PlanRetentionEnv, retentionDefault,
		"how long a stored plan stays, from 24h to 87600h ("+history.PlanRetentionEnv+")",
		"`"+retentionDefault+"` (400 days). A Go duration from `24h` to `87600h`. Each plan records its end of "+
			"retention when it is made, so a change applies to later plans. The server does not redact the plans of a "+
			"namespace with an active IP allowlist",
	).WithFile(history.PlanRetentionFlag),
	stringSetting(
		history.JobLogRetentionFlag, history.JobLogRetentionEnv, retentionDefault,
		"how long a version of a job log stays, from 24h to 87600h ("+history.JobLogRetentionEnv+")",
		"`"+retentionDefault+"` (400 days). A Go duration from `24h` to `87600h`. Each log version records its "+
			"end of retention when it is made, so a change applies to later versions. The server does not redact the "+
			"logs of a namespace with an active IP allowlist",
	).WithFile(history.JobLogRetentionFlag),
	stepInput("DUSTPAN_JOB_ID", "The ID of the job that the step belongs to."),
	stepInput("DUSTPAN_PHASE", "The name of the phase of the job that the step belongs to."),
	stepInput("DUSTPAN_STEP", "The name of the step."),
	stepInput("DUSTPAN_UNIT", "The unit that the job runs on."),
	stepInput("DUSTPAN_NAMESPACE", "The namespace of the unit."),
	stepInput("DUSTPAN_COMMIT", "The commit of the source that the job runs."),
	stepInput("DUSTPAN_SERVER_URL", "The URL of the server that the step calls."),
	stepInput(
		"DUSTPAN_SWEEP_REPORT",
		"Set for the command of a cloud sweep only: the path of the JSON Lines file that the command writes "+
			"its report to. The launcher uploads the file when the command ends.",
	),
	stepInput(
		"DUSTPAN_HELPER_SOCKET",
		"Set for a tool step only: the path of the Unix socket on which the launcher answers its helpers "+
			"for OpenTofu and git. The variable holds a path.",
	),
}

// stepInput declares a variable that the launcher sets for the process of a
// step: the variable and its reference description. The server does not read
// it, so it has no flag, and it holds no credential.
func stepInput(env, doc string) *Setting {
	return envSetting(env, doc).WithStepInput()
}
