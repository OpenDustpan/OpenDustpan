---
version: 10
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A start of the server must write one audit entry for a fact and not a second one for the same fact. No audit port method does this today: `audit.Store` has Append, List and Check, `audit.EntryReader.LastEntry` reads the newest entry of any action, and a List and then an Append are two transactions, so two servers that start together could both append. This part adds the port method that closes the gap. It has no route, no setting and no screen: the administrator sees it only through the lock entry of the change `ip-allowlists-lock-record`.

The user path this part must make work:

1. **API.** An administrator lists the audit entries of a namespace with `GET /api/dustpan/v1/namespaces/{namespace}/audit` and finds one entry for one fact, even when two servers started together. The first user of the ports is the change `ip-allowlists-lock-record`, which writes its entry in the transaction of the namespace creation.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A request with a stale namespace fence. | The fence error that Append returns (`namespace.ErrFenced`), and nothing is appended. | `GET /api/dustpan/v1/namespaces/{namespace}/audit` |

## What Changes

- Open in this part: the NEW port `audit.ConditionalAppender`, the NEW type `audit.Conditional`, the NEW ports `access.RecordingCreator` and `namespace.RecordingStore` (the append in the transaction of a namespace creation), their conformance cases, and the SQL adapters of both dialects.
- The ports are tool-neutral and have no caller in this change. The caller is `ip-allowlists-lock-record`.

Out of scope: the lock entry, the action `ip-allowlist.lock-applied`, the switch, the settings, the view, the docs page.

Depends on:

- none

## Usability

- The port reads like Append for its errors, so a caller reads one doc comment.

## What main lacks

- No audit port method reads the newest entry of one action and appends in one transaction. Proof: `rg -n 'AppendIfNewestDiffers|ConditionalAppender' pkg internal --glob '*.go'` prints nothing; `audit.Store` has Append, List and Check, and `audit.EntryReader.LastEntry` reads the newest entry of any action (`pkg/audit/audit.go`).

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 60: Audit log port and log sinks** (not owner-tagged as a whole; the answers of the project owner in RFC 22 are recorded in it).

- Decisions that apply: 1 (current).
- Changed by: ADR 68, ADR 72, ADR 126, ADR 151, ADR 210, ADR 240, ADR 334 (`docs/adr/0060-audit-log-port-and-log-sinks.md`, header). Current rule: this ADR, with the ADRs of that list.
- Quote (decision 1): "A port with adapters. `pkg/audit` keeps the audit log port: append, list, export and check. The SQL stores are its adapters, and `audittest` is its conformance suite. A new port method gets conformance tests"
- Effect: The NEW port `audit.ConditionalAppender` is a new method set of the audit port. The suite cases come before the adapters, as the decision says.
- Conflict: none.

**ADR 210: The tool-neutral API: one prefix, resource paths, action names, versions and a style guide** (not owner-tagged).

- Decisions that apply: the path table at `docs/adr/0210-the-tool-neutral-api-prefix-paths-actions-versions-and-style.md:292`.
- Changed by and current rule: the row of ADR 210 in `docs/adr/INDEX.md`.
- Quote: "`/api/server/session-policy`, `/api/server/token-policy`, `/api/server/namespaces/{namespace}/ip-allowlist` | views of the settings resource (ADR 212 decision 7)".
- Effect: The legacy route `/api/server/namespaces/{namespace}/ip-allowlist` is replaced by the view. Task 4.3 removes it and names the console follow-up.
- Conflict: none.

## Open questions

Open questions: none. The questions that this part considered are answered. Two servers that start together write one entry through one method that holds the audit lock of the scope in one transaction. An entry that records a write goes in the transaction of that write (ADR 364: "Each event is written in the same transaction as its write."; ADR 338 consequence 1 for the namespace grant), through the NEW creation ports. A new port method gets conformance tests before any adapter implements it (ADR 60 decision 1).

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
