## Context

The server stores a notification for a token that expires soon. The dispatcher routes notifications to subscriptions only, no email sender exists, and the server knows no verified address. This change adds the missing parts and joins them.

## Decisions

1. **One value for the relay.** The package `internal/smtpsend` (NEW) has a type `Relay` with unexported fields. Only `NewRelay` makes one. It checks the host, the port, the sender address, the TLS mode and the certificate file. A server with a wrong setting stops at start, and a sender with a wrong relay cannot exist.
2. **Static settings only.** The password is static, so the host, the port, the TLS mode, the certificate file and the user name are static too. A stored value could send the password to another server. The declarations of `smtp.host` and `smtp.port` set `StaticCredentialHost`.
3. **TLS modes.** `starttls` connects in plain text and changes to TLS before any sign-in. If the relay does not offer STARTTLS, the send stops with `egress.ErrRefused`: it never continues in plain text. `implicit` uses TLS from the first byte. `none` sends in plain text, and works only for a loopback address or with `egress.allowPlainConnections` on. The start refuses `none` when the host is not a loopback address and the setting is off. Each send checks again, because the setting can change while the server runs. Both refusals name the relay, the setting and `opendustpan serve --allow-plain-connections`. At the start, only `localhost` and a literal loopback address count as loopback. `smtp.PlainAuth` of the standard library refuses a password without TLS, so the sender has its own `smtp.Auth`: it sends the password over TLS, or over a plain connection that passed this check. With the setting on, a user name and a password go over the network in clear text, and the guide says so. The sender checks the resolved IP address of the open connection, not the name. It reads the setting for each connection, and a failed read counts as off.
4. **The certificate check has no off switch.** `smtp.caFile` adds a certificate authority. TLS 1.2 follows the installation policy (`--allow-tls12`, `--tls12-destinations`), like the LDAP client.
5. **No free text in a header.** The sender builds the message from a struct. `From` and `To` come from `net/mail` addresses, the subject is a fixed text for each level, and `Message-ID` holds the delivery ID and the host of the public URL. The token name is in the body only. A header value with CR, LF or NUL is refused, and is not cleaned.
6. **Two parts, English.** The body has a `text/plain` and a `text/html` part with the same text, quoted-printable. The text is a message of the new English message file of `internal/locale`. `html/template` writes the HTML, whose root has `lang="en"` and `dir="ltr"`. The header `Content-Language` is `en`. The email names the token, its ID, the expiry time in the time zone of the person (UTC when the person set none, with the name of the zone) and the page of the tokens in the console. It holds no secret, no prefix of one, and no link that acts without a sign-in.
7. **The answer of the relay decides the class.** A 4xx answer and a network fault are `notify.ErrTemporary`. A 5xx answer is `notify.ErrPermanent`. A refused plain connection and a refused address are `egress.ErrRefused`. The log and the delivery hold the class, and the log also names the relay host and the setting that refused, for example `smtp.tls`. The text of the relay stays out of both, because it can repeat the address.
8. **The address belongs to the sign-in.** The sign-in service writes the address in the transaction of the sign-in, with the ID of the provider that stated it. A later sign-in with another verified address replaces it at once. A sign-in with no verified address changes nothing. An unlink that ends the source of the address removes it. No route writes it.
9. **One stored record for each change.** A change is a replace or a remove of the stored address, and a new address after a remove. Each change adds one row to `principal_email_changes`: an ID, the person, the old address, the time, and `confirmed`, which is false because this change has no fresh step. After a remove, the old address of the next change is the last one that was stored. So an unlink before a new sign-in gives two records and two notices to the same old address, and two quick changes give a notice to each old address. A first address is no change. The same address from another provider changes only `ProviderID`, writes an audit entry and is no change.
10. **The notice to the old address.** `RecordEmailChange` writes the address, the change, the audit entry, the notification `principal.email-changed` (severity `critical`) and one delivery to the old address in one transaction. The notification has no `Recipients`, so the dispatcher makes no other delivery and the new address gets none. Its data holds the ID of the change and no address. With no relay, the delivery is stored as skipped with `no-sender`. Before each attempt, the server compares the person and the contact with the row of that change. `StillTrue` answers yes while the row exists, because a change stays a fact. A person who is disabled gets no email, as for each other notice, and the delivery is skipped. A purge of the person removes the rows. The subject is "Your email address changed". The body says when, that this address gets no more notices, and what to do: contact an administrator. It does not show the new address.
11. **A skip is a record.** A delivery to a person with no contact, or on a server with no sender, is stored in the state `skipped` with a reason. The unique key of the deliveries stays for a subscription, because the principal of a subscription can change between two rounds. A delivery to a person has a key of its own: scope, notification, contact and principal. Without the principal, two recipients with no contact, or with one shared address, would share one row. The principal of a skip for a group is `group:` and the ID of the group, and for the administrators it is `administrators`. Neither is the ID of a person. `Enqueue` accepts a delivery in the state `skipped` with a reason, no attempts and the time of the skip. A skip writes no audit entry. The person reads it in `GET /api/dustpan/v1/me/notification-deliveries`.
12. **The check before each send.** `BeforeAttempt` calls a new port `Freshness`. For `token.expiry-warning`, the adapter reads the token by its ID. It answers no when the token is not active, when a rotation replaced it, when its owner is another principal, or when its expiry is not the expiry of the notification. The type `token.expiry-warning` still never goes to a subscription.
13. **The owner reads the own warning.** The object of the warning is the notifications of the server, so the rule of `ScopeActions` asks for `server:observe` and `server:manage-notifications`, which a Developer does not have. `CanRead` gets one rule for `token.expiry-warning`, and it comes first: the principal reads it only when it is the current owner of the token `token.id`. No grant gives this right, and a grant does not replace it. `principal.email-changed` has the same kind of rule: only the person of the change reads it. `notify.Route` excludes both types, and both are in the catalog of notification types. The rule goes in the catalog of code rules and in the guide.
14. **Business hours.** `notify.Quiet` with `calendar.Default()` gives the time of each attempt of a delivery to a person: at the routing, at each retry, and again directly before the send. So a retry, or a delivery that became due while the server was stopped, also waits. A wait counts as no attempt. The check before the attempt runs after the wait. A warning whose token has passed into the next level is `outdated`: the warning of that level goes at once, so the person gets one email and not two.
15. **No sink for a delivery to a person.** `internal/notifydispatch` groups deliveries by sink and loads the sink of each. Deliveries to persons form one group with the email sender of the installation. They load no sink and no subscription, and a failure never suspends a subscription. The group has the same time limit and lease as a sink.
16. **One email for one attempt that the relay accepted.** SMTP has no way to undo an accepted message. If the process stops after the relay accepted the message and before the record, the next claim sends it again. `Message-ID` is the same, so a mail client can show one message. The guide says that a second email is possible.

## Structure

- A `Relay` that is not checked cannot exist: `NewRelay` is the only constructor, and its fields are unexported.
- A header that is not checked cannot exist: the type `header` is unexported, and only `newHeader` makes one.
- A delivery to a person is made by one function, `notify.PersonDelivery`. It takes a `Contact` or a `SkipReason`, never neither. So the code cannot drop a recipient with no record.
- The lint setting `exhaustruct` refuses a literal of these types that leaves a field out.

## Contract

```go
// Package smtpsend, path internal/smtpsend (NEW).
type Config struct {
	Host, From, Username, TLS, CAFile string
	Port                              int
	Password                          []byte
	PlainAllowed                      func(context.Context) bool
	TLSPolicy                         tlspolicy.Policy
	ConsoleURL                        string
	Now                               func() time.Time
}

type Sender struct{ /* unexported */ }

// New returns ErrInvalid for a config that breaks a rule. The error names the
// setting and never its value.
func New(c Config) (*Sender, error)
func (s *Sender) Kind() notify.SinkKind // notify.SinkEmail
// Send returns nil, egress.ErrRefused, notify.ErrPermanent or notify.ErrTemporary.
func (s *Sender) Send(ctx context.Context, m notify.Message) error

// Package notify.
type SkipReason string

const (
	SkipNoContact   SkipReason = "no-contact"
	SkipNoSender    SkipReason = "no-sender"
	SkipNotPerson   SkipReason = "not-a-person" // a group or the administrators
	SkipNoAccess    SkipReason = "no-access"
	SkipOutdated    SkipReason = "outdated" // also when the notification no longer exists
)

// Delivery gets the field SkipReason. It is empty unless State is
// DeliverySkipped. Validate accepts a delivery with no subscription and no
// contact only with the state DeliverySkipped and a reason.
func PersonDelivery(id string, n Notification, principal string, to Contact, skip SkipReason, now time.Time) (Delivery, error)

// Attempt gets the field SkipReason too. Validate wants it exactly when State is
// DeliverySkipped. Record stores it.

// Freshness reports whether a notification still tells the truth. It is a part
// of Access. An error means that the dispatcher tries again later. For a token
// warning it also answers no when the token is in a later warning level.
type Freshness interface {
	StillTrue(ctx context.Context, principal string, n Notification) (bool, error)
}

// Contacts gets the method FormatOf. It returns the time zone of the preferences
// of principal, or UTC.
FormatOf(ctx context.Context, principal string) (Format, error)

// Deliveries gets the method OfPrincipal: the deliveries to the person, newest
// first, in pages. It never returns a delivery of a subscription.
OfPrincipal(ctx context.Context, principal string, page Page) ([]Delivery, error)

// Package internal/locale. Message returns the text of key in English with args.
// It returns an error for an unknown key, a missing argument and an extra one.
func Message(key string, args map[string]string) (string, error)

// Package principal.
type VerifiedEmail struct {
	Address    string
	ProviderID string
	At         time.Time
}

// EmailChange is one replace or remove of the address, with the old address.
type EmailChange struct {
	ID, PrincipalID, OldAddress string
	At                          time.Time
	Confirmed                   bool
}

// EmailWrite is one write of the address with its records. Email is nil for a
// remove. Change, Notice and Delivery are nil when the write is no change. The
// store refuses a write that has one of the three without the others.
type EmailWrite struct {
	PrincipalID string
	// ExpectedAddress is the stored address that the caller read. It is empty
	// when the person has none, also after a remove.
	ExpectedAddress string
	Email           *VerifiedEmail
	Entry           audit.Entry
	Change          *EmailChange
	Notice          *notify.Notification
	Delivery        *notify.Delivery
}

// RecordEmailChange stores w in the transaction of a sign-in or an unlink. It
// compares the stored address with ExpectedAddress and returns
// ErrConcurrentModification when they differ. It returns ErrNotFound for an
// unknown or deleted principal and ErrInvalid for an address that is not one
// bare address.
RecordEmailChange(ctx context.Context, w EmailWrite) error
// VerifiedEmail returns ErrNotFound when the principal is unknown, deleted,
// disabled or has no address.
VerifiedEmail(ctx context.Context, id string) (VerifiedEmail, error)
// EmailChange returns the change with this ID, or ErrNotFound.
EmailChange(ctx context.Context, id string) (EmailChange, error)
// LastEmailChange returns the newest change of the person, or ErrNotFound.
LastEmailChange(ctx context.Context, principalID string) (EmailChange, error)
```

Stored schema, in the baseline of each dialect:

| Table | Column | SQLite | PostgreSQL |
| --- | --- | --- | --- |
| `principals` | `verified_email` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` |
| `principals` | `verified_email_provider_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` |
| `principals` | `verified_email_at_ms` | `INTEGER` | `bigint` |
| `notification_deliveries` | `skip_reason` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` |

The new table `principal_email_changes` has the columns `id` (primary key), `principal_id` (foreign key), `old_address`, `changed_at_ms` and `confirmed`, all `NOT NULL`, and an index on `(principal_id, changed_at_ms)`.

The unique key of `notification_deliveries` becomes two partial unique indexes: `(scope, notification_id, subscription_id, contact)` where `subscription_id <> ''`, and `(scope, notification_id, contact, principal)` where `subscription_id = ''`.

API: `GET /api/dustpan/v1/settings` lists the `smtp.*` keys with their value and source. `smtp.password` shows `"secret": true` and `"set"`. A `PATCH` of any of them answers 409 with the code that a static setting has today. Two routes are new. Both have the authorization action of `GET /api/dustpan/v1/me/preferences` and no other method.

- `GET /api/dustpan/v1/me/contact` answers 200 with `{"verifiedEmail": "dev@example.com", "providerId": "<id>", "verifiedAt": "<RFC 3339, UTC>", "changedAt": null, "changeConfirmed": false}`, or with `null` in the first three fields when the person has no address. `changedAt` and `changeConfirmed` come from the last change and stay after a remove. It shows a person the address that the server uses.
- `GET /api/dustpan/v1/me/notification-deliveries` answers 200 with `{"deliveries": [{"id": "<id>", "type": "token.expiry-warning", "state": "skipped", "skipReason": "no-contact", "createdAt": "<time>", "nextAttemptAt": null, "endedAt": "<time>"}], "nextCursor": null}`, newest first. It takes `limit` and `cursor` with the limits and the 400 of the other paged routes. It never holds a delivery to another person or to a subscription, and no address.

No authorization action is new.

## Layers (defense in depth)

| Layer | Guard | Hostile case | Test |
| --- | --- | --- | --- |
| configuration | `NewRelay` checks each setting | A host with a space, CR or a path; port 0 and 65536; a sender address with two addresses; an unknown TLS mode; `none` to another host with the setting off | The server does not start, and the error holds no value |
| sign-in | Only a verified claim is stored | `email_verified` missing, `false`, `"true"` as a string, `1`; an address with CR LF, a display name, two addresses, 255 bytes | No address is stored |
| store | The row holds one bare address | The same table straight to the adapter | `ErrInvalid` |
| routing | One record for each recipient | A deleted person, a disabled person, a group, 51 recipients, two persons with one address | A skip with its reason, and one row for each person |
| change of the address | A notice to the old address | A stolen provider account that states a new address; an unlink and then a sign-in with a new address; two changes in one hour | The old address gets one notice for each change, and the enrollment state is not confirmed |
| before each attempt | The person, the contact and the change must match | A token warning with the old address as its contact; a change of another person; a contact that differs from the row | A skip |
| read rule | Only the owner of the token reads its warning | An administrator with every grant, the owner before a transfer, a missing `token.id` | `CanRead` answers no |
| own deliveries | The query has the principal of the session | The ID of another person as a parameter | The answer holds the deliveries of the caller only |
| before each attempt | `ContactsOf`, `CanRead`, `StillTrue` | An address that changed; a token that was revoked, rotated or given another owner after the routing | No email, a skip |
| sender: header | `newHeader` refuses CR, LF and NUL | `To` with `\r\nBcc: x@example.com` put straight into the message | `ErrPermanent`, and the relay gets no byte |
| sender: body | `html/template`, quoted-printable | A token name with HTML, a line of one dot, 100 bytes of text direction marks | The name shows as text, and the message has one end |
| connection | TLS before the sign-in; a check of the open connection | No STARTTLS; a wrong name, an expired and a self-signed certificate; a name that resolves to a public address with `none` | `egress.ErrRefused` or `ErrTemporary`, and the relay sees no password |
| connection | Limits | A relay that never answers, sends an endless line or an endless greeting | The send ends at the time limit with bounded memory |
| record | The class only | A relay answer that holds the address and the password | No log, delivery or audit entry holds them |

## Diagrams

```mermaid
sequenceDiagram
participant J as Warning job (on main)
participant O as Outbox
participant D as Dispatcher
participant C as Contacts
participant T as Tokens
participant S as SMTP sender
J->>O: token.expiry-warning, recipient = owner
D->>O: read
D->>C: ContactsOf(owner)
alt no address or no relay
  D->>D: store a skipped delivery with the reason
else one address
  D->>D: store a pending delivery
  D->>C: ContactsOf(owner), again
  D->>T: is the token still active, with this expiry?
  D->>S: Send
  S-->>D: accepted, temporary, permanent or refused
end
```

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| routing | The contact read fails | The next round, from the same cursor | No delivery is stored |
| before the attempt | The token read fails | The rule of `pkg/notify` | The delivery stays pending |
| send | A 4xx answer, a timeout or a lost connection | The rule of `pkg/notify`: 30 seconds, doubled up to 1 hour, at most 15 attempts | `pending`, then `abandoned` |
| send | A 5xx answer or a refused connection | None | `abandoned` |
| after the send | The process stops before the record | The next claim sends again | A second email with the same `Message-ID` |

## Risks

- A person who last signed in before this change has no address until the next sign-in. The reason `no-contact` shows it, and the guide says it.
- An operator can turn `egress.allowPlainConnections` off through the API while `smtp.tls` is `none`. Each send then refuses, and the next restart fails with the name of the setting and the command. The guide says it.
- An address can be old: the server learns a change only at a sign-in. A token warning holds no secret, so the harm is the name of a token and its expiry.
- `email_verified` is a statement of the provider. The operator who trusts a provider for sign-in trusts it for this too.
