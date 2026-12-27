# Console sign-in with a CAS server

This guide shows how the server checks a console sign-in through a CAS
server. The server speaks CAS protocol 3.0. It checks the identity of the
person at the CAS server. Then the sign-in continues as for each other
sign-in provider: see [Console sign-in](console-sign-in.md).

An administrator creates a CAS provider through the API. See
[Create the provider](#create-the-provider).

## What you need

- The public URL of the server, with HTTPS. Set it with `--public-url`
  (`DUSTPAN_PUBLIC_URL`).
- The base URL of the CAS server, with HTTPS, for example
  `https://cas.example.com/cas`. The server refuses a URL with `http://`,
  a query, a fragment or user information.
- A service entry at the CAS server for the service URL of the server.
- The name of an attribute that identifies a person and that never changes,
  for example an employee number. The CAS server must release this attribute
  to the server.

## Create the provider

Create the provider with `"mode": "cas"`. It needs the server URL and the
subject attribute:

```sh
curl -X POST https://dustpan.example/api/server/sign-in-providers \
  -H "Cookie: __Host-dustpan_session=$SESSION" \
  -H "Origin: https://dustpan.example" \
  -H "X-Dustpan-CSRF: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"id":"campus","mode":"cas","displayName":"Campus",
       "cas":{"serverURL":"https://cas.example.com/cas",
              "subjectAttribute":"employeeNumber"}}'
```

The rules:

- `cas.serverURL` and `cas.subjectAttribute` are required. A request with no
  subject attribute answers 400, and the server stores nothing.
- `cas.serverURL` with the host `localhost`, a loopback, link-local or cloud
  metadata address, or a number for a host name answers 400. A private address
  answers 400 too, unless `--cas-allowed-ranges` allows it. See
  [Outbound connections](#outbound-connections).
- A server with a public URL that is not `https` answers 400, because no CAS
  sign-in can start there.
- A CAS provider has no `clientID`, no `clientSecret`, no `scopes` and no
  `issuer`. A request that has one of them answers 400.
- `autoCreate` is true when absent: the first sign-in of a person makes the
  principal. Set `"autoCreate": false` when the CAS server also has accounts
  of people who must not sign in. An administrator then makes each principal
  first.
- The server records the server URL and the subject attribute of each
  provider ID. A change of one of them answers 409, because the same subject
  could then name another person. Make a new provider ID instead.
- The other rules are the same as for each stored provider. See
  [Console sign-in](console-sign-in.md).

A person starts the sign-in at `/api/server/sign-in/<provider ID>`.

## The service URL

The server makes the service URL from its public URL and the provider ID:

```text
<public URL>/api/server/sign-in/<provider ID>/callback?state=<state>
```

The state is a random value of each sign-in. It binds the ticket to the
browser that started the sign-in. Register a service pattern that allows
this URL with any value of `state`. For example, in a service registry of
the CAS server, use a pattern such as
`^https://dustpan\.example/api/server/sign-in/campus/callback\?state=.*$`.

The server never reads the service URL from a request. It builds the URL
again when it checks the ticket. A ticket that the CAS server issued for
another service URL fails the check.

## The sign-in flow

1. The server sends the browser to `<CAS URL>/login?service=<service URL>`.
2. The person signs in at the CAS server. The CAS server sends the browser
   back to the service URL with a `ticket` parameter.
3. The server checks the ticket. It sends one request to
   `<CAS URL>/p3/serviceValidate` with the service URL and the ticket.
4. The CAS server answers with the user and the attributes of the person.

The server never sends `pgtUrl`. It asks for no proxy-granting ticket.

## The ticket

The server accepts a ticket only when all of these are true:

- It starts with `ST-`.
- It has at most 256 characters.
- It holds only the letters `A-Z` and `a-z`, the digits `0-9`, and `-`,
  `.` and `_`.

The server refuses a proxy ticket (`PT-`). It also refuses an answer that
holds a proxy-granting ticket or a list of proxies.

The server uses each ticket one time. It records the ticket before it sends
the ticket to the CAS server. A second use of the same ticket fails, also
when the CAS server would accept it again. The record of a used ticket
stays for 1 hour. The server keeps the records of each provider apart, so
the same ticket of two CAS servers counts as two tickets.

## The subject, the names and the groups

| Value | Source |
| --- | --- |
| Subject | The attribute that you name. The attribute is required. |
| User name | The CAS user |
| Name | None |
| Email | None |
| Groups | None (groups off) |

The subject of a person is `<provider ID>:<value of the attribute>`, for
example `campus:0001`. It identifies the principal. Name an attribute that
does not change for the person and that the CAS server never gives to
another person. After a change of the value, the person gets a new
principal with no grant.

The CAS user is never the subject. A CAS server can rename a person, and it
can give the user name of one person to another person. The second person
would then sign in as the first one. An answer with no value for the subject
attribute fails the sign-in, also when it holds a CAS user.

An attribute name has 1 to 64 characters: a letter, then letters, digits,
`_`, `.` and `-`. The subject attribute must hold one value. Two values
fail the sign-in.

The provider has no setting for the name, the email address and the groups
of a person. A CAS sign-in changes no group membership.

## A fresh sign-in

For a fresh authentication, the server sends `renew=true` to the login
endpoint and to the validation endpoint. The CAS server then accepts only a
ticket of a new login.

The time of the authentication comes from the attribute
`authenticationDate` when the answer holds it. A fresh sign-in with no such
attribute uses the time of the check. A sign-in that is not fresh, with no
such attribute, has no known time of the authentication.

A fresh sign-in fails when:

- The `authenticationDate` is more than 1 minute before the start of the
  sign-in.
- The attribute `isFromNewLogin` is present and is not `true`.

Each sign-in fails when the `authenticationDate` is more than 1 minute in
the future.

## Limits of the answer

| Limit | Value |
| --- | --- |
| Size of the answer | 64 KiB |
| Depth of the XML elements | 64 |
| Time of the check | 30 seconds |
| Redirects | none |

The server refuses an answer with a document type declaration (DTD), an
entity, or a processing instruction other than the XML declaration. It also
refuses an answer with a tag or text other than whitespace outside its root
element, an end tag with no start tag, and a user or an attribute value
that holds an element. The answer must be UTF-8.

## Outbound connections

The request to the CAS server goes through the egress rules of the server.
By default, a connection reaches public addresses only. The server checks an
address in `cas.serverURL` when you save the provider, and it checks the
resolved address when each connection opens.

For a CAS server on a private network, set the ranges of that network with
`--cas-allowed-ranges` (`DUSTPAN_CAS_ALLOWED_RANGES`), for example
`10.20.0.0/16`, and start the server again. The setting applies to each CAS
provider and to no other sign-in provider. A range opens private-network
addresses only: RFC 1918 and unique local addresses. An IPv4 range has at
least 8 bits, and an IPv6 range has at least 32 bits. The server always
refuses loopback, link-local, cloud metadata, unspecified and multicast
addresses, also inside a range.

The answer for a CAS provider shows the effective ranges in
`cas.allowedRanges`. An empty list means public addresses only. A request
cannot set this field:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl https://dustpan.example/api/server/sign-in-providers/campus \
  -H @-
```

A range outside the private-network addresses opens nothing, although the list
shows it.

When you remove a range that a provider needs, each sign-in through the provider
fails. With an IP address in `cas.serverURL`, the start answers 502. With a host
name, the browser goes to the CAS server first, and the callback then answers
400. The log names the refused address.

The server checks the certificate of the CAS server against the system roots
and the host name of the URL. It requires TLS 1.3 by default. For a CAS server
with TLS 1.2 only, set `--tls12-destinations` to its host and port, for example
`cas.example.com:443`. The server follows no redirect of the CAS server.

## Errors

| What happened | Reason in the audit log |
| --- | --- |
| A ticket outside the rules above | `sign-in input is not valid` |
| A second use of a ticket | `sign-in value was used before` |
| The CAS server refuses the ticket | `identity provider answered an error` |
| The answer fails a check | `identity provider answer failed a check` |
| The CAS server does not answer in time, or answers `INTERNAL_ERROR` | `identity provider is not available` |

For each row of the table, the browser gets the same answer: 400 with
`sign-in failed: start the sign-in again`. No session starts. The audit log
holds one entry with the reason from the table.

A callback address with a query that does not parse, for example with `%ZZ` in
the ticket, gets 400 with the code `request.invalid-query`. The server refuses
it before the sign-in starts, so the audit log holds no entry for it.

A disabled person gets 403 with the reason. With `"autoCreate": false`, a person
with no principal gets 403 too. A disabled provider answers 404, and a provider
that cannot start answers 502.
