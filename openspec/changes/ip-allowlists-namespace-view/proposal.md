---
version: 12
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A site administrator wants one place that shows the namespace list with its own words, so that the console and the CLI read one view and the administrator does not need to know the settings key.

The user path this part must make work:

1. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist` reads the list.
2. **API.** `PATCH` on the same path sets it, with the same revision, `ETag` and audit entry as the namespace settings route.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Read or change of the list by a caller without `namespace:manage-ip-allowlist`. | 403 that names the action. | `GET /api/dustpan/v1/namespaces/{namespace}/settings` |
| Save of a list with an entry that is not a valid CIDR or address. | 400 with error code ip-allowlist.invalid-cidr that names the bad entry. | `GET /api/dustpan/v1/settings` |

## What Changes

- Open in this part: the NEW view `GET` and `PATCH` `/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`, its label in `joinLabels`, and the extension of `settingExtraActions` to the namespace scope for this key.
- The generated API description and clients change in this part with their generators.

Out of scope: the docs page, the e2e step, the own list of an access token.

Depends on:

- ip-allowlists-namespace-key

## Usability

- The view adds no rule. A change through the view and a change through the namespace settings give the same revision, `ETag` and audit entry, so the administrator sees one history.

## What main lacks

- No view of the settings resource. Proof: `rg -n 'settings/(session-policy|token-policy|ip-allowlist)' pkg internal --glob '*.go' --glob '!*_test.go'` prints nothing (exit 1). Only a test table names the planned paths of the other two policies ((read only) `pkg/dustpan/apidesc_test.go`, line 605).

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 212: The planner role, SMTP settings, fresh MFA for weaker settings and approvals, trusted proxies, restore audit entries, the branding preset and one settings API** (not owner-tagged as a whole). Decision 7 carries "(owner decision 2026-10-18)".

- Decisions that apply: 3 (changed), 7 (current, owner), 8 (current).
- Changed by: ADR 227 changes decision 3; ADR 232 changes decision 6; ADR 235 changes decision 6; ADR 301 extends decision 2; ADR 365 changes decision 5; ADR 373 extends decision 1; ADR 385 changes decision 3. Chain to the end: ADR 227, ADR 232, ADR 235, ADR 301, ADR 365, ADR 373, ADR 385. ADR 385 is owner-tagged (owner, 2026-11-15).
- Current rule: this ADR, with ADR 227, 232, 235, 301, 365, 373, 385.
- Quote (decision 7, `docs/adr/0212-planner-role-smtp-settings-fresh-mfa-proxies-restore-audit-and-branding.md:256`): "`/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`. A view answers the keys of its group, with the same revision, `ETag`, `PATCH` and lock rules. A view adds no setting and no rule of its own. A change through a view is a change of the resource."
- Quote (decision 7): "The actions are `installation:read-settings` and `installation:manage-settings` on `@server`, and `namespace:read-settings` and `namespace:manage-settings` on the namespace." Main names the installation actions `server:read-settings` and `server:manage-settings` ((read only) `pkg/identity/identity.go` at lines 257 and 271).
- Quote (decision 3): "A change of an installation setting or of a namespace setting through the API needs a fresh MFA step when it makes the installation or the namespace less secure. When one key of a `PATCH` reduces security, the whole `PATCH` needs the step."
- Quote (decision 3 list): "IP allowlists from on to off,".
- Quote (ADR 385 decision 3): "An access token never gives one. The refusal is `403` with `mfa.fresh-step-required`." Quote (ADR 385 decision 2): "When the setting is off, the server asks a person for no fresh authentication." Main has the setting `freshAuthEnabled` ((read only) `pkg/setting/setting.go`, line 371, default off, read at (read only) `internal/api/server/settings.go`, line 570), so the fresh step on main is on only when an administrator sets the setting to on.
- Effect: The namespace list becomes a key of the namespace settings resource, and the view only groups it. The key declares `ReducesSecurity` (the same hook as `listReducesSecurity`, which is in (read only) `pkg/ipallow/settings.go` at line 47), so only a change that widens or clears the list needs a fresh step. Main today needs a step for every `PUT` and `DELETE` only while `freshAuthEnabled` is on. The ADR settles this for settings, so it is not an open question.
- Conflict: none. Owner-tagged decision 7 is followed by its words.

**ADR 210: The tool-neutral API: one prefix, resource paths, action names, versions and a style guide** (not owner-tagged).

- Decisions that apply: the path table at `docs/adr/0210-the-tool-neutral-api-prefix-paths-actions-versions-and-style.md:292`.
- Changed by and current rule: the row of ADR 210 in `docs/adr/INDEX.md`.
- Quote: "`/api/server/session-policy`, `/api/server/token-policy`, `/api/server/namespaces/{namespace}/ip-allowlist` | views of the settings resource (ADR 212 decision 7)".
- Effect: The legacy route `/api/server/namespaces/{namespace}/ip-allowlist` is replaced by the view. Task 4.3 removes it and names the console follow-up.
- Conflict: none.

## Owner decisions that apply

- **Decision 10 (owner)**: "The settings actions plus namespace:manage-ip-allowlist govern the namespace list." This answers the question about the actions. Task 2.1.

## Open questions

Open questions: none. The question that this part considered, which action reads and changes the list through the view, is answered by owner decision 10.

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
