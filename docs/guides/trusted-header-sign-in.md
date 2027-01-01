# Sign-in with a trusted header

A trusted header lets a proxy in front of the server sign in a person. The
proxy authenticates the person. Then it puts a signed token (a JWT) that names
the person into a request header. The server reads that header only from a
proxy that you name, and it checks the signature of the token.

The server accepts only a signed token. It has no mode that reads a name from
a header with no signature.

An administrator creates a header provider through the API. See
[Create the provider](#create-the-provider).

## The two layers

The server accepts a header only when both layers pass. Each layer stops a
forged header alone.

1. **The peer.** The TCP peer of the connection must be in the proxy list of
   the provider. The server reads the peer from the connection, never from
   `X-Forwarded-For` or `Forwarded`.
2. **The signature.** The header holds a JWT that a key of the issuer signed.
   See [The checks of the token](#the-checks-of-the-token).

## Create the provider

Create the provider with `"mode": "header"`. This example is for Google Cloud
IAP:

```sh
curl -X POST https://dustpan.example/api/server/sign-in-providers \
  -H "Cookie: __Host-dustpan_session=$SESSION" \
  -H "Origin: https://dustpan.example" \
  -H "X-Dustpan-CSRF: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"id":"iap","mode":"header","displayName":"Google Cloud IAP",
       "header":{"preset":"google-iap",
                 "audience":"/projects/123456789/global/backendServices/987654321",
                 "trustedProxies":["35.191.0.0/16","130.211.0.0/22"]}}'
```

The fields of `header`:

| Field | Meaning |
| --- | --- |
| `preset` | `google-iap`, `aws-alb` or `custom`. The default is `custom`. |
| `name` | The name of the header. A preset other than `custom` gives it. |
| `issuer` | The issuer of the token. The preset `google-iap` gives it. |
| `audience` | The audience of the token. Required, except for `aws-alb`, which has none. |
| `keyURL` | The `https` URL of the keys. Each preset other than `custom` gives it. For `aws-alb` outside the standard partition of AWS, you set it. In that partition, another URL answers 400. |
| `signerArn` | The ARN of the Application Load Balancer. Only for `aws-alb`, and required there. |
| `clientID` | The client ID of the authenticate rule. Only for `aws-alb`, and optional. |
| `trustedProxies` | 1 to 64 IP addresses or CIDR ranges. Required. |

The rules:

- The answer shows each effective value, also the values that the preset
  gives. It also shows `algorithms`, the signature algorithms that the server
  accepts. No request can set them.
- The name of the header must start with `X-`, or be
  `Cf-Access-Jwt-Assertion`. So it is never `Authorization` or `Cookie`. It also
  cannot be a header that the server or a proxy reads for another purpose, for
  example `X-Forwarded-For`. The server checks the name when you save the
  provider and at each read.
- A header provider has no `clientID`, no `clientSecret`, no `scopes` and no
  `issuer` outside `header`. A request that has one of them answers 400.
- `autoCreate` is true when absent: the first sign-in of a person makes the
  principal. Set `"autoCreate": false` when an administrator must make each
  principal first.
- The server records the issuer, the key URL and the signer ARN of each
  provider ID. A change of one of them answers 409, because another issuer
  could then sign in as each person. Make a new provider ID instead. A load
  balancer that you make again has a new ARN, so it needs a new provider ID.
- The other rules are the same as for each stored provider. See
  [Console sign-in](console-sign-in.md).

A person starts the sign-in at `/api/server/sign-in/<provider ID>`, through
the proxy. The server checks the token and opens the console session. It does
not send the browser to an identity provider, because the proxy did that.

### The proxy list of the provider

Each header provider has its own list of proxy addresses and CIDR ranges.
This list is not `--trusted-proxies`. `--trusted-proxies` only tells the
server how to read the client address. A load balancer that forwards the
client address is not always the proxy that authenticates a person.

> **Warning:** Put only the proxy that authenticates persons in the list. A
> peer in the list can send again a token that it saw. Do not use a wide range
> such as a whole network of a cluster. The server refuses a range of `/0` and
> a range with host bits, such as `10.0.0.5/24`.

The list cannot be empty. To turn the provider off, set `"enabled": false`.

The proxy list is a sensitive setting. Each change writes an audit entry with
the old and the new list, and one WARN line in the log of the server.

### Removal of the headers

The server removes the header of each enabled header provider from a request,
unless the connection comes from an address in the proxy list. It does this in
front of each route, so no part of the server reads a header that a client
forged. When two providers read the same header, a proxy of one of them is
enough to keep it.

The removal reads the providers again after 10 seconds, so a new proxy can need
10 seconds before a sign-in through it works. A sign-in refuses a removed proxy
or a disabled provider at once.

When the server cannot read the providers, it uses the last list that it read
and writes a WARN line. A server that has never read them does not know which
headers to remove. It answers 503 with the code
`sign-in.providers-unavailable` to each request except the probes under
`/health/`, and writes an ERROR line and an audit entry. It reads them again
after 1 second, so it recovers without a restart. The 503 also stops `/metrics`.

### A damaged provider

A restore or a change of the database outside the API can leave a provider that
the server cannot read or that its rules refuse. Only that provider is off: it
signs nobody in, and the other providers and all tokens work. The server then
removes its header and the header of each preset from every request, except from
a proxy of a sound provider that reads the same header. It also does this for a
damaged provider with `"enabled": false`. It writes an ERROR line and one audit
entry with the reason.

A provider is damaged when its stored settings do not pass the checks of the
server. The API then gives the reason in `damage`. These two providers are not
damaged, and the server counts them as sound:

- a provider with a client secret that the server cannot decrypt
- a provider that is down or that the server cannot reach

A damaged provider is not a way to sign in, and the password sign-in stays off
while an enabled damaged provider is there. So the server refuses the disable and
the `DELETE` of the last sound provider while an enabled damaged one stays. It
answers 409 with `local-user.no-sign-in-path`, for each value of the setting
`signIn.localPassword.enabled`. First repair or disable the damaged provider, or
add another sound provider. The server never refuses the disable of the damaged
provider for this reason. Only a temporary administrator can disable the last
sound provider in this state. The request must change nothing else, and the
setting must not be `false`.

While the setting is `false`, the server also refuses each other change that
takes away the last sound provider, and the restore of a backup that has only
damaged providers. When the setting is not `false`, the server restores such a
backup.

A damaged provider does not turn the password sign-in on. It still counts as an
identity provider of the installation, so damage alone never makes a password
enough. When the damaged provider is the only one, an administrator has three
ways in:

1. A break-glass account signs in with its passkey.
2. A local user with the role `site-administrator` signs in with a passkey.
3. An operator on the server host makes a temporary administrator. The recovery
   mode `none` and `DUSTPAN_DISABLE_HOST_RECOVERY` turn this way off. With
   SQLite, stop the server first and start it again after the command:

   ```sh
   opendustpan host create-temp-admin --database "$DUSTPAN_DATABASE" \
     --reason "The only sign-in provider is damaged" recovery-alice
   ```

   The command prints a token. See [Host recovery](host-recovery.md). An access
   token never gives a fresh sign-in. So when the setting `freshAuthEnabled` is
   on, the change of the provider answers 403 with `mfa.fresh-step-required`.
   Then do these steps:

   1. Start the server with `--fresh-auth-enabled=false`.
   2. Repair the provider with the token.
   3. Start the server without this option.

   With this option, the server writes the WARN line `fresh authentication:
   locked off` at each start. The audit entry of the start names the setting,
   its value and its source.

Each of them can repair the provider. The ERROR line and the audit entry name
the command of the third way. Only the audit entry names the provider.

No change repairs a damaged `mode`. Make a sound provider with another ID, then
disable the damaged one. While `signIn.localPassword.enabled` is `false`, the
server refuses to disable the damaged provider when no sound provider is there.
It answers 409 with `local-user.no-sign-in-path`.

The API gives the reason in `damage`, also when `enabled` is true. It names the
settings that it cannot read in `unreadable`, for example
`["header.trustedProxies"]`. Set each wrong setting again with a `PATCH`. If
you do not need the provider, set `"enabled": false`. A `DELETE` works only when
no person has a sign-in identity of the provider.

A removed header writes a denied audit entry. Its reason starts with
`sign-in.untrusted-proxy` and names the provider and the address of the
connection. The server writes the first entry of each client and minute, and
counts the others in the next entry.

## The checks of the token

The server checks these items:

- The signature, with the keys of the issuer. The server reads the keys
  from the key URL through the egress rules. It follows no redirect of the
  key URL.
- The algorithm. The presets accept ES256 only. A custom issuer accepts
  ES256, ES384, EdDSA, and RS256, RS384, RS512, PS256, PS384 and PS512.
  The server refuses `none` and each HMAC algorithm.
- The issuer (`iss`) and the audience (`aud`).
- The time. `exp` must be in the future and `iat` must not be in the
  future, with 60 seconds of clock skew. The server refuses a token whose
  `exp` is more than 24 hours from now.
- A header that names or holds a key (`jku`, `jwk`, `x5u`, `x5c`). The
  server refuses it. The key always comes from the key URL.

### Reads of the key URL

The server reads the key URL through the egress rules. The key URL of a
trusted header reaches a public address only, unless `--header-allowed-ranges`
(`DUSTPAN_HEADER_ALLOWED_RANGES`) allows its private-network range. The
answer of a header provider shows the effective ranges in
`header.allowedRanges`. A range opens private-network addresses only. The
server always refuses loopback, link-local, cloud metadata, unspecified and
multicast addresses, also inside a range.

The server keeps the key set of a JWKS URL for at most 15 minutes. It reads
a JWKS URL at most once in 30 seconds, also for a token with an unknown key
ID. When the key set expires and its read fails, each sign-in of the
provider fails for 30 seconds, until the next read. The server does not use
an expired key set.

A key ID of the AWS ALB always names the same key, so the server keeps a key
of the load balancer and does not read it again. It reads at most 3 new key
IDs in 30 seconds. A token with a key ID that is not a key of the load
balancer uses one of these reads, but it does not stop the sign-in with a
key that the server holds.

### The subject

The subject is the `sub` claim. The email is the `email` claim. The
server uses the subject byte for byte: it never changes the case or the
form of a character. It refuses a subject, an email or a group with a
character that is not graphic, for example a bidirectional override, a
zero-width character or a line separator.

### Google Cloud IAP

| Setting | Value |
| --- | --- |
| Header | `X-Goog-Iap-Jwt-Assertion` |
| Key URL | `https://www.gstatic.com/iap/verify/public_key-jwk` |
| Issuer | `https://cloud.google.com/iap` |
| Audience | You set it: `/projects/<project number>/global/backendServices/<service ID>` |

### AWS Application Load Balancer

| Setting | Value |
| --- | --- |
| Header | `X-Amzn-Oidc-Data` |
| Key URL | `https://public-keys.auth.elb.<region>.amazonaws.com/<key ID>` |
| Issuer | You set it: the issuer of the identity provider of the load balancer |
| Signer | You set it: the ARN of the load balancer |

The load balancer sends no audience. The `signer` field of the token must
equal the ARN that you set. The key ID must match `^[A-Za-z0-9-]{1,128}$`
before the server puts it into the key URL.

The load balancer puts `iss` and `exp` in the JWT header. The server
requires both there, and checks `exp` with the same rules as above. When the
payload also holds `iss`, `exp`, `iat` or `nbf`, the server checks them too.

You can also set the client ID of the authenticate rule of the load
balancer. Then the `client` field of the token must equal it. Set it when
one load balancer has more than one rule with the same identity provider.

### A custom issuer

You set the header, the JWKS URL, the issuer and the audience. The JWKS URL
must be an `https` URL. The egress rules apply to it.

## The names and the groups

The subject of a person is `<provider ID>:<sub claim>`, for example
`iap:accounts.google.com:1234`. It identifies the principal.

The provider has no setting for the groups of a person. A sign-in with a
trusted header changes no group membership.

## Fresh authentication

A proxy does not prove the time of the authentication. A start of the sign-in
with `fresh=1` answers 400 with the code `sign-in.fresh-unsupported`.

A sign-in through the proxy gives no fresh step, except for the steps
that do not read the record of the access cookie yet. For each other step, the
person gets 403 with `mfa.fresh-step-required`. A passkey does not help this
person, because only a local user or a break-glass account can sign in with
one. Make the change as a local user with a passkey (see
[Passkeys](passkeys.md)). See "Which sign-in gives a fresh step" in
[Console sign-in](console-sign-in.md#which-sign-in-gives-a-fresh-step).

## Errors

A request that did not come from an address in the proxy list gets 401 with the
code `sign-in.untrusted-proxy`. Each other refusal gets 400 with `sign-in
failed: start the sign-in again`. No session starts.

The audit log holds one entry for each refusal. It names the reason and `peer`,
the address of the connection. This address never comes from
`X-Forwarded-For`.

| Reason in the audit entry | Cause |
| --- | --- |
| `sign-in.untrusted-proxy` | The connection does not come from an address in the proxy list. |
| `request carries no sign-in assertion` | The request has no header with a token. |
| `sign-in input is not valid` | The header comes twice, is too long, or has a character outside printable ASCII. |
| `identity provider answer failed a check` | The JWT failed a check of its signature, algorithm, issuer, audience or time. |
| `identity provider is not available` | The server could not read the keys of the issuer. |
| `sign-in provider is off` | An administrator disabled the provider during the sign-in. |

A create or a change answers 400 for a key URL with the host `localhost`, or
with a loopback, link-local or cloud metadata address. A private-network
address answers 400 unless `--header-allowed-ranges` allows its range. A
key URL whose name resolves to an address outside the allowed ranges fails at
the sign-in.
