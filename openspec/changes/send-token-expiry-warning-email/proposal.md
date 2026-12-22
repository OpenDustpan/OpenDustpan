---
version: 1
---

Roadmap: `docs/roadmap.md:171`. Issues: #4153 (the email), #2945 (the sender).

## Why

**Persona: developer.** A Developer uses a personal access token with the Pulumi CLI and OpenTofu. When the token ends, the next run stops with a 401. The Developer wants an email before that day.

The server already finds the token and stores a notification `token.expiry-warning` for its owner. Nothing sends it. This change sends it.

The user path:

1. **Configuration.** An Operator sets the SMTP relay and the sender address of the installation, and restarts the server.
2. **API.** A Site administrator reads the effective SMTP settings in `GET /api/dustpan/v1/settings`. The password shows only as set or not set.
3. **Console.** The Developer signs in through an identity provider that states a verified email address.
4. **Email.** The Developer gets one email in the last 14 days of a token, and one in its last 3 days. The first waits for business hours. The second goes at once.
5. **API.** The Developer rotates the token, and gets no more email for the old one.
6. **Docs page.** Each step is in `docs/guides/email.md` (NEW) and `docs/guides/access-tokens.md`.

Errors that a person can meet, and the one command that helps:

| Error | What the person sees | The command that helps |
| --- | --- | --- |
| `smtp.from` is missing while `smtp.host` is set | The server does not start. The error names the key. | `opendustpan serve --smtp-from <address>` |
| The installation has no SMTP relay | The own delivery has the state `skipped` and the reason `no-sender`. | `GET /api/dustpan/v1/me/notification-deliveries` |
| The Developer has no verified address | The own delivery has the state `skipped` and the reason `no-contact`. | `GET /api/dustpan/v1/me/contact` |
| The relay offers no TLS | The delivery fails with the class `refused`. The log names the relay and the setting. | `GET /api/dustpan/v1/settings` |
| `smtp.tls` is `none`, the relay is not a loopback address, and plain connections are not allowed | The server does not start. The error names `egress.allowPlainConnections`. | `opendustpan serve --allow-plain-connections` |

## What Changes

- **Settings.** Add the SMTP settings of the installation (the names are under "Considered and answered"). All of them are static: a flag, an environment variable or the configuration file. The password comes only from an environment variable or a `*_FILE` file.
- **Sender.** Add an SMTP sender for the sink kind `email`, with `net/smtp` of the standard library. It uses TLS with a full certificate check. It refuses a plain connection, except to a loopback address or when `egress.allowPlainConnections` is on. It reads that setting for each connection.
- **Verified address.** Store the email address of a person when the sign-in states that it is verified. A later sign-in with another verified address replaces it. A sign-in with no verified address changes nothing.
- **Notice of a change.** The old address gets one email when the address changes, so that a person sees when someone else moves the later warnings away. The change writes an audit entry.
- **Own address.** Add `GET /api/dustpan/v1/me/contact`, so that a person sees the address that the server uses. No route writes it.
- **Contacts.** Implement `notify.Contacts.ContactsOf` on the stored address. A person who is disabled or deleted has no contact.
- **Routing.** The dispatcher makes one delivery for each contact of each person that a notification names in `Recipients`. It records a skipped delivery with a reason when no contact or no sender exists.
- **Server messages.** `internal/locale` gets its first message file and a formatter for plain arguments.
- **Own warnings.** The owner of a token can read its warning with no grant. Nobody else can.
- **Business hours.** The warning at 14 days waits for the business hours of the default calendar.
- **Check before each send.** The dispatcher reads the token again. A token that ended, or that a rotation replaced, gets no email.
- **e2e and docs.** An e2e step sends both emails to a test SMTP server over TLS, on SQLite and PostgreSQL.

Out of scope:

- Tokens of service principals. RFC 21 has a proposal for their recipients, and no ADR accepts it.
- The email code of the first enrollment (ADR 301), the reset link (ADR 285) and the email of `first-step-up-key-in`. They can use the sender of this change.
- An address that a person types in. The address comes from the identity provider or the directory only.
- Groups and administrators as recipients. The dispatcher records them as skipped, and does not drop them without a record.
- Languages other than English, and a preference to turn the email off.
- Business calendars that a person can set. Main has the port and no adapter, so the default calendar is the only one.
- The two warning times as settings (ADR 69 decision 5).

## What main already does

Each fact is from main at 2c28da7 or later. The change specifies only the difference.

- `internal/tokenwarnsvc` stores one notification for the current level of a token, with the owner as its recipient. The dedupe key is the token, the level and the expiry.
- `internal/notifydispatch/route.go` `routeNotifications` routes to subscriptions only. It does not read `Recipients`.
- `internal/notifydispatch/dispatcher.go` `access.ContactsOf` returns no contact.
- `pkg/notify/route.go` `BeforeAttempt` refuses each delivery of `token.expiry-warning`, "until verified contacts exist".
- `pkg/notify/ports.go` has the ports `Sender` and `Contacts`. `Delivery.Validate` refuses a delivery with no subscription and no contact, so a skip with the reason `no-contact` has no form today.
- `pkg/session/method.go` has `Assertion.Email` and `Assertion.EmailVerified`. No sign-in method sets `EmailVerified` to true. Proof: `rg -n 'EmailVerified: true' --type go -g '!*_test.go'` prints nothing. The OpenID Connect client does not read the claim. Proof: `rg -n 'email_verified' --type go` prints nothing.
- No table stores an email address of a person. Proof: `rg -n -i 'email' internal/store/sqlite/migrations` prints only `email_claim` of a sign-in provider.
- `pkg/setting` refuses a setting that names the host of a static credential and also has a database layer (`StaticCredentialHost`). The LDAP settings follow this rule.
- `pkg/egress/plainconn` has `PlainAllowed`. Its text names SMTP, and no SMTP code exists.

## ADR check

The chains come from `docs/adr/INDEX.md`.

**ADR 53: Access token life cycle** (not owner-tagged). Changed by: ADR 69, 70, 212, 237, 354, 373 and 404. ADR 69 and 212 extend decision 11.

- Quote (11): "an email to the owner of the token. This needs SMTP settings."
- Effect: this change is that email. Conflict: none.

**ADR 69: Token lifetime and session defaults** (not owner-tagged).

- Quote (5): "The warnings of ADR 53 decision 11 start 14 days and again 3 days before the expiry. Both are settings." Changed by: ADR 297 changes decision 4.
- Effect: main has the two times as constants. This change does not add the settings. Conflict: none, the gap is not new.

**ADR 145: One event model and sinks** (not owner-tagged). Changed by: ADR 146, 149, 197, 203, 204, 210, 234, 241, 248, 262, 315, 334 and 424. Of the decisions below, ADR 149 changes 15, and ADR 334 changes 13.

- Quote (13): "`email`: one address, through the SMTP relay of the installation."
- Quote (15): "before each attempt the delivery operation calls `notify.BeforeAttempt`. It calls `Reader.CanRead` for the principal and, for a delivery to a contact, `Contacts.ContactsOf`."
- Quote (16): "and for each personal contact of each recipient."
- Quote (25): "A personal notice of the severity `info` or `warning` waits for the business hours of the calendar of the person (ADR 140 decision 4). A `critical` notice goes at once."
- Quote (28): "A delivery writes no entry. The delivery history is its record."
- Quote (16): "A second enqueue of the same scope, notification, subscription and contact makes no second delivery." Effect: this rule and its key stay for a subscription. For a person, a contact belongs to one recipient, so the key of a delivery to a person also has the principal. Two persons with one shared address get one delivery each.
- Effect: the routing and the check before each attempt follow these decisions. The 14-day warning has the severity `warning` and waits. The 3-day warning is `critical` and goes at once. A skip is a row of the delivery history, not an audit entry, and the person reads it with the new route.
- Exception to 15: the notice `principal.email-changed` goes to an address that is no longer a contact of the person, so `ContactsOf` cannot allow it. A comparison with the stored change takes the place of `ContactsOf` for this type only. `CanRead` still runs. The project lead decided on 2026-12-22 that the old address gets this notice, and the decision is not owner-tagged. Task 0.3 records the exception in an ADR before the code. Conflict: resolved by that decision.

**ADR 140: Business calendars** (not owner-tagged). Changed by: ADR 149 (decisions 1 and 18) and ADR 210.

- Quote (2): "Each installation has the calendar `cal-default`: UTC, Monday to Friday, 09:00 to 17:00, with no holidays."
- Quote (4): "`Store.Resolve` takes a chain of scopes and answers the calendar of the first scope with an assignment, or the default."
- Effect: main has no store for calendars, so no assignment can exist, and the answer is always the default. This change uses `calendar.Default()`. Conflict: none.

**ADR 212: SMTP settings and one settings API** (decision 2 is not owner-tagged). Changed by: ADR 301 extends decision 2.

- Quote (2): "The relay, the sender and the credentials of SMTP are installation settings with the precedence of ADR 63 decision 1. The password is a sensitive setting (ADR 63 decision 6). It comes only from an environment variable or from a file that a `*_FILE` key names (ADR 63 decision 4). It never comes from a flag or from the database."
- Effect: the settings are static. The relay cannot be in the database, because the password is static and a stored host could send it to another server. `ldap.url` is static for the same reason.
- Not decided there: "The names of the SMTP settings, and whether email needs TLS." ADR 292 answers the second part. The project lead accepted the names.

**ADR 234: Where the server localizes its text** (decisions 6 and 11 are owner-tagged).

- Quote (8): "A high-stakes notice that is not `native-reviewed` goes in English as a whole, with `lang="en"`. High-stakes notices are approval requests, security notices, secret and token expiry, and failed jobs."
- Quote (9): "An email has a plain-text part and an HTML part. Both carry the same text. The HTML root has `lang` and `dir`. The email has a `Content-Language` header."
- Quote (6): "A date and a time have one fixed form in every language, for example `2026-10-18 15:33 UTC`, in the time zone of the person, with Western digits". Quote (6): "With no time zone, it uses UTC."
- Quote (11): "A package in `internal/` holds the server message files and their formatter."
- Quote (12): "The delivery operation of `pkg/notify` reads the language and the format fields of the recipient through a new method of `notify.Contacts`."
- Effect: the email is in English, with both parts, `lang`, `dir` and `Content-Language`. Main has number formats and plural categories in `internal/locale`, and no server messages. This change adds the message file for English and a formatter for plain arguments there. A message with `plural`, `select` or a format fails at the load, so a later change adds them. The time is in the time zone of the preferences of the person, read through a new method of `notify.Contacts`. Conflict: none.

**ADR 292: Plain LDAP and SMTP connections** (owner-tagged).

- Quote (1): "Refused by default (owner). The server refuses an LDAP connection and an SMTP connection that has no TLS, except to a loopback address. (owner)"
- Quote (2): "An installation can allow plain connections with one setting."
- Quote (5): "A refusal names the address, the setting to change and the one command or call that changes it."
- Effect: the sender applies these decisions at the start and for each connection. The settings API and the settings page show the state (decision 3). Conflict: none.

**ADR 301: Fresh step for OAuth and trusted-header sign-in** (decision 15 is owner-tagged).

- Quote (15): "The address comes from the identity provider or the directory, never from the session. A session alone cannot change it. A change needs a fresh step with an existing factor, or an administrator with the checks of an MFA reset."
- Effect: only the assertion of a sign-in writes the address. No route changes it. The decision is about the address that gets an enrollment code, and it stays as it is. This change sends no code. It stores whether a fresh step confirmed the last change, so that the enrollment code can refuse the address. Conflict: none.

**ADR 362: Stable IDs for stored references** (applies to the new column).

- Effect: the address is a value of the principal row, and the delivery names the principal by its ID. Conflict: none.

## Open questions

none

Considered and answered:

- Can a notice use a new verified address at once? Yes (project lead, 2026-12-22). ADR 301 decision 15 is about the address that gets an enrollment code, and it stays as it is. The change writes an audit entry, and the server sends one notice to the old address. The row records that no fresh step confirmed the change, so the later enrollment code work can refuse the address.
- Can a relay be plain? Only as ADR 292 says: to a loopback address, or while `egress.allowPlainConnections` is on, with or without a user name and a password (project lead, 2026-12-22). In each other case the start and each send refuse.
- What are the names of the settings? The project lead accepted these on 2026-12-22. They follow `ldap.*`:

  | Key | Flag and environment variable | Default |
  | --- | --- | --- |
  | `smtp.host` | `--smtp-host`, `DUSTPAN_SMTP_HOST` | none: no email |
  | `smtp.port` | `--smtp-port`, `DUSTPAN_SMTP_PORT` | `587` with `starttls`, `465` with `implicit` |
  | `smtp.from` | `--smtp-from`, `DUSTPAN_SMTP_FROM` | none: required with `smtp.host` |
  | `smtp.username` | `--smtp-username`, `DUSTPAN_SMTP_USERNAME` | none: no sign-in to the relay |
  | `smtp.password` | `DUSTPAN_SMTP_PASSWORD`, `DUSTPAN_SMTP_PASSWORD_FILE`, no flag | none |
  | `smtp.tls` | `--smtp-tls`, `DUSTPAN_SMTP_TLS`: `starttls`, `implicit` or `none` | `starttls` |
  | `smtp.caFile` | `--smtp-ca-file`, `DUSTPAN_SMTP_CA_FILE` | none: the certificate authorities of the system |

- Where does an address come from, and who marked it as verified? From a sign-in only. The OpenID Connect provider marks it with `email_verified`, or the directory of LDAP holds it. The row names the provider. An address that no sign-in method verified is not stored, so it gets no email (project lead, 2026-12-22).

- Does email need TLS? ADR 292 answers it.
- Can the relay be in the database? No: see ADR 212 above.
- Which language? ADR 234 decision 8 answers it.
- Is a time limit for the relay a setting? No. The dispatcher ends each send after `sinks.SendTimeout`, and its lease depends on that value.
- Who gets the email? ADR 53 decision 11: the owner of the token.
- Is an address of a directory verified? ADR 301 decision 15 names the directory as a source, so an LDAP address counts. The claim of an OpenID Connect provider counts only with `email_verified` equal to `true`. A name from a trusted header, OAuth 2.0 user information and CAS does not count, because it carries no such statement.
