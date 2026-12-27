---
version: 1
---

## Why

**Persona: namespace administrator.** A namespace administrator makes service principals for the jobs of one namespace, for example `ci-deploy`. Today the subject of a principal is unique on the whole installation. So the create in `acme` answers 409 when `beta` or the installation has a principal with that subject. The administrator of `acme` learns a name of another tenant, and can also take a name before `beta` uses it (issue 575).

The user path:

1. **API.** The administrator of `acme` sends `POST /api/server/namespaces/acme/principals` with `{"subject":"ci-deploy"}` and gets 201.
2. **API.** The administrator of `beta` sends the same body to `beta` and gets 201 too.
3. **API.** Each administrator grants a role to `principal:<id>` and makes a token.
4. **CLI.** A job runs with the token. A lock or an approval of `ci-deploy` of `acme` never applies to `ci-deploy` of `beta`.
5. **Audit log.** An entry of the job shows the name `ci-deploy` and the namespace `acme` next to the subject.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The name exists in the same namespace | 409 `principal.already-exists` | `GET /api/server/namespaces/{namespace}/principals?prefix=ci-deploy` |
| The name has a `:` or a `/`, or is longer than 128 characters | 400 `principal.invalid`, with the rule | Send a name that follows the rule |

## What Changes

- The server makes the subject of a service principal of a namespace: `namespace-principal:` and the ID of the principal.
- The short name moves to a new column. It is unique in its namespace among the principals that exist.
- `principal.ValidateSubject`, the sign-in methods and the stores refuse the prefix for each other principal, in any letter case. A table constraint is the last layer.
- The principal answers get the field `name`. An audit entry gets the fields `subjectName` and `subjectNamespace`, and the hash covers them.
- When the object of a successful change names a service principal of a namespace, a token of it or a grant that it holds, the entry gets the changes `principalName` and `principalNamespace`. The object holds only the ID. The store adds the names, so no writer of such an entry can forget them. The entry of a grant that ends with its collection now names the whole grant, and not only its ID.
- A lookup of the grants of a caller fails when two principals have the subject.
- The guides describe the name, the subject and the audit fields.

Out of scope:

- The subjects of installation principals and of people.
- The console. It lives in its own repository, and reads the new fields there.
- A conversion of stored rows: no tag shipped the old shape.

## ADR check

- **ADR 67, decision 7** (not owner-tagged): "A principal of a namespace belongs to one namespace." The change keeps it and extends it. ADR 70 changes decisions 2, 3, 4 and 5, and does not change decision 7.
- **ADR 72, decision 6**: "No field is optional in the encoding." The two new audit fields are always in the encoding, with an empty value when they are not set. ADR 240 extended the list in the same way.
- **ADR 216, decision 9** (owner-tagged by its title): "A subject is unique only in its home and its identity provider." The change moves toward this rule. No conflict.
- **ADR 362, decision 1** (owner, 2026-11-08): "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only." The change applies this rule. No conflict.
- **ADR 449** (this pull request) records the decision of the lead.

## Open questions

none

Questions that were considered:

- **Is the stored subject a scoped name or the ID?** The ID (ADR 449 decision 1). A scoped name gives a new principal the records of the old one.
- **Does the create body get a field `name`?** No. The comment on the issue keeps the field `subject`, with a short name.
- **Does the work wait for the namespace ID?** No. `principals.namespace_id` is a foreign key to `namespaces (id)` in both baselines.
- **Does a stored reference need the short name?** None was found. Trust rules and grants store the principal ID. The other records store the subject.

The rule asks for a second pass by a model of another provider. The author could not run one. An independent security review of the pull request takes its place, and the pull request says so.
