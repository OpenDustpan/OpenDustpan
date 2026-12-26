---
version: 6
---

Issue: #3257.

Open questions: none.

## Why

**Persona: site administrator of an installation with no console sign-in, and a developer who runs `opendustpan dev`.**

The change `fresh-auth-enabled-setting` declares `freshAuthEnabled` as a database setting only. No flag, environment variable or configuration file key sets it. Two results follow:

1. A server with console sign-in wiring and no console (as `opendustpan dev`) cannot turn the setting from on to off. The change needs a fresh step, and the server has no console to give one. The operator has no other path.
2. A server with no console sign-in has no step to ask for. This is `opendustpan serve` with no OIDC or LDAP provider and no `--public-url` that the sign-in accepts (HTTPS, or HTTP on localhost or a loopback address) (`newSignIn` in `pkg/dustpan/signin.go` returns no sign-in), and also a handler that an embedder of the public SDK builds without sign-in. There, an access token that holds the settings grant can turn the setting from on to off with no step. That is a weaker change with no step, reachable from the binary (the known gap). This change has high priority.

ADR 385 decision 1 says that a flag, an environment variable or the configuration file can set the setting, and that this needs no step. This change adds that static key. With the key, an operator can turn the setting off with no console, and a server with no console sign-in can then refuse the change from on to off through the API.

The user path this change must make work:

1. **CLI.** Start the server with `--fresh-auth-enabled=false` (or `DUSTPAN_FRESH_AUTH_ENABLED=false`, or the file key `freshAuthEnabled: false`).
2. **API.** Read `GET /api/dustpan/v1/settings` and see `freshAuthEnabled` with the value `false`, `locked: true` and `source` `flag`, `env` or `file`.
3. **API.** Send `PATCH /api/dustpan/v1/settings` with `freshAuthEnabled: true`, and get the locked error that names the flag.
4. **API.** On `opendustpan serve` with no console sign-in and the setting on in the database, send `PATCH` with `freshAuthEnabled: false`, and get 403 `mfa.fresh-step-required` with a message that names `--fresh-auth-enabled`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A `PATCH` of the key while the static layer sets it. | 409 locked, with the source and the flag, variable or file key. | Restart without `--fresh-auth-enabled`. |
| On to off on a server with no console sign-in. | 403 `mfa.fresh-step-required`. The setting stays on. The message names the static key. | Restart with `--fresh-auth-enabled=false`. |
| A value that is not `true` or `false`. | The server does not start, and the error names the flag. | `opendustpan serve --help` |

## What Changes

- NEW static key of the setting `freshAuthEnabled`: flag `--fresh-auth-enabled`, environment variable `DUSTPAN_FRESH_AUTH_ENABLED`, file key `freshAuthEnabled`. Boolean. No value means no lock. The precedence is flag, then environment variable, then file, as for each serve setting.
- The static value is a lock (ADR 219 decision 1): `true` locks the setting on, `false` locks it off. The settings API shows `locked: true` and the source. A `PATCH` of the key gets the locked error.
- The audit entry of each start holds the value and the source of the key, and the audit entry of a reload of the configuration file holds the old and the new value, as for each static setting.
- A delete of the database value under a lock to on needs the fresh step too. Without this rule, a token could remove the hidden value, and the next start without the lock would turn the setting off with no step.
- CHANGED: a server with no console sign-in (`opendustpan serve` with no provider and no `--public-url` that the sign-in accepts (HTTPS, or HTTP on localhost or a loopback address), or an SDK embedder) refuses a change of `freshAuthEnabled` from on to off with 403 `mfa.fresh-step-required`, writes the refusal to the audit log, and names the static key in the message. Other weaker changes keep the rule of `fresh-auth-enabled-setting` for a server with no console sign-in.
- `docs/reference/configuration.md` gets one row for the key. The guide of the setting gets the recovery path.

Out of scope: a federation-level or namespace-level value (RFC 132), and the reporting of ADR 219 decision 4 (the setting is not in its list of security switches, and its default is already off).

Depends on:

- fresh-auth-enabled-setting

## ADR check

- ADR 385 decision 1: a flag, an environment variable or the configuration file can set the setting, and that needs no step. This change adds that layer. No conflict.
- ADR 385 decision 4: on to off needs a fresh step while the setting is on. A server with no console sign-in can give no step, so it refuses. The static key is the path to off. No conflict; it closes a gap.
- ADR 385 decision 8: the strictest setting applies across levels. This change has the installation level only. No conflict.
- ADR 212 decision 3: a static setting needs no step. Decision 7: one settings API shows the effective value and its source. No conflict.
- ADR 219 decisions 1 to 3: the static layer locks a switch on or off, also a security switch, and the lock is visible. This change follows them. Decision 4 lists the security switches that a lock off must report. `freshAuthEnabled` is not in that list. The change adds no report.
- ADR 250: the refusal fails closed and writes an audit entry. Each layer has its own test (tasks 1.2 to 1.4).
- ADR 74: no phone-home. ADR 66: no internal references in code or user docs.
