# 449. A service principal of a namespace has its stable ID as its subject

Status: accepted · 2026-12-22. Records a decision of the lead on issue 575

Changes:

- Extends ADR 67 decision 7: the name of a service principal of a namespace is unique in that namespace only.
- Extends ADR 72 decision 6: the hash field list gets the name and the namespace of the subject.
- Extends ADR 362 decision 1: the subject that a record stores for such a principal is a stable ID.

## Context

A subject is unique on the whole installation, because the server finds a
principal by its subject. A service principal of a namespace took its subject
from the same space. So an administrator of one namespace could see that a name
exists in another namespace, and could take a name before another namespace
used it.

Records keep a subject, not a principal ID: locks, job approvals, idempotency
keys, claims and audit entries. A subject that holds a name has a second
problem. When a person deletes `ci-deploy` and makes it again, each record of
the old principal applies to the new one. A subject that joins the namespace ID
and the name has the same problem.

## Decision

1. **The subject is the ID (lead, 2026-12-22).** The server makes the subject of
   a service principal of a namespace: a fixed prefix and the ID of the
   principal. No other subject can have the prefix, in any letter case. Each
   lookup and each comparison by subject stays as it is.
2. **The name is a label (lead, 2026-12-22).** The short name is a column of its
   own. It is unique in its namespace among the principals that exist. The
   server uses it for no lookup, except to find the principal that a request
   names by its namespace and its name.
3. **The answers show the three values (lead, 2026-12-22).** The API gives the
   subject, the name and the namespace. The audit log stores the three values at
   the time of the action. The console and the CLI show `ci-deploy (acme)`, and
   never the bare ID alone.
4. **Two rows for one subject are an error (lead, 2026-12-22).** A lookup that
   finds two principals for one subject fails. The unique index on the subject
   for the whole installation stays as the second layer.
5. **Other principals do not change (lead, 2026-12-22).** The subjects of
   installation principals and of people stay. No tag shipped the old shape, so
   no conversion of old rows exists.

## Consequences

- A new principal with the name of a deleted one holds no grant, lock, approval
  or idempotency key of the old one.
- A name in one namespace tells nothing about another namespace.
- A person who reads a raw subject sees an ID. The name is next to it in the
  audit log and in the API.
