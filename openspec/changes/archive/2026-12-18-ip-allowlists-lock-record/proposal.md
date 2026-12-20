---
version: 14
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A site administrator who locks the switch off wants a stored record of the lock in each namespace, so that a person can ask why the lists do not apply and the answer names an entry. The entry is the stored record of "first": no new table, column or setting (ADR 219 decision 4).

The user path this part must make work:

1. **CLI.** Start the server with `--ip-allowlists=false`.
2. **API.** Read `GET /api/audit/entries?organization={namespace}` and find one entry `ip-allowlist.lock-applied` with the state `off`.
3. **API.** Read `GET /api/dustpan/v1/namespaces/{namespace}/settings` and see `ipAllowlist.enabled` with `locked: true` and `source: static`.
4. **API.** Make a namespace while the lock is off, and find its entry in the audit scope of the namespace. The entry is in the same transaction as the creation.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Start with a lock that the namespace has no entry for. | One audit entry for the lock in each namespace. | `GET /api/audit/entries?organization={namespace}` |
| The append of the entry fails during the creation of a namespace. | The creation fails and stores nothing. The caller sees the error of the create. | `GET /api/audit/entries?organization={namespace}` |

## What Changes

- Open in this part: the NEW audit action `ip-allowlist.lock-applied` with the detail `state`, the NEW function `ipallow.RecordLock`, the NEW port `LockRecorder` and the NEW field `NamespaceRecorder` (type `audit.NamespaceRecorder`) on `server.Config`, the NEW method `CreateNamespaceRecording` of the access service, and the value that `storeNamespace` passes on both create paths. The start writes the entry for the namespaces that exist.
- Done in `ip-allowlists-audit-append`: the port method that reads and appends in one transaction, and the creation ports that append in the transaction of a namespace creation.
- The `@server` entry at each start stays in `ip-allowlists`.

Out of scope: the namespace key, the view, the docs page, the admin access report (issue #4571 "Build the admin access report (ADR 70 decision 29)").

Depends on:

- ip-allowlists
- ip-allowlists-audit-append
- housekeeping-principals-install (each namespace creation writes the housekeeping grants of the namespace; this change adds the first caller of the recording create, so it must write them too)

Before this change starts, the preflight pull request for the two NEW fields `LockRecorder` and `NamespaceRecorder` of `server.Config` must be on main. It is not a change of `openspec/changes`.

## Usability

- The entry of a new namespace is in the transaction of the create (ADR 364, ADR 338 consequence 1). The start-time record is separate: the installation-level WARN and the `@server` entry have no write to join, so the start writes them again at each start, and writes the entry of an existing namespace that has none.

## What main lacks

- No code writes a lock entry for a namespace. Proof: `rg -n 'lock-applied|RecordLock|LockRecorder' pkg internal --glob '*.go'` prints nothing.
- No creation call carries an entry. Both create paths meet in `storeNamespace` (`internal/api/server/namespaces.go:148`): it calls `h.namespaces.Create` when there is no access service and `h.access.CreateNamespace` when there is one.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 219: A lock in the static layer can turn a feature off** (owner-tagged).

- Changed by: none (`docs/adr/INDEX.md`, row 219: "-"). Current rule: this ADR.
- Quote (decision 1): "The static layer can lock each declared switch to on or to off, also a security switch."
- Quote (decision 4): "A security switch is one of: the audit log, the hash chain, signed checkpoints, the MFA requirement, break-glass, revoke on removal, and the IP allowlist feature."
- Effect: The IP allowlist feature is one switch. Owner decision 9: the setting `ipAllowlist.enabled` alone turns the namespace and token lists on, and the option `--ip-allowlists` stays as a static lock.
- Conflict: none.

**ADR 398: IP allowlists cannot go on without a list that holds the caller** (owner-tagged).

- Changed by: none. Current rule: this ADR.
- Quote (decision 1): "When the static layer locks `ipAllowlist.enabled` to on and no installation list is stored, the server refuses to start."
- Effect: A test of this change that starts with the lock on stores an installation list first. The refusals are built by `ip-allowlists`, not by this change.
- Conflict: none.

**ADR 70 decision 29 and GLOSSARY.md "admin access report"** (ADR 219 decision 4 names the report).

- Quote (ADR 219 decision 4): "the admin access report (ADR 70 decision 29) lists it."
- Effect: The admin access report does not exist on main. Proof: `rg -n 'access report|AccessReport' pkg internal --glob '*.go'` finds no handler, route, port or type; only `GLOSSARY.md:735` and ADR 70 decision 29 define it. This change builds no report. The issue #4571 "Build the admin access report (ADR 70 decision 29)" holds it. That change must list the IP allowlist lock (ADR 219 decision 4), and `ip-allowlists` is the first entry it must list. ADR 219 decision 4 does not change.
- Conflict: none. The task text of this change drops the clause "the admin access report lists it" and says when the report lists the lock.

**ADR 216: Namespace administration and operator scope: where each installation action goes (owner)** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current).
- Changed by: ADR 273 changes decision 8. Chain to the end: ADR 273, ADR 286.
- Current rule: this ADR, with ADR 273.
- Quote: "Operator actions keep the area `installation:`."
- Effect: The action names follow the map of decision 3. Main names the operator settings actions with the area `server:` ((read only) `pkg/identity/identity.go`, lines 257 and 271). This change adds no operator action name.
- Conflict: none.

## Open questions

none

## Create transaction

The question that this part considered, whether the entry is in the transaction of the create, is answered: it is. ADR 364 (owner, "Agreed"): "Each event is written in the same transaction as its write." ADR 338 consequence 1 (owner, 2026-11-07): the namespace grant is made in the same transaction that makes the namespace. The start-time record has no write to join, so it stays separate and runs at each start.

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
