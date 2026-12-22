Each guard task names its removal test. The removal test sends the hostile input straight to that layer and fails when the guard is removed.

## 0. Confirm

- [ ] 0.1 Read each fact of "What main already does" on the current main. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 Add the terms "verified address" and "relay" to `GLOSSARY.md`, each with its _Avoid_ line. Check: `make docs-lint` passes.
- [ ] 0.3 Write the ADR for the exception to ADR 145 decision 15: a notice of a changed address goes to the old address. Check: the project lead accepts it, and `make docs-lint` passes.

## 1. SMTP settings and sender (#2945)

- [ ] 1.0 Add the English message file and `Message` to `internal/locale`. Check: NEW `TestMessage`: an unknown key, a missing and an extra argument, an argument with braces that stays text, and a file with `plural` that fails at the load. The results match FormatJS for the same messages.
- [ ] 1.1 Declare the SMTP settings as static, with the flags, the variables and the `*_FILE` variable of the password in `internal/cli/settings.go`. Check: NEW `TestSMTPSettings` covers each key, the 409 of a `PATCH`, and a password that no answer, log or error holds. The configuration reference is regenerated.
- [ ] 1.2 Add `internal/smtpsend` with `New` and its table of refused values. Check: NEW `TestNewRefusesABadRelay`, with one row for each rule. Removal: each row fails when its rule is removed.
- [ ] 1.3 Add the connection with the three TLS modes. Check: NEW `TestTLSBeforeCredentials` against a test relay: no STARTTLS, an expired, a self-signed and a wrong-name certificate, `none` to a public address. The relay records that it saw no `AUTH` and no `MAIL`. Removal: the test fails without the STARTTLS check, without the certificate check and without the address check.
- [ ] 1.4 Add the message with its two parts. Check: NEW `TestMessageRefusesInjection` and NEW `TestMessageShowsHostileTextAsText`. Removal: the first test fails without the check in `newHeader`.
- [ ] 1.5 Add the classes of the answers and the limits. Check: NEW `TestSendClasses`, NEW `TestSendIsBounded` with a silent relay and an endless line, and NEW `TestSendErrorHoldsNoRelayText`.
- [ ] 1.6 Run the sender suite of `notifytest` for the sender. Check: `go test ./internal/smtpsend/...` passes.
- [ ] 1.7 Refuse a plain relay at the start and at each send while the setting is off, and show the state on the settings route. Check: NEW `TestPlainRelayNeedsTheSetting` at both points: a loopback address, another host with the setting off and on, a setting that cannot be read, and a setting that changes while the server runs. Removal: it fails without either check. The error text holds the relay, the setting and the command. A sign-in to a plain relay works with the setting on, through the own `smtp.Auth`, and NEW `TestAuthRefusesAPlainConnection` sends to that layer directly.

## 2. Verified address

- [ ] 2.1 Add the columns to the baseline of each dialect, the port methods and their conformance tests. Check: the principal suite passes on SQLite and PostgreSQL, with the hostile addresses straight to the adapter.
- [ ] 2.2 Read `email_verified` in the OpenID Connect client, and set `Assertion.EmailVerified` there and in the LDAP method. Check: NEW `TestEmailVerifiedClaim`: missing, `false`, `"true"`, `1` and `null` give false. Removal: it fails when the claim is not read as a strict boolean.
- [ ] 2.3 Store, replace and remove the address in the transaction of the sign-in and of the unlink. Check: NEW `TestSignInStoresTheVerifiedAddress` for each scenario of the spec. Each write has an audit entry that names the provider and not the address.
- [ ] 2.4 Add the route `GET /api/dustpan/v1/me/contact`. Check: a route test for the value, for `null`, for a call with no sign-in (401) and for each other method (405). The API description is regenerated.
- [ ] 2.5 Add `Contacts.FormatOf` with its conformance test. Check: a person with a time zone, with none, and with a zone that the server does not know (UTC).
- [ ] 2.6 Add `principal_email_changes` and `RecordEmailChange`. Check: the principal suite on both stores: a write with a change and no notice, a stale expected address, a new address after an unlink, and a rollback that leaves no row, entry, notice or delivery.
- [ ] 2.7 Send `principal.email-changed` to the old address. Check: NEW `TestOldAddressGetsTheNotice`: a replace, a remove, an unlink before a new address, two quick changes, a first address, the same address from another provider, a disabled person (skipped) and no relay. The email does not hold the new address, and the new address gets none. NEW `TestOldAddressGetsNothingElse`. Removal: each fails without its guard.
- [ ] 2.8 Add the read rule, the catalog entry and the exclusion from subscriptions for `principal.email-changed`. Check: NEW `TestOnlyThePersonReadsTheChange`: the person with no grant, an administrator with every grant, and a subscription that matches `*`. Removal: it fails without the rule and without the exclusion.

## 3. Delivery to a person

- [ ] 3.1 Add `SkipReason`, `PersonDelivery` and the column `skip_reason`. Replace the unique key with the two partial indexes, let `Enqueue` take a skipped delivery, and add the reason to `Attempt`. A subscription whose creator changes between two rounds still gets one delivery. Check: the delivery suite refuses a delivery with no contact and no reason, and stores two skips for two persons of one notification, on both stores.
- [ ] 3.2 Implement `notify.Contacts` on the principal store. Check: `notifytest.RunContacts` passes, with a disabled and a deleted person.
- [ ] 3.3 Route `Recipients` in `internal/notifydispatch`. Check: NEW `TestRouteToPersons`: one address, no address, no sender, a group, and two instances. Each skip is one row with its reason, and no audit entry.
- [ ] 3.4 Add `Freshness` and its token adapter, and let `BeforeAttempt` accept a `token.expiry-warning` for a contact only. Check: NEW `TestOutdatedWarningIsNotSent`: a revoked, disabled, expired and rotated token, and a changed owner. Removal: it fails without `StillTrue`. The existing test that a subscription gets no warning still passes.

- [ ] 3.5 Add the read rule of the own warning. Check: NEW `TestOwnerReadsTheOwnWarning`: a Developer with no grant reads it, and an administrator with every grant does not. Removal: it fails without the rule.
- [ ] 3.6 Send to persons without a sink, and wait for business hours. Check: NEW `TestPersonDeliveryWaits`: a warning on Saturday goes on Monday at 09:00 UTC, a critical one goes at once, a retry that falls at night waits, and a warning that waits into the next level is `outdated`. A failed send suspends no subscription.
- [ ] 3.7 Add the route `GET /api/dustpan/v1/me/notification-deliveries`. Check: a route test with two persons, pages, and a call with no sign-in (401). The API description is regenerated.

## 4. Definition of done

- [ ] 4.1 Wire the sender, the contacts and the freshness check in `pkg/dustpan`. Check: a server test with a test relay sends one email, and a server with no relay stores the skip.
- [ ] 4.2 Add an e2e step in `e2e/tokenexpiry_test.go` on SQLite and PostgreSQL, with a test SMTP server over TLS and a sign-in with a verified address. A token with 10 days left gives one email with the level soon. After the clock moves to 2 days, one email with the level imminent follows. A rotated token gives none. A sign-in with another verified address then gives one email to the old address and none to the new one. The clock of the server under test starts at a business hour. This step replaces task 4.2 of the change `token-life-cycle-expiry-email-warning-email-queue`, which #5643 archives with that task open. Check: the step passes on both stores.
- [ ] 4.3 Write `docs/guides/email.md` (NEW), with the clear text password of a plain relay and the failed restart after the setting is turned off, and change `docs/guides/access-tokens.md`, which says that this release sends no warning email. Check: `make docs-lint` passes, and a test runs each command of the page.
- [ ] 4.4 Run the usability check. Check: an Operator sets up the relay from the guide alone, and a Developer finds why no email came. The transcript is in the pull request body.
- [ ] 4.5 Get an independent security review of the final head. Check: the pull request body names the reviewed commit and the result.
- [ ] 4.6 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI.
