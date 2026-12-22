---
version: 1
---

Issue: #5227 (second part).

## Why

**Persona: operator.** `serve` and `doctor` refuse a bool variable with a value that is not a bool, because they call `Resolve`. The other commands registered their bool flags through `EnvBool`, which read such a value as `false` and went on. Examples: `DUSTPAN_ALLOW_TLS12=maybe` for `backup`, `restore`, `namespace create`, `collection list` and the other API clients, and for `host create-temp-admin`. Each case fails toward the safe side, but a typo stays hidden, and the operator does not get the setting that they asked for.

`host create-temp-admin` refuses a bad `DUSTPAN_DISABLE_HOST_RECOVERY`, but its error held the value. A wrong value can be a secret in the wrong variable.

## What Changes

- `Setting.Bool` returns an error that wraps `cli.ErrBadBool` and names the variable when the variable holds a value that is not a bool. `EnvBool` is removed, so no command can read a bool variable without the check. `errcheck` makes each caller handle the error.
- Each command that registers a bool flag stops with that error before it parses its flags. `host create-temp-admin` reads `DUSTPAN_DISABLE_HOST_RECOVERY` after its flags and stops before it opens a store.
- `Resolve` and `Setting.Bool` use one parser and one error text.
- The error of `EnvBoolStrict` (`DUSTPAN_DISABLE_HOST_RECOVERY`) names the variable and not the value.
- The configuration reference says that every command refuses such a value.

The issue names `restore --check-only` and `--force`. These flags have no variable, so nothing changes for them.

Out of scope: the accepted spellings do not change. `DUSTPAN_DISABLE_HOST_RECOVERY` keeps its own narrower set (`true`, `1`, `false`, `0`).

Upgrade path: an installation or a script that sets a bool variable to a value that is not a bool now stops with an error that names the variable. The value never worked as the operator meant: it was read as `false`.

## ADR check

No ADR decides the parse of a bool variable for the client commands. The change applies the rule of the spec `start-input-checks` to every command. It follows the rule of CLAUDE.md: no silent fallback.

## Open questions

none
