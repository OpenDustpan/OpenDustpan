# Choose a sign-in method

This guide helps an administrator choose how the persons of a team sign in to
the console. Each method ends in the same console session. A person then makes
an access token from that session for the Pulumi CLI or OpenTofu.

## Which method fits

Use the first row that is true for your team.

| Your team | Method | Guide |
| --- | --- | --- |
| Has an identity provider that speaks OpenID Connect | OpenID Connect | [Console sign-in](console-sign-in.md) |
| Has OpenLDAP or Active Directory, and no OpenID Connect | LDAP | [Sign-in with an LDAP directory](ldap-sign-in.md) |
| Has a CAS server, for example at a university | CAS | [Console sign-in with a CAS server](cas-sign-in.md) |
| Has a proxy that signs persons in and sends a signed token, for example Google Cloud IAP or an AWS Application Load Balancer | Trusted header | [Sign-in with a trusted header](trusted-header-sign-in.md) |
| Has a provider with OAuth 2.0 only, whose user-info answer has a `sub` claim | Plain OAuth 2.0 | [Plain OAuth 2.0 providers](console-sign-in.md#plain-oauth-20-providers) |
| Has none of these | Local users with a password, a passkey or both | [Local users with a password](local-users.md), [Passkeys](passkeys.md) |

SAML is not available yet. The server refuses a provider with the mode `saml`.
If your identity provider speaks SAML and OpenID Connect, use OpenID Connect.

GitHub does not work as a plain OAuth 2.0 provider, because its user API sends
no `sub` claim.

## What differs

| Method | You set it with | Identifies a person by | Reads groups | Gives a fresh step |
| --- | --- | --- | --- | --- |
| OpenID Connect | Flags or the API | The `sub` claim | No | Yes |
| LDAP | Flags, variables or the configuration file | `entryUUID` or `objectGUID` | Yes | No |
| CAS | The API | The attribute that you name | No | Yes |
| Trusted header | The API | The `sub` claim of the signed token | No | No |
| Plain OAuth 2.0 | The API | The `sub` claim of the user-info answer | No | No |
| Local password | The API | The ID of the local user | No | Only in some cases, see below |
| Passkey of a local user | The person adds it | The person who added it | No | Yes |

- **Groups.** Only LDAP reads the groups of a person. No route writes a group
  mapping yet, so add the members of a group through the API. See
  [Mappings](ldap-sign-in.md#mappings).
- **Fresh step.** Some changes, for example a grant of a role, need a recent
  proof of the person. A person of an LDAP, plain OAuth 2.0 or trusted-header
  provider cannot make these changes yet: only a local user or a break-glass
  account can sign in with a passkey. If your team uses one of these methods,
  keep a local user with a passkey for each administrator. A local password
  alone counts only for a person with no passkey, on an installation with no
  identity provider, while `mfa.requireForAll` is off. See
  [Which sign-in gives a fresh step](console-sign-in.md#which-sign-in-gives-a-fresh-step).

## Before you start

- Each method needs the public URL of the server, with HTTPS. Set it with
  `--public-url` (`DUSTPAN_PUBLIC_URL`).
- A new person has no role. An administrator gives the first role after the
  first sign-in. For the first person of an installation, see
  [Make the first administrator](first-administrator.md).
- Choose the provider ID with care. It is part of the subject of each person. A
  new ID makes each person a new principal with no grant.
- By default, the server connects to an LDAP directory or a CAS server on a
  public address only. For a private network, set `--ldap-allowed-ranges` or
  `--cas-allowed-ranges`.

## More than one method

Several providers can work side by side. A person who signs in through two
providers is two principals, because the server never links persons by email
address.

The first enabled identity provider turns the password sign-in off. Local users
can then sign in with a passkey only. Before you add the provider, let each
local user who must keep access [add a passkey](passkeys.md#add-a-passkey).

Keep [break-glass accounts](break-glass-accounts.md) for the time when the
identity provider does not answer. Such an account signs in with a passkey and a
reason, and does not use a provider.
