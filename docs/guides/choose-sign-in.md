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
| OpenID Connect | Flags, variables, the configuration file or the API | The `sub` claim | No | Yes, when the provider proves a new authentication |
| LDAP | Flags, variables or the configuration file | `entryUUID` or `objectGUID` | Yes, with `--ldap-groups`. Off by default | Only in some cases, see below |
| CAS | The API | The attribute that you name | No | Yes, when the provider proves a new authentication |
| Trusted header | The API | The `sub` claim of the signed token | No | No |
| Plain OAuth 2.0 | The API | The `sub` claim of the user-info answer | No | No |
| Local password | The API | The ID of the local user | No | Only in some cases, see below |
| Passkey of a local user | The person adds it | The person who added it | No | Yes |

- **Groups.** Only LDAP reads the groups of a person. With groups on, a person
  with no group cannot sign in. No route writes a group
  mapping yet, so add the members of a group through the API. See
  [Mappings](ldap-sign-in.md#mappings).
- **Fresh step.** Adding a break-glass account always needs a recent
  sign-in. When `freshAuthEnabled` is on, other changes such as adding a
  provider through the API also need one. For each change that needs a fresh
  step, these rules apply.
  - A person of a plain OAuth 2.0 or trusted-header provider cannot make these
    changes yet. A passkey does not help, because only a local user or a
    break-glass account can sign in with one. Keep a local user with a passkey
    for each administrator. Make these users before you add the provider: see
    [Before you add the first provider](#before-you-add-the-first-provider).
  - A password alone, local or LDAP, counts only for a person with no passkey,
    when there is no configured or enabled OpenID Connect, CAS, plain OAuth
    2.0 or trusted-header provider. A damaged provider still counts.
    The server uses the default MFA policy. It does not expose
    `mfa.requireForAll` as a setting yet.
  - A person of an LDAP provider must not add a passkey yet. The password of
    that person then gives no fresh step, the person cannot sign in with the
    passkey, and the person cannot remove it.

See [Which sign-in gives a fresh step](console-sign-in.md#which-sign-in-gives-a-fresh-step).

## Before you start

- Each method needs the public URL of the server, with HTTPS. Set it with
  `--public-url` (`DUSTPAN_PUBLIC_URL`).
- A new person has no role. An administrator gives the first role after the
  first sign-in. For the first person of an installation, see
  [Make the first administrator](first-administrator.md).
- With `autoCreate` off, the server refuses a person who has no principal yet.
  It is off by default for a plain OAuth 2.0 provider.
- Choose the provider ID with care. It is part of the subject of each person. A
  new ID makes each person a new principal with no grant.
- By default, the server connects to an LDAP directory, a CAS server or a
  trusted-header key URL on a public address only. For a private network, set
  `--ldap-allowed-ranges`, `--cas-allowed-ranges` or
  `--header-allowed-ranges`.

## More than one method

Several providers can work side by side. A person who signs in through two
providers is two principals, because the server never links persons by email
address.

### Before you add the first provider

By default, the first enabled identity provider turns off local password
sign-in, password set-up and password reset. An LDAP provider counts too.

Setting `signIn.localPassword.enabled` to `"true"` keeps password set-up and
reset available. It does not let a local user sign in with a password alone.
With an identity provider, even a correct password gets 403 with
`local-user.second-factor-required`. A local user who has no passkey cannot
sign in to add one. See [Local users](local-users.md#turn-the-password-sign-in-on-or-off).

So do these steps first:

1. Make a local user for each administrator, and let the person set a password.
   See [Make a local user](local-users.md#make-a-local-user).
2. Let each of these persons [add a passkey](passkeys.md#add-a-passkey) and sign
   in with it one time.
3. Give each of these persons the role `site-administrator`. On a new
   installation, [make the first administrator](first-administrator.md) first.
   That person then signs in with the passkey and gives the role to the others.
4. As one of these administrators, [add a break-glass account](break-glass-accounts.md#add-an-account)
   and give it its role. Sign in with the passkey before you start. Check the
   age of the sign-in before each request, including the grant. If the
   session policy window has passed, sign in again. The default window is
   15 minutes. A break-glass account signs in with a passkey and a reason
   when the identity provider does not answer.
5. Add the provider. When `freshAuthEnabled` is on, the API checks the
   sign-in again. See [the session policy](console-sign-in.md#tokens-from-a-console-session)
   for the window and the effect of a window of zero.
