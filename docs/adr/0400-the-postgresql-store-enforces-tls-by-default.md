# 400. The PostgreSQL store enforces TLS by default

Status: accepted · 2026-12-05. Records the decision of the project owner of 5 December 2026, as the lead relayed

Changes:

- Extends ADR 399 decision 1: a connection to the PostgreSQL store needs verified TLS by default, not only TLS 1.3 when it uses TLS.

## Context

The server opens PostgreSQL with the database URL that the operator gives. With `sslmode=prefer` or `sslmode=allow`, the driver uses TLS only when the database offers it. Otherwise it connects in plain text with no error. A URL with no `sslmode` gets `prefer`, the default of pgx and libpq. An attacker on the path can thus remove TLS and leave no trace. ADR 399 decision 5 says "No silent fallback" for the TLS version, but it does not cover the choice of TLS itself. Before this decision, no ADR or RFC named `sslmode`.

The project manager put the question to the owner on 5 December 2026. The options were:

- A. The start refuses the modes that fall back in silence, and a weaker mode needs an explicit choice.
- B. The start refuses each mode below `verify-full`, with no escape.
- C. No change.

The lead relayed the owner's answer on 5 December 2026: "1(a) we can allow non-SSL mode with a config entry, by default it enforces SSL."

The OpenSpec change `postgres-tls-by-default` (issue #4672) specifies the feature.

## Decision

1. **TLS to PostgreSQL by default (owner, 2026-12-05).** By default, the server starts only when each connection to its PostgreSQL store uses TLS. One static configuration entry allows a mode with no TLS or with no verification: a flag, a variable or a key of the configuration file. With that entry, the server logs a WARN line at each start. The start audit entry holds the entry, and the settings API shows the effective mode.
2. **The default minimum is `verify-full`.** `require` accepts any certificate. `verify-ca` accepts a certificate of any host that the CA signed. Only `verify-full` checks the chain and the host name.
3. **The entry allows the weaker modes, but never a fallback.** The entry allows `verify-ca`, `require`, `disable` and a Unix socket. `allow` and `prefer` stay refused, also with the entry. With them, the operator cannot know at start if the connection uses TLS, so the choice is not explicit.
4. **The server refuses a URL with no `sslmode`.** The driver reads it as `prefer`. The server does not add `verify-full` itself: a value that the server adds in silence is a hidden rule. The error names the one fix.
5. **A Unix socket needs the entry.** A Unix socket never has TLS. The mode shows as `unix-socket`, so a reviewer sees why the connection has no TLS.
6. **The same answer in each command.** `serve`, `host create-temp-admin` and `doctor` use one check and give the same text. `doctor` opens no connection.

Decision 1 is the owner's decision. Decisions 2 to 6 are the calls of the design of the change, which follow the owner's words.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- The PostgreSQL manual (libpq, "Protection Provided in Different Modes") says that `allow` and `prefer` give no protection against an eavesdropper or a man in the middle. It also says that only `verify-full` checks the host name.
- Amazon RDS documents `sslmode=verify-full` as the mode that checks the host name of the database.
- ADR 387 (owner) uses the same pattern for plain HTTP. It has an explicit opt-in and a WARN at start. The server picks no mode by itself.

## Consequences

- The static setting `--allow-insecure-database` (`DUSTPAN_ALLOW_INSECURE_DATABASE`, file key `database.allowInsecureTransport`) is the entry of decision 1. It has `mayReduceSecurity: true`.
- The read-only setting `database.postgres.tlsMode` shows the effective mode of the store.
- The Helm chart gets the value `database.allowInsecureTransport`. Its schema refuses the variable in `server.extraEnv`.
- Test URLs keep `sslmode=disable` and pass the entry. No tag shipped, so no upgrade path is necessary.
