package cli

// ServeSynopsis is the one-line synopsis of the serve command.
const ServeSynopsis = "Run the server with the built-in adapters."

// ServeFlags holds the flag names of the serve command in reference order:
// the configuration file, then the database, installation, network, storage, key
// and limit settings.
func ServeFlags() []*Setting {
	return SettingsFor(append(append([]string{
		"config",
		"database",
		"database-allow-wide-file-mode",
		AllowInsecureDatabaseFlag,
		"installation",
		"components",
		"instance-name",
		"listen",
		"console-dir",
		"allowed-origins",
		"console-content-type-options",
		"console-frame-options",
		"console-csp",
		"console-hsts",
		"tls-cert",
		"tls-key",
		"allow-tls12",
		"tls12-destinations",
		"public-url",
		AllowPlainHTTPFlag,
		"issuer-base-url",
		"trusted-proxies",
		"trusted-proxy-header",
		"ip-allowlists",
		"fresh-auth-enabled",
		"git-host-allowed-ranges",
		"allow-plain-connections",
		"egress-public-only",
		"profile-provider-networks",
		"profile-ca-certificates",
		"branding-preset",
		"log-level",
		"log-format",
		"log-sink",
		"blob-dir",
		"blob-store",
		"blob-cache-bytes",
		"s3-endpoint",
		"s3-region",
		"backup-target",
		UnsafeAllowDevBackupsFlag,
		"key-encryption-key-file",
		"password-hash-memory-budget-kib",
		"max-checkpoint-bytes",
		"checkpoint-delta-cutoff",
		"disable-pulumi-journaling",
		"max-secret-batch-bytes",
		"max-state-bytes",
		"max-body-bytes-in-flight",
		"max-plugin-spools",
		"max-plugin-spools-per-principal",
		"audit-chain",
		"audit-checkpoints",
		"audit-signing-key-file",
		"audit-verify-keys-file",
		"soft-delete-retention",
		"plan-retention",
		"job-log-retention",
		"audit-sink",
		"audit-sink-allowed-ranges",
		"destination-ports",
	}, signInServeFlags()...), ldapServeFlags()...)...)
}

// signInServeFlags returns the flags of the sign-in providers other than LDAP,
// in reference order.
func signInServeFlags() []string {
	return []string{
		"cas-allowed-ranges",
		"header-allowed-ranges",
		"oidc-issuer",
		"oidc-provider",
		"oidc-display-name",
		"oidc-client-id",
		"oidc-scopes",
		"oidc-no-auto-create",
	}
}

// ldapServeFlags answers the flags of the static LDAP sign-in provider, in
// reference order. They close the list of the serve flags.
func ldapServeFlags() []string {
	return []string{
		"ldap-url",
		"ldap-provider",
		"ldap-display-name",
		"ldap-start-tls",
		"ldap-ca-file",
		"ldap-allowed-ranges",
		"ldap-bind-dn",
		"ldap-base-dn",
		"ldap-user-filter",
		"ldap-user-name-attribute",
		"ldap-email-attribute",
		"ldap-name-attribute",
		"ldap-subject",
		"ldap-subject-failure-limit",
		"ldap-disabled-attribute",
		"ldap-disabled-mask",
		"ldap-disabled-values",
		"ldap-groups",
		"ldap-group-base-dn",
		"ldap-group-filter",
		"ldap-group-member-attribute",
		"ldap-group-member-of-attribute",
		"ldap-group-name-attribute",
		"ldap-no-auto-create",
		"stored-ldap-allowed-ranges",
		"stored-ldap-password-refs",
	}
}

// ServeCommand answers the serve row of the command table with run: serve
// opens the stores, so only cmd/opendustpan passes its run function.
func ServeCommand(run RunFunc) Command {
	return Command{
		Path:     []string{commandServe},
		Synopsis: ServeSynopsis,
		Settings: ServeFlags(),
		Run:      run,
	}
}

// ServeSettings answers every setting that serve reads, in log order: the
// serve flags, then the settings that only an environment variable or the
// configuration file sets. Serve logs each of them at start and writes each of
// them to the start entry of the audit log.
func ServeSettings() []*Setting {
	return append(ServeFlags(),
		mustEnv("DUSTPAN_ADMIN_TOKEN"),
		mustEnv("DUSTPAN_ADMIN_TOKEN_FILE"),
		mustEnv("DUSTPAN_KEY_ENCRYPTION_KEY"),
		mustEnv("DUSTPAN_OIDC_CLIENT_SECRET"),
		mustEnv("DUSTPAN_OIDC_CLIENT_SECRET_FILE"),
		mustEnv("DUSTPAN_LDAP_BIND_PASSWORD"),
		mustEnv("DUSTPAN_LDAP_BIND_PASSWORD_FILE"),
		mustEnv("DUSTPAN_AUDIT_WEBHOOK_SECRET"),
		mustEnv("DUSTPAN_AUDIT_WEBHOOK_SECRET_FILE"),
		mustEnv("DUSTPAN_LOG_WEBHOOK_SECRET"),
		mustEnv("DUSTPAN_LOG_WEBHOOK_SECRET_FILE"),
		mustEnv("DUSTPAN_AUDIT_OTLP_HEADERS"),
		mustEnv("DUSTPAN_AUDIT_OTLP_HEADERS_FILE"),
		mustEnv("DUSTPAN_LOG_OTLP_HEADERS"),
		mustEnv("DUSTPAN_LOG_OTLP_HEADERS_FILE"),
	)
}
