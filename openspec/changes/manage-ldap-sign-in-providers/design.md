## Context

The static provider reads flags and files. Stored providers live in the database, in the table and behind the resource `/api/server/sign-in-providers` that the OpenID Connect and OAuth 2.0 providers use. They share the LDAP adapter, the group applier and the egress and TLS guards of the static provider.

Main has the static directory binding, the group claims with the source `ldap`, the count of the removals and the guards of the adapter. This change builds none of them again.

## Decisions

1. **Stored provider record.** The mode `ldap` joins the modes of the stored provider. A record holds URL, TLS mode, CA bundle reference, base DN, filters, group settings, limits and a password reference. The subject attribute is `entryUUID` or `objectGUID` only (ADR 397 decision 4, owner). A PATCH cannot change the URL or the subject attribute: the recorded binding holds both. The static ID is reserved. The record of the directory URL of a deleted ID stays, so a create with that ID and another URL answers 409.
2. **Password reference.** The reference names a variable or a file path from an allowlist that the operator sets at start. The server reads each allowlisted variable at the start, keeps the value as a `session.Password` and clears the variable, so no child process gets it. It opens an allowlisted file under a root with os.Root at each sign-in, so a new password in the file needs no restart. An empty, missing or unreadable value refuses the sign-in.
3. **TLS and egress rule.** A plain URL is refused unless the plain-connection setting is on. Certificate checks stay. A check at each sign-in covers a setting that turned off. The egress rules always refuse a loopback address outside tests, so a create with a loopback URL is refused too.
4. **Group claims path.** Done on main. Memberships change only through the one membership function with source ldap. A stored provider uses the same path with its own provider ID. A user absent from the directory is refused and gets no change.
5. **Static binding.** Main records the URL of the ID at the first start and refuses another URL. This change adds two things. The error of a changed URL names the procedure: start without the LDAP flags or with the old URL, call rebind, start with the new URL. A missing row while a principal of the ID signed in before also refuses the ID for a provider of another kind, because that provider would take these people. Each provider gets its row before its first sign-in: at the start, and again at each sign-in, because a restore can remove or replace the row while the server runs. So such a principal shows that the row was lost, or that a break-glass account with the prefix of the ID signed in with a passkey. The server refuses both, and the error names both causes: the provider would sign in as that account. A missing row while a principal with the subject prefix of the ID signed in before refuses the start. A person that an administrator made before the first start, with the source `local` and no sign-in, does not count: such a person exists before the first record. The check and the insert run in one transaction. There is no start marker, because a marker in the same database can be lost with the row, and the principals are the data that the check protects.
6. **Rebind.** `POST /api/server/sign-in-providers/{id}/rebind` needs the action `server:manage-sign-in`, a fresh authentication when `freshAuthEnabled` is on, and a reason. It checks the URL, changes the recorded URL and the URL of a stored provider, ends the sessions and writes an audit entry, in one transaction. It works on an ID that has a record, a stored provider or principals, so it also restores a lost record. It works when the server runs without the LDAP flags. The providers of all modes share one binding table, so rebind refuses an ID whose record has no `ldap:` prefix or whose stored provider has another mode. Without this rule, a directory could take the subjects of an OpenID Connect provider. For a lost record, a principal of the ID must have the source `ldap`, and no principal may have a source other than `ldap` and `local`. The caller must hold the reach of each principal of the ID, of each of their groups and of each group that the provider maps: whoever controls the new directory can sign in as each of these people and fill these groups. A disabled principal counts with each of its grants, because an administrator can enable it again. The check runs in the transaction of the change. A refusal is 403 with an audit entry that names the missing actions. The rebind sends the notification `sign-in-provider.rebound` to the administrators in the same transaction. A server process that still runs with the old URL refuses each sign-in of the provider, because the record has the new URL. The guide tells the operator to stop each process first.
7. **Delete and disable.** The rules of main for a stored provider apply. A delete is refused with 409 while principals have a subject of the provider, and the error says how many and what to do. A disable ends the sessions in the same transaction.
8. **Private ranges.** The private ranges that a stored provider may reach come only from a start flag of the operator. The API shows them and refuses a body that sets them. The refusal of a private address names the flag in the answer to an administrator and in the audit entry, never in the answer to a person who signs in. So a site administrator cannot open a private network that the operator did not name.

## Structure

Unexported ldapProvider type with constructor newLDAPProvider that checks ID, URL, DN, filters, subject attribute and limits. Only the constructor makes a value. The subject attribute is a kind with two values, so a third attribute cannot reach the adapter. The URL has no setter. The password is a reference field with no plain value in the API model.

## Risks

- A group claim adds a member to a protected group.
- The bind password leaks through the API, logs or audit entries.
- A changed directory reuses old subjects.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| API validation | Allowlist for URL scheme, DN, filters, attribute names, subject attribute, password reference and limits. No field for the private ranges. | POST an ldap:// URL, a loopback URL, a mail and an nsUniqueId subject attribute, a private range, a reference outside the allowlist, a symlink path and an oversize filter; each is refused before any connection. |
| service | Static ID check, fixed URL, rebind action, fresh step and reason, binding comparison, audit entry. | Create with the static ID, change the URL, create a deleted ID with another URL, rebind without the action, delete the binding row of an ID with principals and start. |
| database | Unique index on the directory URL and on the binding ID. | Two parallel creates with one URL, and two parallel first starts; one loses each time. |
| LDAP adapter (done on main) | Egress, TLS, no referrals, no empty password, user-name bounds, 10 second limits, 1000 entry limit, disabled user refused. | Use a blocked host, a bad certificate, a referral answer, an empty password and a disabled user; each sign-in is refused and no password is logged. |

## Diagrams

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/session]
P2[internal/signinsvc]
P3[internal/api/server]
P2 --> P1
P3 --> P1
P3 --> P2
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| LDAP operation time limit | 10 | seconds | each connection and each operation of one LDAP sign-in |
| Group search size limit | 1000 | entries | one group search of one sign-in |
| Rebind effect on sessions | 0 | sessions of the provider kept | one rebind or disable of a provider |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph Admin[Administrator boundary]
 A[Site administrator]
 end
 subgraph Server[Server boundary]
 R[Provider routes]
 S[Sign-in service]
 D[(Database)]
 end
 subgraph Host[Operator host boundary]
 P[Password variable or file]
 end
 subgraph Dir[Directory boundary]
 L[LDAP directory]
 end
 A --> R
 R --> D
 S --> D
 S --> P
 S --> L
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Administrator boundary | E | A caller without the sign-in management action creates, rebinds or deletes a provider. | boundary check | The handler checks the body with an allowlist and refuses an invalid field. | Send a create with a bad field; it answers 400 and stores nothing. |
| Administrator boundary | E | A caller without the sign-in management action creates, rebinds or deletes a provider. | encode or contain | Queries use placeholders only. | Send a provider ID with SQL text; the store keeps it as a plain value. |
| Administrator boundary | E | A caller without the sign-in management action creates, rebinds or deletes a provider. | limit | The body has a size limit. | Send an oversize body; it is refused. |
| Administrator boundary | E | A caller without the sign-in management action creates, rebinds or deletes a provider. | authorize at point of use | Each route declares its action and the service checks it for the provider. | Call each route without the action; each answers 403 and changes no record. |
| Administrator boundary | E | A caller without the sign-in management action creates, rebinds or deletes a provider. | fail closed | An unknown action state denies and writes an audit entry. | Break the authorizer; the route denies. |
| Server boundary | T | A changed URL lets a new directory reuse old subjects and grants. | boundary check | A PATCH with another URL is refused and names the rebind route. | PATCH with another URL; it answers 409. |
| Server boundary | T | A changed URL lets a new directory reuse old subjects and grants. | encode or contain | The binding row has a unique key on the ID. | Insert a second row for one ID; the store refuses it. |
| Server boundary | T | A changed URL lets a new directory reuse old subjects and grants. | limit | Only the rebind route changes the URL, one provider at a time. | Rebind two providers to one URL; the second is refused. |
| Server boundary | T | A changed URL lets a new directory reuse old subjects and grants. | authorize at point of use | Rebind needs `server:manage-sign-in`, and a fresh authentication when `freshAuthEnabled` is on. | Rebind with the read action only, and rebind with no fresh step while the setting is on; each answers 403. |
| Server boundary | T | A changed URL lets a new directory reuse old subjects and grants. | fail closed | The start refuses on a changed URL, and on a lost row while principals have the subject prefix. | Start with another URL, and with the row of an ID with principals deleted; both refuse. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | boundary check | The reference must be on the operator allowlist. | Create with a reference outside the list; it answers 400. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | encode or contain | Files open under os.Root and the password is never in a model field. | Name a symlink path; the server refuses it. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | limit | The file read has a size limit. The server clears each allowlisted variable after the start. | Point at a huge file; the sign-in is refused. Read the variable after the start; it is not set. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | authorize at point of use | Only the sign-in service uses the value, at the time of the bind. | Read a provider through the API; no password shows. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | fail closed | An empty or unreadable value refuses the sign-in. | Start with an empty variable; the sign-in is refused and the log holds no password. |
| Directory boundary | S | A hostile directory sends a referral, an oversize answer, or a bad certificate. | boundary check | The adapter checks the user name and the answer shape. | Send a control character in the name; it is refused before any connection. |
| Directory boundary | S | A hostile directory sends a referral, an oversize answer, or a bad certificate. | encode or contain | The filter escapes the user name and the egress rules check the resolved address. | Send a filter metacharacter and a blocked host; each is refused or escaped. |
| Directory boundary | S | A hostile directory sends a referral, an oversize answer, or a bad certificate. | limit | 10 second limits and 1000 entries. | Answer with 1001 entries; the sign-in is refused. |
| Directory boundary | S | A hostile directory sends a referral, an oversize answer, or a bad certificate. | authorize at point of use | The bind as the user proves the password, not the service bind. | Give a wrong password; the sign-in is refused. |
| Directory boundary | S | A hostile directory sends a referral, an oversize answer, or a bad certificate. | fail closed | No referrals and certificate checks; any error denies. | Answer with a referral and an untrusted certificate; each is refused. |
| Server boundary | R | A rebind, a delete or a group change happens without a record. | boundary check | Rebind needs a typed reason. | Rebind with no reason; it answers 400. |
| Server boundary | R | A rebind, a delete or a group change happens without a record. | encode or contain | The server refuses a reason with a control character. | Send a reason with a line break; it answers 400. |
| Server boundary | R | A rebind, a delete or a group change happens without a record. | limit | The reason has a length limit. | Send a long reason; it is refused. |
| Server boundary | R | A rebind, a delete or a group change happens without a record. | authorize at point of use | The audit entry names the caller from the checked identity. | Rebind with a token; the entry names its principal. |
| Server boundary | R | A rebind, a delete or a group change happens without a record. | fail closed | The change and the audit entry commit together. | Fail the audit write; the change does not apply. |
| Server boundary | D | Two parallel writes or starts make duplicate records or block sign-in. | boundary check | Create checks the URL and ID before the write. | Create with a duplicate ID; it answers 409. |
| Server boundary | D | Two parallel writes or starts make duplicate records or block sign-in. | encode or contain | One transaction checks the principals and writes the row. | Start two servers together; one row exists. |
| Server boundary | D | Two parallel writes or starts make duplicate records or block sign-in. | limit | Unique indexes and bounded directory limits. | Two parallel creates with one URL; one answers 409. |
| Server boundary | D | Two parallel writes or starts make duplicate records or block sign-in. | authorize at point of use | Only a holder of the action creates a provider, so an outsider cannot fill the table. | Create 100 providers without the action; each answers 403. |
| Server boundary | D | Two parallel writes or starts make duplicate records or block sign-in. | fail closed | A lost row refuses the start while principals have the subject prefix. | Delete the row of an ID with principals and start; the server refuses. |
