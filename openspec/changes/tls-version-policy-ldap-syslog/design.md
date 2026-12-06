## Context

The LDAP method builds one `tls.Config` in `secure` for ldaps and for StartTLS. The endpoint of the provider holds the `host:port` of the directory. The syslog sink gets a `tls.Config` from the server, or builds a default one.

## Decisions

- The policy is a field of the method configuration, not a global. A test that does not set it gets the zero policy, which gives TLS 1.3.
- The key is the endpoint address in lowercase. The URL check does not change the case of the host, and the key form is lowercase.
- The method wraps the handshake error with `tlspolicy.WrapHandshake(err, address, "--tls12-destinations")` before `fail` logs it. The returned error keeps `session.ErrMethodUnavailable` and its step text.
- The server syslog configuration takes the policy as a parameter. The sink package does not import the NEW package `pkg/tlspolicy`. It only changes its default to TLS 1.3.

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
| `ldapauth.Config.TLS` | NEW field, type `tlspolicy.Policy`. |
| syslog sink default | `MinVersion: tls.VersionTLS13` when the configuration has no TLS configuration. A given configuration below TLS 1.2 is raised to TLS 1.2. |
| `syslogTLSConfig(u *url.URL, p tlspolicy.Policy)` in `cmd/opendustpan/auditsinks.go` | CHANGED: NEW parameter `p`. `MinVersion` is `p.MinVersionFor(u.Host)`. |
| Log line | `ldap directory error` with `step` and an `error` that names `host:port` and `--tls12-destinations`. |
| Guide | NEW `docs/guides/allow-tls12-one-directory-server.md`. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| LDAP ldaps | `MinVersion` from the policy for the directory address. | `TestLDAPSRefusesTLS12ByDefault`: a TLS 1.2-only ldaps server, zero policy, `Verify` returns `session.ErrMethodUnavailable`, and the log line names the address and the setting. |
| LDAP StartTLS | The same guard on the StartTLS path. | `TestStartTLSRefusesTLS12ByDefault`: the same with StartTLS. |
| LDAP key | The key is exact and lowercase. | `TestLDAPTLSKeyIsExact`: a key for port 389 does not allow port 636. A provider URL in upper case matches a lowercase key. |
| syslog sink | The default is TLS 1.3. The floor is TLS 1.2. | `TestSyslogTLSDefault`: no TLS configuration and a TLS 1.2-only collector, the send fails. A configuration with TLS 1.0 still gets TLS 1.2. |
| server syslog | `MinVersion` from the policy for the sink `host:port`. | `TestSyslogTLSConfigUsesPolicy`: zero policy gives TLS 1.3. A key gives TLS 1.2 for that `host:port` only. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| LDAP handshake | The directory speaks only TLS 1.2 and no key matches. | The operator adds the key and restarts. | The sign-in answers 503. No session is made. The log line names the key. |
| syslog send | The collector speaks only TLS 1.2. | The sink retries as today, with the same version. | The audit entries stay in the queue of the sink, as for each send failure. |
| any | The peer speaks only TLS 1.1. | None. | As above. No setting helps. |
