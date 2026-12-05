---
version: 10
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A list of 64 IPv6 entries in the longest form is about 2800 bytes. The stored value of a setting holds 1024 bytes today, so an administrator cannot save a full list. This part raises the limit for the list keys only (owner decision 11).

The user path this part must make work:

1. **API.** `PATCH /api/dustpan/v1/settings` with a list of 64 IPv6 entries stores the list.
2. **API.** The same call with a list of more than 4096 bytes gives 400, and the answer names the limit.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Save of a list that is longer than the stored value can hold. | 400 that names the limit that failed: 64 entries or 4096 bytes. | `GET /api/dustpan/v1/settings` |

## What Changes

- Open in this part: a limit field on `setting.Declaration`, set to 4096 bytes on the installation list key, and the matching in-place edit of the `settings` check in both baselines (owner decision 11).
- The namespace key takes the same limit in the change `ip-allowlists-namespace-key`.

Out of scope: the namespace key, the audit port, the lock entry, the view, the docs page.

Depends on:

- add-one-generic-settings-api
- the preflight pull request for the new field `Limit` of `setting.Declaration` (on main before this change starts)

## Usability

- The 400 names the limit that failed, so the administrator knows to shorten the list and does not guess.

## What main lacks

- A string value holds at most 1024 bytes (`pkg/setting/setting.go:85`, `internal/store/sqlite/migrations/0168_baseline.sql:1580`). A list of 64 IPv6 entries in the longest form is 64 x 43 bytes plus 63 commas, about 2800 bytes. Computed, not run. Owner decision 11 sets the limit to 4096 bytes.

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

**ADR 55: Sign-in and provisioning methods in milestone 4** (not owner-tagged).

- Decisions that apply: 8 (current), 11 (changed).
- Changed by: ADR 70 changes decisions 4, 9 and 11; ADR 285 changes decision 5; ADR 297 changes decision 9; ADR 301 extends decisions 6 and 7; ADR 301 extends decision 10; ADR 320 changes decisions 1 and 2; ADR 321 extends decision 1; ADR 321 extends decision 6; ADR 321 extends decision 7; ADR 321 extends decision 9. Chain to the end: ADR 70, ADR 285, ADR 297, ADR 301, ADR 320, ADR 321, ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 332, ADR 354, ADR 369, ADR 312, ADR 333, ADR 149, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 339, ADR 295, ADR 370.
- Current rule: this ADR, with ADR 70, 285, 297, 301, 320, 321.
- Quote (decision 8, `docs/adr/0055-sign-in-methods-in-milestone-4.md:89`): "IP allowlists are off by default, and each scope opts in."
- Quote: "An administrator of the installation turns the feature on first."
- Quote: "Then each scope opts in on its own: the installation, each namespace and each access token."
- Quote: "A scope that did not opt in has no list."
- Quote: "When the feature is on, each list applies to console sign-in and to requests with an access token."
- Quote (decision 11, line 104): "Each change writes an audit entry."
- Effect: The change follows decision 8 for off-by-default opt-in lists and decision 11 for an audit entry on each change. Decision 8 puts a list on each namespace and each token. Main has the namespace list on a legacy route. The new tasks of this change move it into the settings resource. The token list is in `ip-allowlists-token-lists`. Together the two changes do not narrow the spec.
- Conflict: none.

**Owner decisions that apply**

- **Decision 11 (owner)**: "These keys have a 4096-byte limit." This answers the question about the stored value. Task 2.1.

## Open questions

Open questions: none. The question that this part considered, the size of the limit, is answered by owner decision 11.

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
