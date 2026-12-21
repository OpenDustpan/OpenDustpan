---
version: 4
---

## Context

`pkg/setting` already has the static layer (`Static`, `StaticValue`, sources `flag`, `env`, `file`). `applyEdit` (`pkg/setting/change.go`) refuses a database edit of a key that the static layer sets, with `ErrLocked` and the source. `--ip-allowlists` (`internal/cli/settings.go`, `cmd/opendustpan/main.go`) is the model of a boolean lock.

`requireFreshStep` (`internal/api/server/settings.go`) returns no error when `h.signIn` is nil. `h.signIn` is nil on `opendustpan serve` with no OIDC or LDAP provider and no `--public-url` that the sign-in accepts (HTTPS, or HTTP on localhost or a loopback address) (`newSignIn`, `pkg/dustpan/signin.go`), and on an SDK embedder with no sign-in. `opendustpan dev` always has a console sign-in.

## Decisions

1. **The static key is a lock.** It follows `--ip-allowlists`: a boolean serve setting with no default value. With a value, `Static.Lookup("freshAuthEnabled")` gives it, and the database value has no effect.
2. **No step for the static layer.** A start with the key reads no request, so no step applies (ADR 385 decision 1, ADR 212 decision 3). The entry of the start (`writeStartEntry` in `cmd/opendustpan`) holds the value and the source of each static setting, and the entry of a reload of the configuration file holds the old and the new value. `SyncStatic` writes no entry.
3. **A server with no console sign-in refuses on to off.** `requireFreshStep` takes the edits. When `h.signIn` is nil and an edit turns `freshAuthEnabled` from on to off, it returns the fresh-step error. The message names `--fresh-auth-enabled` and `DUSTPAN_FRESH_AUTH_ENABLED`. The refusal writes an audit entry, as each refusal of the settings handler does. Other edits keep the current rule for a handler with no sign-in wiring.
4. **Defense in depth.** The setting service checks the same rule in the transaction of the change. The type `setting.FreshStep` replaces the boolean `Fresh` of `PatchRequest` and `ChangeInput`. It says "missing", "not asked" or "passed", so a caller with no sign-in wiring cannot claim a step that nobody gave. "Not asked" is enough for each weaker change except the change that turns `freshAuthEnabled` off. The conformance suite of the store sends the edit to the service rule directly.

   The same rule covers a delete of the database value that a lock to on hides. The delete changes no effective value, but the next start without the lock would turn the setting off.

5. **The e2e harness gets the static key.** Three files of `e2e/` change, and no other file of `e2e/`:
   - `e2e/binary.go`: `backendConfig` gets the field `freshAuthEnabled string`, in the form of `auditChain`. `serveArgs` appends `--fresh-auth-enabled=<value>` when the field is not empty. The three keyed literals of `backendConfig` set `freshAuthEnabled: ""`: the literal in `binary.go` that `cfg := backendConfig{` starts, the literal of `binaryBackendConfig` in `binary.go`, and the literal of `plainBackendConfig` in `e2e/upgrade.go`.
   - `e2e/upgrade.go`: the restart helper `func (e *Env) SetFreshAuthEnabled(setting string)`, next to `SetAuditChain`. It sets the value that the next `StartServer` uses. It also gets the literal fill above.
   - `e2e/settings_test.go`: the new test `TestFreshAuthStaticSettingNoSignIn`, with the steps of task 3.2. The env of the test has no sign-in and no `--public-url`.

## Risks

- An embedder that turned the setting on through the API and has no sign-in wiring cannot turn it off through the API. The path is the static key, and the message names it.
