## Context

The static provider reads flags and files. Stored providers live in the database, in the table and behind the resource `/api/server/sign-in-providers` that the OpenID Connect and OAuth 2.0 providers use. They share the LDAP adapter, the group applier and the egress and TLS guards of the static provider.

Main has the static directory binding, the group claims with the source `ldap`, the count of the removals and the guards of the adapter. This change builds none of them again.

## Decisions

1. **Stored provider record.** The mode `ldap` joins the modes of the stored provider. A record holds URL, TLS mode, CA bundle, base DN, filters, group settings, limits and a password reference. The subject attribute is `entryUUID` or `objectGUID` only (ADR 397 decision 4, owner). A PATCH cannot change the URL or the subject attribute: the recorded binding holds both. The CA bundle is the PEM text of certificates. A bundle with a private key or another block is refused, so no key reaches the database or an answer. The static ID is reserved. The record of the directory URL of a deleted ID stays, so a create with that ID and another URL answers 409. If the server cannot read the settings of one record, it shows that provider with `settingsRefused` and keeps the others. The provider signs nobody in and is no sign-in path. It still counts as an identity provider for the default of the password sign-in and for the fresh step, so that a damaged record weakens neither. A disable and a delete do not read the settings. A rebind reads them, so the server refuses it.
2. **Password reference.** The reference names a variable or a file path from an allowlist that the operator sets at start. Each entry of the list has the form `<directory URL>=<reference>`, for example `ldaps://ldap.example.org=env:DUSTPAN_LDAP_PASSWORD_CORP`, and it is split at the first `=`. The password goes only to a directory whose URL equals the URL of an entry with this reference, both in the normal form of the recorded URL. So the scheme, the host and the port must agree, and an entry with `ldaps://` never gives the password to the same host with `ldap://`. Without this rule, a site administrator could make a second provider with their own URL and the reference of another directory, and get the password in clear. One reference can have several entries. A host is an IP address or a DNS name in ASCII, and no entry has a wildcard. An entry with no URL refuses the start. The server compares the URL at the create, at the change, at the rebind and again immediately before the bind. With an entry with `ldap://`, a connection sends the password after StartTLS. It sends it with no TLS only while the setting `egress.allowPlainConnections` is on. With the setting on, a site administrator can make a stored provider send its bind password in clear text. After a rebind, the operator deletes the entry with the old URL: a restore of an older backup brings the old URL back. The server reads each allowlisted variable at the start, keeps the value as a `session.Password` and clears the variable, so no child process gets it. It opens an allowlisted file under a root with os.Root at each sign-in, so a new password in the file needs no restart. An empty, missing or unreadable value refuses the sign-in. A reference has the form `env:NAME` or `file:/path`. A variable that starts with `DUSTPAN_` must start with `DUSTPAN_LDAP_PASSWORD_`, because the other variables of this kind hold the keys and the settings of the server. The package `internal/passwordref` holds the list, and `internal/secretfile` reads each secret file of the server in one way.
3. **TLS and egress rule.** A stored provider has the TLS rule of the static provider. ADR 292 decision 1 says: "The server refuses an LDAP connection and an SMTP connection that has no TLS, except to a loopback address. (owner)" Decision 2 says: "An installation can allow plain connections with one setting. The setting is off by default. (owner)" Neither names an exception for a stored provider. The create, the change and the rebind read the setting, and each connection reads it again, which covers a setting that turned off. The save cannot trust the address of a name, so it accepts a loopback IP address only, as the static provider does. A name such as `localhost` needs the setting. The connection checks the resolved address when it opens. The operator locks the setting off with `DUSTPAN_ALLOW_PLAIN_CONNECTIONS=false`. Certificate checks stay, and no setting turns them off. The egress rules always refuse a loopback address outside tests, so a create with a loopback URL is refused too. This refusal is in the check of the installation in `pkg/dustpan`, because the tests of the domain package use a loopback directory.
4. **Group claims path.** Done on main. Memberships change only through the one membership function with source ldap. A stored provider uses the same path with its own provider ID. A user absent from the directory is refused and gets no change.
5. **Static binding.** Main records the URL of the ID at the first start and refuses another URL. This change adds two things. The error of a changed URL names the procedure: start without the LDAP flags or with the old URL, call rebind, start with the new URL. A missing row while a principal of the ID signed in before also refuses the ID for a provider of another kind, because that provider would take these people. Each provider gets its row before its first sign-in: at the start, and again at each sign-in, because a restore can remove or replace the row while the server runs. So such a principal shows that the row was lost, or that a break-glass account with the prefix of the ID signed in with a passkey. The server refuses both, and the error names both causes: the provider would sign in as that account. A missing row while a principal with the subject prefix of the ID signed in before refuses the start. A person that an administrator made before the first start, with the source `local` and no sign-in, does not count: such a person exists before the first record. The check and the insert run in one transaction. There is no start marker, because a marker in the same database can be lost with the row, and the principals are the data that the check protects.
6. **Rebind.** `POST /api/server/sign-in-providers/{id}/rebind` needs the action `server:manage-sign-in`, a fresh authentication when `freshAuthEnabled` is on, and a reason. It checks the URL, changes the recorded URL and the URL of a stored provider, ends the sessions and writes an audit entry, in one transaction. It works on an ID that has a record, a stored provider or principals, so it also restores a lost record. It works when the server runs without the LDAP flags. The providers of all modes share one binding table, so rebind refuses an ID whose record has no `ldap:` prefix or whose stored provider has another mode. Without this rule, a directory could take the subjects of an OpenID Connect provider. For a lost record, a principal of the ID must have the source `ldap`, and no principal may have a source other than `ldap` and `local`. The caller must hold the reach of each principal of the ID, of each of their groups and of each group that the provider maps: whoever controls the new directory can sign in as each of these people and fill these groups. A disabled principal counts with each of its grants, because an administrator can enable it again. The check runs in the transaction of the change. A refusal is 403 with an audit entry that names the missing actions. The rebind sends the notification `sign-in-provider.rebound` to the administrators in the same transaction. A server process that still runs with the old URL refuses each sign-in of the provider, because the record has the new URL. The guide tells the operator to stop each process first. Each stored sign-in carries the version, the URL and the subject attribute that it used. The server compares them with the provider and its record before it reaches the person, again in the transaction that changes the memberships, and again in the transaction of the session, so a sign-in in progress never completes against the old directory. The check with the memberships is necessary: a personal token of the person uses a membership with no session, so a membership that the old directory adds after the rebind would give rights that the present directory does not give and that the reach check of the rebind did not see. The store runs each of these transactions fully before or fully after the rebind.

   A create of an LDAP provider runs the same reach check in the transaction of the create. An ID can have people and no stored provider: the operator removed the LDAP flags, or an administrator made the people first. Without the check, the caller would choose the certificates, the filter and the disabled rule for these people. An ID with no people and no mapped group passes.

   A change of a directory setting runs the same reach check in the transaction of the change. The settings decide who can answer as the directory, which entry a user name matches, whether a person who is disabled in the directory can sign in, and which groups a sign-in gives. Only `userNameAttribute`, `emailAttribute` and `nameAttribute` are free, because they give texts that people read. The code names the free settings and not the guarded ones, so a new setting is guarded from the start. A test puts each setting in one of the two groups. An enable, and a change of `autoCreate` to true, run the check too, because they let people in. A disable is free. The store compares the settings with the row that it reads in the transaction, and it refuses such a change when the caller gives no check. The list of the operator does not bind the certificate authority. The entry of the change has the fingerprints of the old and the new certificates. The entry of a change and of a rebind tells when the bind password goes in clear text from now on.

   The answer of the rebind has the number of the memberships from sign-ins through the provider that stay.

   When only a later check refuses, these effects of the sign-in can stay:
   - **Memberships** stay only when their transaction came before the rebind. The provider was then the present one, and the rebind counted these groups in its reach check. As for each earlier sign-in, they stay until the next sign-in of the person through the new directory that returns groups, which computes them again. An administrator can remove them before that.
   - **A person made automatically** can stay, also when the rebind came between the first check and the write of the person. The person has no grant, no group, no token and no session. The subject has the ID of the provider and the subject value of the old directory, so only a later accepted sign-in with the same subject can use it. The audit entry of the create stays.
   - **A disable** from an entry that the old directory marks as disabled can come after the rebind. It only removes access. It has an audit entry, and an administrator can enable the person again. To drop it could keep access that a directory ended.
7. **Delete and disable.** The rules of main for a stored provider apply. A delete is refused with 409 while principals have a subject of the provider, and the error says how many and what to do. A disable ends the sessions in the same transaction.
8. **Private ranges.** The private ranges that a stored provider may reach come only from a start flag of the operator. The API shows them and refuses a body that sets them. The refusal of a private address names the flag in the answer to an administrator and in the audit entry, never in the answer to a person who signs in. So a site administrator cannot open a private network that the operator did not name.

## Structure

`internal/directoryconf` holds the settings of a stored directory and reads the document of the settings. It refuses an unknown field, a second value and a document over 1 MiB. `pkg/session` keeps this document as JSON, because a type of the SDK cannot name an internal type. The unexported type `ldapProvider` in `pkg/session` has the constructor `newLDAPProvider`, which checks URL, DN, filters, subject attribute and limits. Only the constructor makes a value. The URL and the subject attribute have no setter. The password is a reference, and no field holds its value.

The store writes the alert of a change in the transaction of the change, with the mode that it reads there. So no caller can leave the alert out.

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
| Operator host boundary | I | A site administrator sends the bind password of one directory to a server of their own. | boundary check | The entry of the operator names the directory URL together with the reference. | Create a second provider with another URL and the listed reference; it answers 400. Rebind to another URL; it answers 409. |
| Operator host boundary | I | A site administrator sends the bind password of one directory to a server of their own. | authorize at point of use | The sign-in compares the URL again immediately before the bind. | Store a row with another URL and sign in; no bind reaches that server. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | encode or contain | Files open under os.Root and the password is never in a model field. | Name a symlink path; the server refuses it. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | limit | The file read has a size limit. The server clears each allowlisted variable after the start. | Point at a huge file; the sign-in is refused. Read the variable after the start; it is not set. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | authorize at point of use | Only the sign-in service uses the value, at the time of the bind. | Read a provider through the API; no password shows. |
| Operator host boundary | I | The bind password leaks through the API, logs or audit entries, or a symlink reads another file. | fail closed | An empty or unreadable value refuses the sign-in. | Start with an empty variable; the sign-in is refused and the log holds no password. |
| Operator host boundary | I | The bind password goes over a connection with no TLS that the installation does not allow. | boundary check | A create, a change and a rebind with no TLS read the setting. | Send each of them with the setting off; each answers 400. |
| Operator host boundary | I | The bind password goes over a connection with no TLS that the installation does not allow. | authorize at point of use | The connection reads the setting and checks the resolved address. | Store a row with a plain URL and sign in with the setting off; no bind is sent. |
| Administrator boundary | E | A site administrator changes the certificate authority and signs in as a person with more rights. | authorize at point of use | The transaction of the change runs the reach check of the rebind. | Change each setting of the list without the reach; each answers 403 and changes nothing. |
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
