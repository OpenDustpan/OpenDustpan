## Context

Two unexported functions build the HTTP client of the CLI commands that call a server. `newBackupHTTPClient` in `internal/cli/client/backup.go` serves 8 commands. `inventoryHTTPClient` in `internal/cli/collection.go` serves the collection, placement and runner pool commands. With no `--ca-file`, each returns a plain client, and Go then allows TLS 1.2.

## Decisions

- Each command binds `--allow-tls12` from the shared setting table of the core change, next to `--ca-file`.
- Each client function builds its transport in all cases. It sets `tls.Config.MinVersion` from the policy for the server `host:port`, with the default port 443 for `https` URLs.
- The transport wraps a handshake error with the wrap function and the setting name `--allow-tls12`.
- The readiness probe sets TLS 1.3 directly, with no flag.

## Contract

The shared contract comes from the change `tls-version-policy-core`. This change uses it and does not change it:

| Item | Value |
| --- | --- |
| `tlspolicy.Policy` | The type in the NEW package `pkg/tlspolicy`, with unexported fields. Its zero value gives TLS 1.3 for every destination. |
| `tlspolicy.New(allowAll bool, destinations []string) (Policy, error)` | Refuses a wildcard, a CIDR range and a key with no port. |
| `(Policy) MinVersionFor(hostport string) uint16` | `tls.VersionTLS13`, or `tls.VersionTLS12` when `allowAll` is set or `hostport` is a key of the list. |
| `(Policy) Listener() uint16` | `tls.VersionTLS12` only when `allowAll` is set. |
| `tlspolicy.ErrVersionRefused` | The sentinel of a handshake that fails on the version. |
| `tlspolicy.ErrBadKey` | The sentinel of a key that is not valid. |
| `tlspolicy.WrapHandshake(err error, dest, setting string) error` | Wraps a version failure with `ErrVersionRefused`, the destination and the setting. Returns other errors as they are. |

Changes in this part:

| Item | Value |
| --- | --- |
| `--allow-tls12` on each client command | NEW flag, variable `DUSTPAN_ALLOW_TLS12`, default `false`. |
| `newBackupHTTPClient(caFile, rerun string, allowTLS12 bool, stderr io.Writer)` | CHANGED: NEW parameter `allowTLS12`. |
| `inventoryHTTPClient(caFile, rerun string, allowTLS12 bool)` | CHANGED: NEW parameter `allowTLS12`. |
| Handshake error | Wraps the version sentinel of the core change. The text names the server `host:port` and `--allow-tls12`. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| flag parse | `--allow-tls12` takes only a boolean. | `TestAllowTLS12Flag`: `--allow-tls12=yes` gives a usage error that names the flag. |
| backup client | `tls.Config.MinVersion` from the policy, with and without `--ca-file`. | `TestBackupClientTLSPolicy`: a test server with the maximum version TLS 1.2. No flag, with and without a CA file: the call fails with the version sentinel, and the error names the `host:port` and the flag. With the flag: it passes. |
| inventory client | The same guard as the backup client. | `TestInventoryClientTLSPolicy`: the same rows. |
| readiness probe | `tls.Config.MinVersion` TLS 1.3. | `TestHealthProbeTLS13`: a local server with the maximum version TLS 1.2. The probe fails. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| parse | The flag value is not a boolean. | The operator fixes the flag. | The command stops with a usage error. No request goes out. |
| call | The server speaks only TLS 1.2. | The operator adds `--allow-tls12`. | The command stops. No request reached the server. |
