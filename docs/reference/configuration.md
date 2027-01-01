# Configuration

`opendustpan serve` reads each setting from a flag, from an environment
variable or from the configuration file. A flag wins over its variable, and
a variable wins over the file. A variable that is empty or holds only
spaces is not set, so the next layer wins. `opendustpan serve --help` prints
the same list.

## Server settings

| Flag | Environment | File key | Default |
| --- | --- | --- | --- |
| `--config` | `DUSTPAN_CONFIG` | (none) | (none) |
| `--database` | `DUSTPAN_DATABASE` | `database` | (none: `serve` stops without it). `sqlite:<path>` or `postgres://...` for PostgreSQL 18 or later. The server checks the failover settings of the URL, for example `target_session_attrs` and `pool_max_conn_lifetime`. It sets a default for each one that the URL does not name: see [Database settings for a failover](../guides/several-instances.md#database-settings-for-a-failover). The server refuses `sslmode=prefer`, `sslmode=allow` and a URL with no `sslmode`, because these modes can fall back to plain text: set `sslmode=verify-full`, see [TLS versions](tls.md#postgresql-urls-that-can-fall-back-to-plain-text). Without `--allow-insecure-database`, it also refuses each host that does not use `sslmode=verify-full`, see [TLS versions](tls.md#postgresql-transport). With `sqlite:<path>`, the server makes the database file with mode 0600. It refuses to start when the group or others can access the database file, `<path>-wal` or `<path>-shm`. The error names the file. Run `chmod 600` on each of the three files. You can also change the mount permissions of the volume (Docker or Kubernetes), so that only the owner can access the files. `serve` with `--database-allow-wide-file-mode` starts anyway. The host command has no such flag. The server also checks each file that SQLite opens (the database file, `<path>-wal` and each rollback journal) on the open file, not only on the path. So a file that another process puts at the path after the check is refused too. |
| `--database-allow-wide-file-mode` | `DUSTPAN_DATABASE_ALLOW_WIDE_FILE_MODE` | `database-allow-wide-file-mode` | (none: off). Set `true` only when you accepted the risk and cannot change the mode, for example on a volume with fixed permissions. The server then starts on a database file, `<path>-wal` or `<path>-shm` that the group or others can access. It writes one warning with the path and the mode of each such file at each start. Every other file check stays. The server still makes a new file with mode 0600. It still refuses a file that is not a regular file. It still refuses a link in place of the `-wal` or `-shm` file. It still refuses a staged restore file with a wider mode. It has no effect with a PostgreSQL database |
| `--allow-insecure-database` | `DUSTPAN_ALLOW_INSECURE_DATABASE` | `database.allowInsecureTransport` | (none: off). Without it, `serve` and `host create-temp-admin` refuse to start unless each host of a PostgreSQL `--database` URL uses `sslmode=verify-full`. Set `true` only for a local test database or a trusted network: the server then accepts `sslmode=verify-ca`, `sslmode=require`, `sslmode=disable` and a Unix socket. It never accepts `sslmode=allow`, `sslmode=prefer` or a URL with no `sslmode`. The server writes a warning to the log at each start with it. The settings resource shows the effective mode as `database.postgres.tlsMode`. It has no effect with a SQLite database |
| `--installation` | `DUSTPAN_INSTALLATION` | `installation` | `local` |
| `--components` | `DUSTPAN_COMPONENTS` | `components` | `all` (or a comma-separated list of `api` and `worker`). `api` runs each HTTP route and starts durable operations, but never claims one. `worker` runs the durable operations, the schedules, the audit shipper and the audit chain check. A process that runs `worker` without `api` answers 404 on each route except the probes and the metrics route. An unknown name stops the start. See the several instances guide (docs/guides/several-instances.md) |
| `--instance-name` | `DUSTPAN_INSTANCE_NAME` | `instance-name` | (none): the version row uses the instance ID, which each start makes new. 1 to 64 lowercase letters, digits, dots and dashes. The name starts and ends with a letter or a digit, and does not start with `ins-`. With a name, the version row of the process uses the name in place of the instance ID. So a restart after a crash replaces its own row. Give each process its own name, for example its pod name. Two processes that run with the same name replace and delete the row of the other. The leases and the claims of the process keep the instance ID of each start. See the several instances guide (docs/guides/several-instances.md) |
| `--listen` | `DUSTPAN_LISTEN` | `listen` | `:8080` |
| `--console-dir` | `DUSTPAN_CONSOLE_DIR` | `console-dir` | (none) |
| `--allowed-origins` | `DUSTPAN_ALLOWED_ORIGINS` | `allowed-origins` | (none). A comma-separated list. Each origin is a scheme (`http` or `https`), a host and an optional port, in lower case with an ASCII (punycode) host. The host is an IP address or a DNS name of letters, digits and hyphens. The port is a number from 1 to 65535. It has no default port, user information, path, query or fragment. The server refuses `null` and `*`. A listed origin gets CORS headers on `/api/`, with `Access-Control-Expose-Headers: Retry-After, ETag, Idempotent-Replayed` on answers to requests. |
| `--console-content-type-options` | `DUSTPAN_CONSOLE_CONTENT_TYPE_OPTIONS` | `console-content-type-options` | (none: the server sends `nosniff`). A value is sent as given. `off` (in any case) sends no header. It applies to the console files only. |
| `--console-frame-options` | `DUSTPAN_CONSOLE_FRAME_OPTIONS` | `console-frame-options` | (none: the server sends `DENY`). A value is sent as given. `off` (in any case) sends no header. It applies to the console files only. |
| `--console-csp` | `DUSTPAN_CONSOLE_CSP` | `console-csp` | (none: the server sends `default-src 'self'; connect-src 'self' <each allowed origin>; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`). `connect-src` follows `--allowed-origins`: a console that calls another API origin needs that origin listed there. A value is sent as given. `off` (in any case) sends no header. It applies to the console files only. |
| `--console-hsts` | `DUSTPAN_CONSOLE_HSTS` | `console-hsts` | (none: the server sends `max-age=31536000` when it serves TLS, and nothing without TLS). A value is sent as given. `off` (in any case) sends no header. The server never sends it without `--tls-cert`. It applies to the console files only. |
| `--tls-cert` | `DUSTPAN_TLS_CERT` | `tls-cert` | (none, with `--tls-key`) |
| `--tls-key` | `DUSTPAN_TLS_KEY` | `tls-key` | (none, with `--tls-cert`) |
| `--allow-tls12` | `DUSTPAN_ALLOW_TLS12` | `tls.allowTLS12` | (none: off, so the listener uses TLS 1.3 only). Set `true` to allow TLS 1.2 on the listener and on all outgoing connections of the server. These are PostgreSQL, the S3 blob store and backup target, outgoing HTTPS requests, the OpenID Connect and OAuth sign-in clients, LDAP and syslog. The server never retries a connection with TLS 1.2 by itself. The [TLS reference page](tls.md) lists the connections that this covers. |
| `--tls12-destinations` | `DUSTPAN_TLS12_DESTINATIONS` | `tls.tls12Destinations` | (none). Each key is an exact `host:port`, for example `ldap.corp.example:636`. Each key allows TLS 1.2 for that destination. The server refuses a wildcard, a CIDR range or a key with no port, and stops at start. A key does not change the listener. The [TLS reference page](tls.md) lists the connections that this covers. |
| `--public-url` | `DUSTPAN_PUBLIC_URL` | `public-url` | (none) |
| `--allow-plain-http` | `DUSTPAN_ALLOW_PLAIN_HTTP` | `allow-plain-http` | (none: off). Without it, `serve` refuses to start when `--listen` is not a loopback address, `--tls-cert` is not set and `--public-url` is not an `https` URL. Set `true` only in a trusted network: tokens and state then go over the network with no encryption. The server writes a warning to the log at each start with it. `dev` does not read it |
| `--issuer-base-url` | `DUSTPAN_ISSUER_BASE_URL` | `issuer-base-url` | (none: the issuer uses `--public-url`. With neither setting, the issuer is off) |
| `--trusted-proxies` | `DUSTPAN_TRUSTED_PROXIES` | `trusted-proxies` | (none: the server uses the address of the TCP peer only) |
| `--trusted-proxy-header` | `DUSTPAN_TRUSTED_PROXY_HEADER` | `trusted-proxy-header` | `x-forwarded-for` (or `forwarded`) |
| `--ip-allowlists` | `DUSTPAN_IP_ALLOWLISTS` | `ipAllowlist.enabled` | (none: no lock). Without the option, an administrator turns the lists on with the setting `ipAllowlist.enabled`. `true` locks the switch on and `false` locks it off, so the setting does not change until the next start. A namespace opts in with its own list. The list applies to the bootstrap admin token too. The server needs `--trusted-proxies` and `--trusted-proxy-header` when a proxy sits in front of it, or every client reads as the address of the proxy. See Recovery in docs/explanation/security-model.md for the recovery path. |
| `--fresh-auth-enabled` | `DUSTPAN_FRESH_AUTH_ENABLED` | `freshAuthEnabled` | (none: no lock). Without the option, an administrator changes the setting `freshAuthEnabled`, which is off by default. `true` locks the setting on and `false` locks it off, and the settings API then refuses a change of it. A server with no console sign-in refuses the change from on to off through the API. Use this option to turn the setting off there. See Recovery in docs/explanation/security-model.md for the recovery path. |
| `--git-host-allowed-ranges` | `DUSTPAN_GIT_HOST_ALLOWED_RANGES` | `git-host-allowed-ranges` | (none: a connection reaches public addresses only). Set the range of a GitHub Enterprise Server on a private network, for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, also inside a range. It checks this when a person sets an address and at each call. |
| `--allow-plain-connections` | `DUSTPAN_ALLOW_PLAIN_CONNECTIONS` | `egress.allowPlainConnections` | (none: off). Set `true` only in a trusted network. An LDAP bind or an SMTP login then sends its password with no encryption. The settings resource also holds it, and a value from a flag, a variable or this file locks it |
| `--egress-public-only` | `DUSTPAN_EGRESS_PUBLIC_ONLY` | `egress-public-only` | (none: off). This version stores the flag. The flag has no effect yet. |
| `--profile-provider-networks` | `DUSTPAN_PROFILE_PROVIDER_NETWORKS` | `profileProviderNetworks` | (none: a profile provider reaches public addresses only). Entries joined with `;`. Each entry is a CIDR range or a `host:port`, then `=` and the namespaces that can use it. Give the namespace IDs joined with `,`, or `*` for each namespace, for example `vault.internal:8200=ns-a1b2;10.20.0.0/16=*`. An entry opens private-network addresses only. These are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, also inside a range. It checks the resolved address of each connection. A change that opens a destination for a namespace needs a fresh sign-in step. The settings resource also holds it, and a value from a flag, a variable or this file locks it. This version stores the setting. No profile provider calls the network yet. |
| `--profile-ca-certificates` | `DUSTPAN_PROFILE_CA_CERTIFICATES` | `profileCACertificates` | (none: a profile provider call trusts the system roots only). A PEM bundle of at most 16 CA certificates, encoded with base64 on one line, for example the output of `base64 -w0 ca.pem`. The server refuses a block that is not a certificate, a certificate that is not a CA and text outside the blocks. There is no option to skip the check of a certificate. A change that adds a certificate needs a fresh sign-in step. The settings resource also holds it, and a value from a flag, a variable or this file locks it. This version stores the setting. No profile provider calls the network yet. |
| `--branding-preset` | `DUSTPAN_BRANDING_PRESET` | `branding.preset` | (none: the console shows its standard palette). A name of lower-case letters, digits and hyphens, at most 32 characters. The settings resource also holds it, and a value from a flag, a variable or this file locks it |
| `--log-level` | `DUSTPAN_LOG_LEVEL` | `log-level` | `info` (or `debug`, `warn`, `error`) |
| `--log-format` | `DUSTPAN_LOG_FORMAT` | `log-format` | `json` (or `text`) |
| `--log-sink` | `DUSTPAN_LOG_SINK` | `log-sink` | (none: stderr). For example `stderr syslog+tls://logs.example:6514` |
| `--blob-dir` | `DUSTPAN_BLOB_DIR` | `blob-dir` | `blobs` next to the SQLite file, or `./blobs` for PostgreSQL |
| `--blob-store` | `DUSTPAN_BLOB_STORE` | `blob-store` | `fs` (the directory in `--blob-dir`), or `s3://<bucket>[/<prefix>]` |
| `--blob-cache-bytes` | `DUSTPAN_BLOB_CACHE_BYTES` | `blob-cache-bytes` | `0`: no cache. The cache keeps only blobs that are written once: OpenTofu state versions. One blob takes at most one eighth of the cache |
| `--s3-endpoint` | `DUSTPAN_S3_ENDPOINT` | `s3-endpoint` | (none: AWS) |
| `--s3-region` | `DUSTPAN_S3_REGION` | `s3-region` | `us-east-1` |
| `--backup-target` | `DUSTPAN_BACKUP_TARGET` | `backup-target` | (none: no backups), or `dir:/path` or `s3://<bucket>[/<prefix>]` |
| `--unsafe-allow-restoring-dev-installation-backups-into-production` | (none) | (none) | false. Only the flag sets it. No variable and no configuration file key sets it. The server writes one warning to the log at each start with the flag. Without it, a production installation refuses to restore a backup of a dev installation. A restore of any backup deletes the dev users and their data from the staged data |
| `--key-encryption-key-file` | `DUSTPAN_KEY_ENCRYPTION_KEY_FILE` | `key-encryption-key-file` | (none: `serve` stops without a key). Make a file with `opendustpan key generate --out <path>` |
| `--password-hash-memory-budget-kib` | `DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB` | `password.hashMemoryBudgetKiB` | `81920` (80 MiB). At least `65536` (64 MiB), so one hash at the highest memory cost always fits. A password sign-in that finds no room waits at most 2 seconds and then answers `429` |
| `--max-checkpoint-bytes` | `DUSTPAN_MAX_CHECKPOINT_BYTES` | `max-checkpoint-bytes` | `33554432` (32 MiB), the largest Pulumi checkpoint. `0` means the same as `33554432`. |
| `--checkpoint-delta-cutoff` | `DUSTPAN_CHECKPOINT_DELTA_CUTOFF` | `checkpoint-delta-cutoff` | `1048576` (1 MiB). `0` turns delta checkpoint uploads off |
| `--disable-pulumi-journaling` | `DUSTPAN_DISABLE_PULUMI_JOURNALING` | `disable-pulumi-journaling` | (none: journaling on). Set `true` to make the Pulumi CLI save checkpoints |
| `--max-secret-batch-bytes` | `DUSTPAN_MAX_SECRET_BATCH_BYTES` | `max-secret-batch-bytes` | `33554432` (32 MiB), the largest batch of Pulumi secrets. `0` means the same as `33554432`. A batch also has at most 100,000 values, and no setting changes this. |
| `--max-state-bytes` | `DUSTPAN_MAX_STATE_BYTES` | `max-state-bytes` | `33554432` (32 MiB), the largest OpenTofu state. `0` means the same as `33554432`. |
| `--max-body-bytes-in-flight` | `DUSTPAN_MAX_BODY_BYTES_IN_FLIGHT` | `max-body-bytes-in-flight` | `134217728` (128 MiB) of large request bodies of the Pulumi CLI and OpenTofu at the same time. The server can use several times this memory, because it also holds the decoded values and the answers. The budget covers OpenTofu state uploads as well, and the read of the state in the delete of an OpenTofu workspace. An upload whose OpenTofu state has a large outputs document asks for more budget as the document grows. One encrypted state with 16 MiB of outputs takes about 72 MiB of the budget. Installations with large outputs should raise this value. An upload that can never fit answers 413. One person gets at most one half of the budget, but the only running request of a person can use more. |
| `--max-plugin-spools` | `DUSTPAN_MAX_PLUGIN_SPOOLS` | `max-plugin-spools` | `8` plugin downloads at the same time. `0` means the same as `8`. Each download holds a temporary file of up to 512 MiB until the send ends. The spools hold up to 4 GiB of disk with the default: the number of slots times 512 MiB. A download over the bound answers 503 with `Retry-After`. |
| `--max-plugin-spools-per-principal` | `DUSTPAN_MAX_PLUGIN_SPOOLS_PER_PRINCIPAL` | `max-plugin-spools-per-principal` | `2` plugin downloads at the same time for each principal. `0` means the same as `2`. A value above `--max-plugin-spools` has no more effect than that bound. A principal that holds all of its slots gets 503 with `Retry-After`, and the other principals keep the free slots. A download with a signed URL has no principal and counts against `--max-plugin-spools` only. |
| `--audit-chain` | `DUSTPAN_AUDIT_CHAIN` | `audit-chain` | `on`. `off` turns the chain off. A change starts the server in maintenance mode until a person approves it in the console |
| `--audit-checkpoints` | `DUSTPAN_AUDIT_CHECKPOINTS` | `audit-checkpoints` | (none: off). Set `true` to sign checkpoints. Needs `--audit-chain=on` and a signing key file |
| `--audit-signing-key-file` | `DUSTPAN_AUDIT_SIGNING_KEY_FILE` | `audit-signing-key-file` | (none) |
| `--audit-verify-keys-file` | `DUSTPAN_AUDIT_VERIFY_KEYS_FILE` | `audit-verify-keys-file` | (none) |
| `--soft-delete-retention` | `DUSTPAN_SOFT_DELETE_RETENTION` | `soft-delete-retention` | `720h` (30 days). A Go duration of at least `1h`, for example `168h`. A delete records the end of its retention, so a change applies to later deletes |
| `--plan-retention` | `DUSTPAN_PLAN_RETENTION` | `plan-retention` | `9600h` (400 days). A Go duration from `24h` to `87600h`. Each plan records its end of retention when it is made, so a change applies to later plans. The server does not redact the plans of a namespace with an active IP allowlist |
| `--job-log-retention` | `DUSTPAN_JOB_LOG_RETENTION` | `job-log-retention` | `9600h` (400 days). A Go duration from `24h` to `87600h`. Each log version records its end of retention when it is made, so a change applies to later versions. The server does not redact the logs of a namespace with an active IP allowlist |
| `--audit-sink` | `DUSTPAN_AUDIT_SINK` | `audit-sink` | (none: no sink). For example `siem=syslog+tls://logs.example:6514 blob:audit` |
| `--audit-sink-allowed-ranges` | `DUSTPAN_AUDIT_SINK_ALLOWED_RANGES` | `audit-sink-allowed-ranges` | (none: a sink reaches public addresses only). Set the range of a receiver on a private network, for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, also inside a range. It checks this at the start and at each connection. The setting applies to `--audit-sink` and `--log-sink`. |
| `--destination-ports` | `DUSTPAN_DESTINATION_PORTS` | `destination-ports` | (none: port 443 only). For example `8443,9443` |
| `--cas-allowed-ranges` | `DUSTPAN_CAS_ALLOWED_RANGES` | `cas.allowedRanges` | (none: a connection reaches public addresses only). Set the range of a CAS server on a private network, for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, also inside a range. It checks this when a person sets the server address and at each connection. |
| `--header-allowed-ranges` | `DUSTPAN_HEADER_ALLOWED_RANGES` | `header.allowedRanges` | (none: a connection reaches public addresses only). Set the range of the trusted-header sign-in provider on a private network, for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, also inside a range. It checks this when a person sets the provider and at each connection. |
| `--oidc-issuer` | `DUSTPAN_OIDC_ISSUER` | `oidc-issuer` | (none: no console sign-in). The identity of a person does not hold the issuer. To use another issuer, also set a new `--oidc-provider`. Else a person of the new issuer gets the principal of a person of the old issuer with the same `sub`. The issuer has no user name or password, no query and no fragment. |
| `--oidc-provider` | `DUSTPAN_OIDC_PROVIDER` | `oidc-provider` | (none). The ID is part of the identity of each person who signs in: the subject `<provider ID>:<sub>`. A principal with that subject, a local one too, is the principal of that person. Never change the ID after the first sign-in. A new issuer needs a new ID. The IDs `dev`, `housekeeping`, `identity-provider`, `local`, `namespace-principal`, `scim-token`, `sign-in`, `system` and `token` are reserved: the server refuses them at start. |
| `--oidc-display-name` | `DUSTPAN_OIDC_DISPLAY_NAME` | `oidc-display-name` | (the provider ID) |
| `--oidc-client-id` | `DUSTPAN_OIDC_CLIENT_ID` | `oidc-client-id` | (none) |
| `--oidc-scopes` | `DUSTPAN_OIDC_SCOPES` | `oidc-scopes` | `profile,email` |
| `--oidc-no-auto-create` | `DUSTPAN_OIDC_NO_AUTO_CREATE` | `oidc-no-auto-create` | false |
| `--ldap-url` | `DUSTPAN_LDAP_URL` | `ldap.url` | (none: no LDAP sign-in). The server binds to this host as the service account and as each person who signs in. A connection with no TLS is refused, also to a loopback IP address: use ldaps:// or StartTLS. With `egress.allowPlainConnections` on, a connection with no TLS to a host that the egress rules allow is accepted. |
| `--ldap-provider` | `DUSTPAN_LDAP_PROVIDER` | `ldap.provider` | (none). The ID is part of the identity of each person who signs in: the subject `<provider ID>:<subject>`. Never change the ID after the first sign-in. Another directory needs another ID. The IDs `dev`, `housekeeping`, `identity-provider`, `local`, `namespace-principal`, `scim-token`, `sign-in`, `system` and `token` are reserved: the server refuses them at start. |
| `--ldap-display-name` | `DUSTPAN_LDAP_DISPLAY_NAME` | `ldap.displayName` | (the provider ID) |
| `--ldap-start-tls` | `DUSTPAN_LDAP_START_TLS` | `ldap.startTLS` | false |
| `--ldap-ca-file` | `DUSTPAN_LDAP_CA_FILE` | `ldap.caFile` | (none: the system roots) |
| `--ldap-allowed-ranges` | `DUSTPAN_LDAP_ALLOWED_RANGES` | `ldap.allowedRanges` | (none: a connection reaches public addresses only). Set the range of a directory on a private network, for example `10.20.0.0/16`. A range opens private-network addresses only. These are RFC 1918 and unique local addresses. An IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. The server always refuses loopback, link-local, cloud metadata, unspecified and multicast addresses, also inside a range. It checks the address at each connection. |
| `--ldap-bind-dn` | `DUSTPAN_LDAP_BIND_DN` | `ldap.bindDN` | (none) |
| `--ldap-base-dn` | `DUSTPAN_LDAP_BASE_DN` | `ldap.baseDN` | (none) |
| `--ldap-user-filter` | `DUSTPAN_LDAP_USER_FILTER` | `ldap.userFilter` | (none). The server escapes the user name before it puts it in place of `{user}`. |
| `--ldap-user-name-attribute` | `DUSTPAN_LDAP_USER_NAME_ATTRIBUTE` | `ldap.userNameAttribute` | (none: no user name). The server never takes the name that the person typed as the user name of the directory. |
| `--ldap-email-attribute` | `DUSTPAN_LDAP_EMAIL_ATTRIBUTE` | `ldap.emailAttribute` | (none: no email) |
| `--ldap-name-attribute` | `DUSTPAN_LDAP_NAME_ATTRIBUTE` | `ldap.nameAttribute` | (none: no name) |
| `--ldap-subject` | `DUSTPAN_LDAP_SUBJECT` | `ldap.subject` | `entryUUID`. Use `objectGUID` for Active Directory. The server refuses each other attribute. The subject must not change when a person changes a name or an email. |
| `--ldap-subject-failure-limit` | `DUSTPAN_LDAP_SUBJECT_FAILURE_LIMIT` | `ldap.subjectFailureLimit` | `5`. A value from 1 to 100. The count of one person from one source locks the person after 10 failures. The count from every source locks the person after this limit. |
| `--ldap-disabled-attribute` | `DUSTPAN_LDAP_DISABLED_ATTRIBUTE` | `ldap.disabledAttribute` | (none: the server reads no such value) |
| `--ldap-disabled-mask` | `DUSTPAN_LDAP_DISABLED_MASK` | `ldap.disabledMask` | (none: compare the values of `ldap.disabledValues`) |
| `--ldap-disabled-values` | `DUSTPAN_LDAP_DISABLED_VALUES` | `ldap.disabledValues` | (none) |
| `--ldap-groups` | `DUSTPAN_LDAP_GROUPS` | `ldap.groups` | `off`. With groups on, a person with no group cannot sign in. This version reads the groups and applies no membership. |
| `--ldap-group-base-dn` | `DUSTPAN_LDAP_GROUP_BASE_DN` | `ldap.groupBaseDN` | (none) |
| `--ldap-group-filter` | `DUSTPAN_LDAP_GROUP_FILTER` | `ldap.groupFilter` | (none) |
| `--ldap-group-member-attribute` | `DUSTPAN_LDAP_GROUP_MEMBER_ATTRIBUTE` | `ldap.groupMemberAttribute` | (none) |
| `--ldap-group-member-of-attribute` | `DUSTPAN_LDAP_GROUP_MEMBER_OF_ATTRIBUTE` | `ldap.groupMemberOfAttribute` | (none) |
| `--ldap-group-name-attribute` | `DUSTPAN_LDAP_GROUP_NAME_ATTRIBUTE` | `ldap.groupNameAttribute` | (none) |
| `--ldap-no-auto-create` | `DUSTPAN_LDAP_NO_AUTO_CREATE` | `ldap.noAutoCreate` | false |
| `--stored-ldap-allowed-ranges` | `DUSTPAN_STORED_LDAP_ALLOWED_RANGES` | `storedLDAP.allowedRanges` | (none: a connection reaches public addresses only). An administrator who makes an LDAP provider through the API cannot change this list. The limits of a range are those of `--ldap-allowed-ranges`. |
| `--stored-ldap-password-refs` | `DUSTPAN_STORED_LDAP_PASSWORD_REFS` | `storedLDAP.passwordRefs` | (none: the server refuses each LDAP provider of the API). Each entry has the form `<directory URL>=<reference>`, and the password goes only to a directory with this scheme, host and port. The list holds references and no password. The server reads each variable at the start and clears it. It reads a file at each sign-in, so a new password in a file needs no restart. The start log does not show the list, because an operator can write a password there by mistake. |

With journaling on, the server refuses to complete an update with
`succeeded` while the server has not stored a journal batch of the update. The
server does not detect a missing last batch: if the last journal batch of an
update is never sent, complete does not refuse it. Cancel the update when its
batches stop arriving.

### A record with no text of a library

The Go libraries of the server and of the commands write some lines to a log of
their own. Such a line can hold bytes of a request or of an answer, and these
bytes can hold a token. The server and the commands do not write that text. They
write one warning in its place:

- the message `a library wrote a line to the default log, and this record leaves out its text`.
- `library_line`: the file and the line of the Go source, for example `transport.go:2668`.
- `dropped`: the count of the lines before it that got no record. The limit is 10 records in one minute.

A TLS handshake that fails at the server gives this record too. The record does
not hold the reason. Read the reason in the log of the client.

When a request handler panics, the server writes the ERROR line `a request handler panicked`.
The line has the request ID, the type of the panic value and the stack. It does not
hold the value.

## Configuration file

`--config` (`DUSTPAN_CONFIG`) names one YAML file. Each key in the file is
the file key of a setting in the table above, or `admin-token-file` for
`DUSTPAN_ADMIN_TOKEN_FILE`. A secret is never in the file: the file can
only name the file that holds it.

The server refuses a file that:

- is larger than 64 KiB,
- has an anchor or an alias,
- has a key two times,
- has a key that no setting declares,
- has a value of the wrong type.

A bool is only `true` or `false`. A string setting takes only a string, so
`no` stays the string `no`. An int setting takes only a decimal integer of
0 or more. A refused file stops the start. The error names the key and the
rule, never the value. For a key that no setting declares, it names the line.

A bool environment variable takes `true`, `false`, `1`, `0`, `t` or `f`, in any
letter case. An empty value is the same as an unset variable. Any other value,
for example `yes` or `on`, stops the start. Each other command, for example
`backup` or `host create-temp-admin`, stops too, before it sends a request or
opens a store. The error names the variable and the accepted values, never
the value.

A string value that YAML reads as a number, a bool or a date needs quotes,
for example `"8080"`, `"true"` or `"2026-10-14"`. The JSON shape of
the example below quotes each string.

The file refuses a `database` URL with a password. Set such a URL in
`DUSTPAN_DATABASE`, because a secret comes only from a variable or from a
file that a `*_FILE` key names. The `--database` flag refuses a URL with a
password too: `serve` stops with an error before it opens the database.
Use `DUSTPAN_DATABASE` instead.

At start, the server writes one INFO line for each setting, with its key,
its value and its layer: `flag`, `env`, `file` or `default`. The startup
record describes the startup inputs and the layer that won. It does not
include a value that only the database holds: such a setting has the layer
`default` as a database default. The [settings API](settings-api.md) shows
the effective value and its source. The record holds each declared setting,
including the six direct secret variables and the six variables that name
their files.

When more than one of `flag`, `env` and `file` sets a key, the server writes
one WARN line for that key, also when the values are equal. The line names
the winning layer and each layer that lost. For a sensitive setting, a
line shows only `set` or `not set`, never the value. The sensitive settings
are the database URL and the secrets. Each other URL setting refuses a URL
with a user name, a password, a query or a fragment, so the log can show its
value. A setting that holds a file path also shows only `set` or `not set`,
for example `--key-encryption-key-file` or `--tls-key`. The WARN line shows
only the value that applies. Each losing value shows as `set`. For a
setting that may show and compare a value, `values` says whether the values
are `equal` or `different`. A sensitive setting and a file path show no
comparison.

A process shows the value only of a setting that it checked. Any other
setting shows as `set` with its layer, for example `--oidc-provider` in a
process with only the worker component, or the path of a key file that
changed at a reload. A setting that accepts every text, other than a file
path, shows its value with no check, for example `--console-csp`.
`--console-hsts`, `--console-frame-options`,
`--console-content-type-options` and `--s3-region` show a value of a known
form, and `set` for any other. `--oidc-client-id` always shows as `set`,
because a client secret in its place looks the same.

When a command refuses a setting, the error names the flag, the variable, the
layer and what to set. It never holds the value, a fragment of the value or a
hash of the value, because each setting can hold a secret that was put in the
wrong place. For example:

```text
invalid --log-level (DUSTPAN_LOG_LEVEL), set by the variable: use debug, info, warn or error
```

In a password in the database URL, encode each character that is not a letter
or a digit, for example `@` as `%40` and `/` as `%2F`. In the settings after
the `?`, write `;` as `%3B` and `#` as `%23`. A command refuses a database
URL in which the user part, the host, the port or a setting is not clear.

At the log level `warn` or `error`, the server does not write these INFO
lines: the level that the operator sets wins. The start audit entry (see
"Reload") records the whole configuration at each level.

### Reload

The server reloads the file on SIGHUP, and when its content changes. It
reads the file every 10 seconds and compares the SHA-256 of the content.
A flag and a variable change only at a restart. A reload checks the whole
file with the rules of the start. When the file fails a rule, the server
keeps the old configuration and writes one ERROR line that names the key
and the rule. The server writes one INFO line for each changed value, and
one audit entry with the channel `config-file` for the reload, with each
changed key. A setting that the settings API shows with `apply: live`, for example `freshAuthEnabled`,
applies at once. Each other setting applies at the next start. The log lines and the
audit entry show which one. The metrics `dustpan_config_reloads_total` and
`dustpan_config_last_reload_success` count the reloads.

A ConfigMap volume mounted with `subPath` never updates. Mount the whole
volume, so the poll sees the change.

At each start, the server also writes one audit entry with the channel
`startup` and each setting, with the rule for sensitive settings. The
entry is the startup record: it describes the startup inputs and the layer
that won, not the effective value of a setting that the database holds.
For a setting that only the database sets, the layer is `default` as a
database default. The [settings API](settings-api.md) shows the effective
value. The
[audit guide](../guides/audit-log.md) shows these entries.

This example uses the JSON shape with `#` comments. That text is valid
YAML.

```yaml
# opendustpan serve --config /etc/opendustpan/config.yaml
{
  # The name of this installation.
  "installation": "eu-west",
  "listen": ":8443",
  "public-url": "https://dustpan.example",
  "tls-cert": "/etc/opendustpan/tls.crt",
  "tls-key": "/etc/opendustpan/tls.key",
  "log-level": "info",
  "log-format": "json",
  # A bool is only true or false.
  "disable-pulumi-journaling": false,
  # An int is a decimal integer. 0 means the built-in limit.
  "max-state-bytes": 0,
  # The file holds the name of the token file, never a token.
  "admin-token-file": "/run/secrets/dustpan-admin-tokens"
}
```

## Secrets

No flag takes these values, because flags show in process lists.

| Environment | Value |
| --- | --- |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` | The S3 credentials. |
| `DUSTPAN_ADMIN_TOKEN` | Required when you set no token file. At least 32 bytes. Comma-separated tokens sign in as distinct administrators: `admin`, `admin-2`, and so on. A list has at most 32 tokens. `serve` refuses to start when a token moved to another position of the list. Give each CI job or runner that writes OpenTofu state its own token, because the server checks the lock holder by subject. Each token is a full administrator, and a change to the list needs a restart. The server clears the variable from its environment after the read. |
| `DUSTPAN_ADMIN_TOKEN_FILE` | A file that holds the tokens, one per line or comma-separated. Only its owner can read it. When you set both, `DUSTPAN_ADMIN_TOKEN` wins. |
| `DUSTPAN_KEY_ENCRYPTION_KEY` | Required when you set no key file. The base64 text of 32 random bytes. `serve` stops before it opens the database when it has no key. |
| `DUSTPAN_KEY_ENCRYPTION_KEY_FILE` | A file that holds that value. Only its owner can read it. |
| `DUSTPAN_OIDC_CLIENT_SECRET` | The client secret of the server at the OpenID Connect provider. Required when you set `--oidc-issuer` and no secret file. A space at the start or at the end is part of the secret. The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. A value of white space only counts as not set, and the server then reads the file variable. When you set both, this variable wins over `DUSTPAN_OIDC_CLIENT_SECRET_FILE`. |
| `DUSTPAN_OIDC_CLIENT_SECRET_FILE` | A file that holds the OpenID Connect client secret. Only its owner can read it. A space at the start or at the end is part of the secret. The server ignores one final line ending (LF or CR LF) of the file. It refuses a secret with a control character or a hidden character such as a byte order mark in it. When you set both, `DUSTPAN_OIDC_CLIENT_SECRET` wins. |
| `DUSTPAN_LDAP_BIND_PASSWORD` | The password of the service account of the LDAP sign-in. Required when you set `--ldap-url` and no password file. No flag and no configuration file key sets it. A space at the start or at the end is part of the password. The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. A value of white space only counts as not set, and the server then reads the file variable. |
| `DUSTPAN_LDAP_BIND_PASSWORD_FILE` | A file that holds the password of the service account of the LDAP sign-in. Only its owner can read it. A space at the start or at the end is part of the password. The server ignores one final line ending (LF or CR LF) of the file. It refuses a password with a control character or a hidden character such as a byte order mark in it. When you set both, `DUSTPAN_LDAP_BIND_PASSWORD` wins. |
| `DUSTPAN_AUDIT_WEBHOOK_SECRET` | The key of the HMAC-SHA256 signature of each request of a `webhook:` audit sink. Required when `--audit-sink` names a webhook and you set no secret file. A space at the start or at the end is part of the secret. The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. A value of white space only counts as not set, and the server then reads the file variable. |
| `DUSTPAN_AUDIT_WEBHOOK_SECRET_FILE` | A file that holds the webhook secret. Only its owner can read it. A space at the start or at the end is part of the secret. The server ignores one final line ending (LF or CR LF) of the file. It refuses a secret with a control character or a hidden character such as a byte order mark in it. When you set both, `DUSTPAN_AUDIT_WEBHOOK_SECRET` wins. |
| `DUSTPAN_LOG_WEBHOOK_SECRET` | The key of the HMAC-SHA256 signature of each request of a `webhook:` log sink. Required when `--log-sink` names a webhook and you set no secret file. A space at the start or at the end is part of the secret. The server uses the value exactly as it is. It refuses a value with a control character or a hidden character such as a byte order mark in it. A value of white space only counts as not set, and the server then reads the file variable. |
| `DUSTPAN_LOG_WEBHOOK_SECRET_FILE` | A file that holds the log webhook secret. Only its owner can read it. A space at the start or at the end is part of the secret. The server ignores one final line ending (LF or CR LF) of the file. It refuses a secret with a control character or a hidden character such as a byte order mark in it. When you set both, `DUSTPAN_LOG_WEBHOOK_SECRET` wins. |
| `DUSTPAN_AUDIT_OTLP_HEADERS` | Extra headers of each request of an `otlp:` audit sink, as `Name=Value` items separated by commas or line breaks. Percent-encode a value. Optional. |
| `DUSTPAN_AUDIT_OTLP_HEADERS_FILE` | A file that holds those headers. Only its owner can read it. When you set both, `DUSTPAN_AUDIT_OTLP_HEADERS` wins. |
| `DUSTPAN_LOG_OTLP_HEADERS` | Extra headers of each request of an `otlp:` log sink, in the same form. Optional. |
| `DUSTPAN_LOG_OTLP_HEADERS_FILE` | A file that holds those headers. Only its owner can read it. When you set both, `DUSTPAN_LOG_OTLP_HEADERS` wins. |

The server reads the files of `DUSTPAN_OIDC_CLIENT_SECRET_FILE`,
`DUSTPAN_LDAP_BIND_PASSWORD_FILE`, `DUSTPAN_AUDIT_WEBHOOK_SECRET_FILE`,
`DUSTPAN_LOG_WEBHOOK_SECRET_FILE`, `DUSTPAN_AUDIT_OTLP_HEADERS_FILE` and
`DUSTPAN_LOG_OTLP_HEADERS_FILE` with these rules. The file must be a regular
file of 64 KiB or less. A named pipe or a directory stops the start. A link in
the name of the file must point to a file in the same directory, for example
the links of a Kubernetes secret volume. A link to a file in another directory
stops the start.

After the start reads its settings, `serve` clears these variables from its own
environment, so that a child process does not inherit them: each variable in the
table above, each other sensitive setting, and the variables that a library or
a tool of the project reads and no setting declares (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `GITHUB_TOKEN`, `PGPASSWORD`, `PGSSLPASSWORD`).
`serve` logs at Info the count and the names of the variables that it cleared,
never a value. If `serve` cannot clear a variable, it does not start.
`serve` does not clear `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY`: the HTTP
client reads them at its first outbound request, which can come after the
clear. Keep a proxy password out of the environment of `serve`.

Make a key-encryption key with this command:

```sh
opendustpan key generate --out <path>
```

`serve` needs a key from the variable, or from the file in
`--key-encryption-key-file` (`DUSTPAN_KEY_ENCRYPTION_KEY_FILE`). It has
no default key file and makes no key. Without a key, `serve` stops before
it opens the database. Each start logs the path of the key file in use,
never the key. A key file in the directory of the SQLite file or of the
blobs makes `serve` log a warning, because a backup of the data holds that
key too. An operator who loses the key file loses every secret that the
key encrypts, and nobody can recover them.

## Variables of a step

The launcher sets these variables for the process of each step of a job. The
server does not read them, and no flag or file key sets them. A step cannot
set a variable with the prefix `DUSTPAN_`: the launcher refuses it.

| Environment | Value |
| --- | --- |
| `DUSTPAN_JOB_ID` | The ID of the job that the step belongs to. |
| `DUSTPAN_PHASE` | The name of the phase of the job that the step belongs to. |
| `DUSTPAN_STEP` | The name of the step. |
| `DUSTPAN_UNIT` | The unit that the job runs on. |
| `DUSTPAN_NAMESPACE` | The namespace of the unit. |
| `DUSTPAN_COMMIT` | The commit of the source that the job runs. |
| `DUSTPAN_SERVER_URL` | The URL of the server that the step calls. |
| `DUSTPAN_SWEEP_REPORT` | Set for the command of a cloud sweep only: the path of the JSON Lines file that the command writes its report to. The launcher uploads the file when the command ends. |
| `DUSTPAN_HELPER_SOCKET` | Set for a tool step only: the path of the Unix socket on which the launcher answers its helpers for OpenTofu and git. The variable holds a path. |

## Client commands

`opendustpan namespace create`, the `opendustpan collection` and
`opendustpan placement` commands, `opendustpan backup`, `opendustpan backup
check`, `opendustpan upgrade check`, `opendustpan restore`, the
`opendustpan audit-chain` commands, `opendustpan runner pools list`,
`opendustpan job plan` and `opendustpan units release-hold` call
a running server. They read the
server URL from `--server` or
`DUSTPAN_SERVER`, and the token from `DUSTPAN_ADMIN_TOKEN` or
`DUSTPAN_ADMIN_TOKEN_FILE`. `--ca-file` adds a PEM bundle of CA certificates
to the system store.
Client commands use TLS 1.3. To allow TLS 1.2, set `--allow-tls12` or
`DUSTPAN_ALLOW_TLS12=true`. See [TLS versions](tls.md).

Each client command takes only the flags in its row:

| Command | Flags |
| --- | --- |
| `opendustpan namespace create <name>` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan collection create <namespace>/<name>` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan collection list <namespace>` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan placement add <namespace>` | `--server`, `--ca-file`, `--allow-tls12`, `--tool`, `--project`, `--stack`, `--collection`, `--position` |
| `opendustpan placement list <namespace>` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan placement delete <namespace> <rule-id>` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan runner pools list --namespace <namespace>` | `--server`, `--ca-file`, `--allow-tls12`, `--namespace`, `--output` |
| `opendustpan job plan --namespace <namespace> <job-id>` | `--server`, `--ca-file`, `--allow-tls12`, `--namespace`, `--output` |
| `opendustpan units release-hold --namespace <namespace> <unit-id> --reason <text>` | `--server`, `--ca-file`, `--allow-tls12`, `--namespace`, `--reason`, `--deleted-at`, `--yes` |
| `opendustpan backup` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan backup check --backup <id>` | `--server`, `--ca-file`, `--allow-tls12`, `--backup` |
| `opendustpan restore --backup <id>` | `--server`, `--ca-file`, `--allow-tls12`, `--backup`, `--check-only`, `--force` |
| `opendustpan store check --target <blobs|backup>` | `--server`, `--ca-file`, `--allow-tls12`, `--target` |
| `opendustpan job steps validate <file>` | (none) |
| `opendustpan upgrade check` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan audit-chain status` | `--server`, `--ca-file`, `--allow-tls12` |
| `opendustpan audit-chain approve` | (none) |
| `opendustpan health` | `--listen`, `--tls-cert` |
| `opendustpan key generate` | `--out` |

`collection create` takes `<namespace>/<name>` and prints the stable collection ID.
`collection list` prints the ID and `<namespace>/<name>`, separated by a tab.
`placement add` needs `--tool`, `--project`, `--stack` and `--collection`.
Use the tool code `pulumi` or `opentofu`. For OpenTofu, set `--project '*'`.
The `--stack` pattern matches stack names or workspace names. Quote each `*`
so the shell does not expand it. `--collection` takes a name or a stable ID.
The command reads the collection list and sends only the stable ID in the rule.
An unknown name makes no rule. Run `opendustpan collection list` to see the names.
`--position` starts at 1. Omit it to append the rule. The first matching rule wins.
`placement list` prints tab-separated position, rule ID, tool code, project pattern,
stack pattern and collection ID. `placement delete` takes the namespace and rule ID.
Deleting a rule does not move stacks or workspaces that it already placed.
The [quickstart](../guides/quickstart.md) shows the create and add commands.

`opendustpan runner pools list` prints one line for each runner pool of the namespace,
with the columns name, id, purpose, concurrency and isolation separated by one tab,
sorted by name. `--output json` prints the server answer unchanged. The
[runner pools guide](../guides/runner-pools.md) shows the command.

`opendustpan job plan` prints what the stored plan of a job will change, with the
changes that need attention first and with the sensitive values masked. `--output json`
prints the summary of the jobs API with all of its changes. The
[jobs guide](../guides/jobs.md#read-what-a-job-will-change) shows the command.

`opendustpan units release-hold` needs a personal access token. Check the infrastructure
before you release the holds. The command shows the jobs and asks you to type `yes`.
`--yes` skips the question. The server records the reason in the audit log. If the jobs
change, check them again before you run the command again.

For a deleted unit, copy the exact UTC `deletedAt` value from the deleted units list.
For example, add `--deleted-at 2026-12-01T10:00:00.123Z`. The command sends the same
time with the preview and release. The preview must return that exact time.
Omit this flag for a live unit. If the server cannot
find that deletion, check the list again before you proceed.

`opendustpan key generate` calls no server and opens no database. It writes a
new key-encryption key file to the path in `--out` and refuses a file that
exists.

`opendustpan doctor` takes each flag of `serve`, and `--server` and `--ca-file`.
It reads them through the same layers, and calls a server only when you set
`--server`. The [doctor guide](../guides/doctor.md) lists the checks.

`opendustpan health` reads `--listen`, `--tls-cert` and their variables, as
`serve` does. The [observe guide](../guides/observe.md) shows the probes.
The [backup guide](../guides/backup-restore-upgrade.md) shows the flags of
the backup commands. The [audit log guide](../guides/audit-log.md) shows
the audit chain commands.

## Dev command

`opendustpan dev` runs a server for a trial or for CI, with no setup. It reads
each setting from a flag only. No variable of `serve` and no configuration
file sets a flag of `dev`, also when `serve` has a flag with the same name.
The [dev server guide](../guides/dev-server.md) shows the steps.

| Flag | Default |
| --- | --- |
| `--data-dir` | (none). The default is a directory for each user. On Linux and other Unix systems, it is `$XDG_DATA_HOME/opendustpan/dev`, or `~/.local/share/opendustpan/dev` when `XDG_DATA_HOME` is not set. On macOS, it is `~/Library/Application Support/opendustpan/dev`. On Windows, it is `%LocalAppData%\opendustpan\dev`. With `DUSTPAN_DATA_DIR` set, it is the directory `dev` in the one that the variable names. Not with `--ephemeral` |
| `--demo` | (none: no demo person). Each start sets a new password for the local user `demo`. The person gets the admin role on the namespaces `dev`, `demo-platform` and `demo-data`. It gets the viewer role on the installation |
| `--ephemeral` | (none: the data stays). A stop deletes the data, and with it the state that tracks the cloud resources of the trial. Not with `--data-dir` |
| `--listen` | `127.0.0.1:8080`. Another address adds a line to the banner and to the log. With no `--tls`, the line also says that the token and the sign-in code cross the network in plain text |
| `--tls` | (none: HTTP). The `cloud` block of OpenTofu needs it. The certificate lives 30 days |
| `--hostname` | (none). The certificate holds `localhost`, `127.0.0.1`, `::1`, the host of `--listen` when it is not a wildcard, the name of the host and each `--hostname`. Repeat the flag for each name |
| `--admin-token-file` | (none: dev makes a token and keeps it in the token file). Only its owner can read it |
| `--console-dir` | (none) |
| `--log-level` | `info` (or `debug`, `warn`, `error`) |
| `--log-format` | `json` (or `text`) |
| `--disable-pulumi-journaling` | (none: journaling on). Set `true` to make the Pulumi CLI save checkpoints |
| `--max-checkpoint-bytes` | `33554432` (32 MiB), the largest Pulumi checkpoint. `0` means the same as `33554432`. |
| `--max-secret-batch-bytes` | `33554432` (32 MiB), the largest batch of Pulumi secrets. `0` means the same as `33554432`. A batch also has at most 100,000 values, and no setting changes this. |
| `--max-state-bytes` | `33554432` (32 MiB), the largest OpenTofu state. `0` means the same as `33554432`. |
| `--max-body-bytes-in-flight` | `134217728` (128 MiB) of large request bodies of the Pulumi CLI and OpenTofu at the same time. The server can use several times this memory, because it also holds the decoded values and the answers. The budget covers OpenTofu state uploads as well, and the read of the state in the delete of an OpenTofu workspace. An upload whose OpenTofu state has a large outputs document asks for more budget as the document grows. One encrypted state with 16 MiB of outputs takes about 72 MiB of the budget. Installations with large outputs should raise this value. An upload that can never fit answers 413. One person gets at most one half of the budget, but the only running request of a person can use more. |
| `--max-plugin-spools` | `8` plugin downloads at the same time. `0` means the same as `8`. Each download holds a temporary file of up to 512 MiB until the send ends. The spools hold up to 4 GiB of disk with the default: the number of slots times 512 MiB. A download over the bound answers 503 with `Retry-After`. |
| `--max-plugin-spools-per-principal` | `2` plugin downloads at the same time for each principal. `0` means the same as `2`. A value above `--max-plugin-spools` has no more effect than that bound. A principal that holds all of its slots gets 503 with `Retry-After`, and the other principals keep the free slots. A download with a signed URL has no principal and counts against `--max-plugin-spools` only. |
| `--blob-cache-bytes` | `0`: no cache. The cache keeps only blobs that are written once: OpenTofu state versions. One blob takes at most one eighth of the cache |

`dev` reads only these two variables:

| Environment | Description |
| --- | --- |
| `DUSTPAN_DATA_DIR` | The parent of the data directory of `dev`. The data directory is `dev` in it. `--ephemeral` ignores it, and `--data-dir` wins over it. |
| `DUSTPAN_DEV_ADMIN_TOKEN` | The administrator token of `dev`, in place of a token that `dev` makes. At least 32 bytes. `dev` clears the variable from its environment after the read, and `dev.env` takes the token from the variable in the shell that loads it. |

At start, `dev` clears each variable of a secret setting of `serve` from its
environment, and never reads `DUSTPAN_ADMIN_TOKEN` or
`DUSTPAN_ADMIN_TOKEN_FILE`.

## Host command

`opendustpan host create-temp-admin` opens the database itself, as `serve`
does, and makes a temporary administrator for one named person. It reads
these settings. The [host recovery guide](../guides/host-recovery.md) shows
the steps.

| Flag | Environment | Default |
| --- | --- | --- |
| `--database` | `DUSTPAN_DATABASE` | (none: `serve` stops without it). `sqlite:<path>` or `postgres://...` for PostgreSQL 18 or later. The server checks the failover settings of the URL, for example `target_session_attrs` and `pool_max_conn_lifetime`. It sets a default for each one that the URL does not name: see [Database settings for a failover](../guides/several-instances.md#database-settings-for-a-failover). The server refuses `sslmode=prefer`, `sslmode=allow` and a URL with no `sslmode`, because these modes can fall back to plain text: set `sslmode=verify-full`, see [TLS versions](tls.md#postgresql-urls-that-can-fall-back-to-plain-text). Without `--allow-insecure-database`, it also refuses each host that does not use `sslmode=verify-full`, see [TLS versions](tls.md#postgresql-transport). With `sqlite:<path>`, the server makes the database file with mode 0600. It refuses to start when the group or others can access the database file, `<path>-wal` or `<path>-shm`. The error names the file. Run `chmod 600` on each of the three files. You can also change the mount permissions of the volume (Docker or Kubernetes), so that only the owner can access the files. `serve` with `--database-allow-wide-file-mode` starts anyway. The host command has no such flag. The server also checks each file that SQLite opens (the database file, `<path>-wal` and each rollback journal) on the open file, not only on the path. So a file that another process puts at the path after the check is refused too. |
| `--allow-insecure-database` | `DUSTPAN_ALLOW_INSECURE_DATABASE` | (none: off). Without it, `serve` and `host create-temp-admin` refuse to start unless each host of a PostgreSQL `--database` URL uses `sslmode=verify-full`. Set `true` only for a local test database or a trusted network: the server then accepts `sslmode=verify-ca`, `sslmode=require`, `sslmode=disable` and a Unix socket. It never accepts `sslmode=allow`, `sslmode=prefer` or a URL with no `sslmode`. The server writes a warning to the log at each start with it. The settings resource shows the effective mode as `database.postgres.tlsMode`. It has no effect with a SQLite database |
| `--reason` | (none) | (none) |
| `--recovery-mode` | `DUSTPAN_RECOVERY_MODE` | `bootstrap`: recovery through the bootstrap administrator or the host command. `signed-request`: recovery with a request signed with an offline operator key. `none`: no break-glass, the operator restores from a backup, and the host command refuses to run |
| (none) | `DUSTPAN_DISABLE_HOST_RECOVERY` | (none: the host command is on). Set `true` or `1` in the environment of the operator account to turn it off. `false`, `0` and an empty value keep it on. The host command refuses any other value |
| `--allow-tls12` | `DUSTPAN_ALLOW_TLS12` | (none: off, so the listener uses TLS 1.3 only). Set `true` to allow TLS 1.2 on the listener and on all outgoing connections of the server. These are PostgreSQL, the S3 blob store and backup target, outgoing HTTPS requests, the OpenID Connect and OAuth sign-in clients, LDAP and syslog. The server never retries a connection with TLS 1.2 by itself. The [TLS reference page](tls.md) lists the connections that this covers. |
| `--tls12-destinations` | `DUSTPAN_TLS12_DESTINATIONS` | (none). Each key is an exact `host:port`, for example `ldap.corp.example:636`. Each key allows TLS 1.2 for that destination. The server refuses a wildcard, a CIDR range or a key with no port, and stops at start. A key does not change the listener. The [TLS reference page](tls.md) lists the connections that this covers. |
