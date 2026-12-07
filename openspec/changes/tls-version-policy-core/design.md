## Context

`pkg/dustpan/dustpan.go` builds the TLS configuration of the listener in `tlsConfig` with the field `tls.Config.MinVersion` set to `tls.VersionTLS12`. The serve settings are declared in `internal/cli/settings.go`. `ServeFlags` in `internal/cli/serve.go` lists the names of the serve settings in reference order. `ServeSettings`, `SettingDeclarations`, the reload of the configuration file, `doctor` and the configuration reference all read that list. A setting that is not in the list is not served: `TestFileKeysAreServed` fails, the settings resource does not show it, and `docs/reference/configuration.md` does not list it. `SettingDeclarations` in `internal/cli/settings_api.go` declares each serve setting with a file key as static, so a `PATCH` answers 409 with `settings.static-only`. The start checks of the serve flags are in `cmd/opendustpan/serve_flag_checks.go`.

## Decisions

- The package is `pkg/tlspolicy`. It imports only the standard library. It holds no state but its own fields.
- `Policy` has unexported fields. Its zero value gives TLS 1.3 everywhere. A caller that forgets the policy gets the safe value.
- `New` normalizes a key to lowercase `host:port` with `net.SplitHostPort` and `net.JoinHostPort`. It refuses an empty host, a port that is not 1 to 65535, a `*` in the host, a `/` in the key and a duplicate key. It refuses an IP literal with a zone.
- The NEW method `MinVersionFor` normalizes its argument the same way. An argument that does not parse gets TLS 1.3.
- No value of the policy is lower than TLS 1.2 (ADR 399 decision 4).
- The listener uses `tls.Config.GetConfigForClient` to see the versions that the client offers. When the highest is lower than the minimum, it logs one warn line and returns the same configuration. The handshake then fails in `crypto/tls`.
- The server settings are a `boolSetting` and a `stringSetting` with a comma-separated list, as `allow-plain-http` and `trusted-proxies` are. They have file keys and no database value.

## Contract

The shared contract. The other parts use it and do not change it:

| Item | Value |
| --- | --- |
| `tlspolicy.Policy` | NEW type in the NEW package `pkg/tlspolicy`, with unexported fields. Its zero value gives TLS 1.3 for every destination. |
| `tlspolicy.New(allowAll bool, destinations []string) (Policy, error)` | Refuses a wildcard, a CIDR range and a key with no port. The error wraps `tlspolicy.ErrBadKey` and names the rule. |
| `(Policy) MinVersionFor(hostport string) uint16` | `tls.VersionTLS13`, or `tls.VersionTLS12` when `allowAll` is set or `hostport` is a key of the list. |
| `(Policy) Listener() uint16` | `tls.VersionTLS12` only when `allowAll` is set. |
| `tlspolicy.ErrVersionRefused` | The sentinel of a handshake that fails on the version. |
| `tlspolicy.ErrBadKey` | The sentinel of a key that is not valid. |
| `tlspolicy.WrapHandshake(err error, dest, setting string) error` | Wraps a version failure with `ErrVersionRefused`, the destination and the setting. Returns other errors as they are. |

Changes in this part outside the package:

| Item | Value |
| --- | --- |
| `dustpan.WithTLSPolicy(p tlspolicy.Policy) Option` | NEW option. With no option, the listener uses the zero policy. |
| Setting `allow-tls12` | NEW. `DUSTPAN_ALLOW_TLS12`, file key `tls.allowTLS12`, default `false`, static. |
| Setting `tls12-destinations` | NEW. `DUSTPAN_TLS12_DESTINATIONS`, file key `tls.tls12Destinations`, default empty, static. |
| `cli.ServeFlags()` in `internal/cli/serve.go` | Names `"allow-tls12"` and `"tls12-destinations"`, in this order, directly after `"tls-key"`. No other edit in the file. |
| `docs/reference/configuration.md` | Generated. Regenerate it with `go test ./internal/cli/ -run TestConfigurationReference -update`. Never edit it by hand. |
| Start error | `invalid --tls12-destinations: <rule> (DUSTPAN_TLS12_DESTINATIONS)`. |
| Log line | `TLS handshake refused: the client offers no TLS 1.3`, with the fields `listener`, `client`, `client_max_version` and `setting` (`--allow-tls12`). |

The text of a version failure from `WrapHandshake`: `TLS handshake with <host:port>: TLS 1.2 is not allowed for this destination: set <setting> <host:port> or --allow-tls12`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| policy constructor | Allowlist of the key form. | `TestNew`: `*.corp.example:636`, `10.0.0.0/8`, `ldap.corp.example`, `:636`, `host:0`, `host:65536`, `HOST:636` (normalized), `fe80::1%eth0` with a port, an empty key, a duplicate key. |
| policy lookup | Exact match of the normalized key. A key that does not parse gets TLS 1.3. | `TestMinVersionFor`: the zero policy, a key with another port, a key in another case. Also a key with a trailing dot and a value that does not parse. |
| start check | `tlspolicy.New` runs before the listener opens. | `TestCheckTLSPolicyFlags`: each bad key stops the start, the error names the flag and the variable, and the error has no value of another setting. |
| settings API | The two keys are static. | The test of `internal/cli/settings_api_guard_test.go` lists no TLS key. A row of `internal/cli/settings_api_test.go` writes `tls.allowTLS12` and gets 409 with `settings.static-only`. |
| listener | `tls.Config.MinVersion` from `Listener()`. | `TestListenerTLSVersion`: a client with the maximum version TLS 1.2 fails with the zero policy and with a destination key for the server host. It passes with `allowAll`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| start | A key is not valid. | The person fixes the setting. | The server stops before it listens. |
| handshake | A client offers only TLS 1.2. | The client is updated, or the person sets `--allow-tls12` and starts the server again. | The connection closes. The log has one line. `net/http` already logs each failed handshake, so the line adds no new log volume class. |
| API write | A person writes a TLS key through the settings API. | none | The API answers 409 with `settings.static-only`. The value does not change. |
