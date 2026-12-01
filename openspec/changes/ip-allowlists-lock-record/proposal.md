---
version: 10
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A site administrator who locks the switch off wants a stored record of the lock in each namespace, so that a person can ask why the lists do not apply and the answer names an entry. The entry is the stored record of "first": no new table, column or setting (ADR 219 decision 4).

The user path this part must make work:

1. **CLI.** Start the server with `--ip-allowlists=false`.
2. **API.** Read `GET /api/dustpan/v1/namespaces/{namespace}/audit` and find one entry `ip-allowlist.lock-applied` with the state `off`.
3. **API.** Read `GET /api/dustpan/v1/namespaces/{namespace}/settings` and see `ipAllowlist.enabled` with `locked: true` and `source: static`.
4. **API.** Make a namespace while the lock is off, and find its entry right after the creation.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Start with a lock that the namespace has no entry for. | One audit entry for the lock in each namespace. | `GET /api/dustpan/v1/namespaces/{namespace}/audit` |
| The recorder fails after a namespace is made. | The create succeeds. The error is logged and audited. The next start writes the entry. | `GET /api/dustpan/v1/namespaces/{namespace}/audit` |

## What Changes

- Open in this part: the NEW audit action `ip-allowlist.lock-applied` with the detail `state`, the NEW function `ipallow.RecordLock`, the NEW port `LockRecorder` on `server.Config`, and the call from `storeNamespace` on both create paths and from the start.
- Done in `ip-allowlists-audit-append`: the port method that reads and appends in one transaction.
- The `@server` entry at each start stays in `ip-allowlists`.

Out of scope: the namespace key, the view, the docs page, the admin access report (issue #4571 "Build the admin access report (ADR 70 decision 29)").

Depends on:

- ip-allowlists
- ip-allowlists-audit-append
- the preflight pull request for the new field `LockRecorder` of `server.Config` (on main before this change starts)

## Usability

- The entry is not in the transaction of the create. A short gap between the create and the entry changes no access decision, because the gate reads the static lock, and the next start writes a missing entry.

## What main lacks

- No code writes a lock entry for a namespace. Proof: `rg -n 'lock-applied|RecordLock|LockRecorder' pkg internal --glob '*.go'` prints nothing.
- No handler call follows a namespace create. Both create paths meet in `storeNamespace` (`internal/api/server/namespaces.go:148`): it calls `h.namespaces.Create` when there is no access service and `h.access.CreateNamespace` when there is one.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 219: A lock in the static layer can turn a feature off** (owner-tagged).

- Changed by: none (`docs/adr/INDEX.md`, row 219: "-"). Current rule: this ADR.
- Quote (decision 1): "The static layer can lock each declared switch to on or to off, also a security switch."
- Quote (decision 4): "A security switch is one of: the audit log, the hash chain, signed checkpoints, the MFA requirement, break-glass, revoke on removal, and the IP allowlist feature."
- Effect: The IP allowlist feature is one switch. Owner decision 9: the setting `ipAllowlist.enabled` alone turns the namespace and token lists on, and the option `--ip-allowlists` stays as a static lock.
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
- Effect: The action names follow the map of decision 3. Main names the operator settings actions with the area `server:` (`pkg/identity/identity.go:257,271`). This change adds no operator action name.
- Conflict: none.

## Open questions

Open questions: none. The question that this part considered, whether the entry is in the transaction of the create, is answered: it is not. `pkg/ipallow` imports the namespace package, so the namespace service cannot call it (an import cycle), and the namespace and access services do not change. A missing entry is written at the next start, and no access decision depends on it.

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
