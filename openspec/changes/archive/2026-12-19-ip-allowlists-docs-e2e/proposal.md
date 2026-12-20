---
version: 12
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A site administrator follows the docs page alone to turn the lists on, opt in a namespace, deny and allow. The page must say what the code does, and each command on it must run.

The user path this part must make work:

1. **Docs page.** Follow docs/guides/ip-allowlists.md to enable, opt in, deny and allow.
2. **E2E.** Run the allowlist e2e suite over TLS against the real binary, with the Pulumi CLI and OpenTofu.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A command on the page fails when run as written. | The docs test fails. | `make docs-lint` |

## What Changes

- Open in this part: the docs page for the setting that alone turns the lists on, the option as a lock, the namespace view and its actions, and the limit of 4096 bytes. The e2e step with the real Pulumi CLI and OpenTofu, and the usability check.

Out of scope: new code behavior. This part changes docs and tests only.

Depends on:

- ip-allowlists
- ip-allowlists-list-limit
- ip-allowlists-lock-record
- ip-allowlists-namespace-view
- `ip-allowlists-namespace-key`, for task 1.1 only (its task 2.5 removes the exemption of the bootstrap admin token)

## Usability

- The docs page tells an administrator to set a namespace list through the view or the settings route, and says that a token never gives a fresh sign-in. The page says that the setting alone turns the lists on.

## What main lacks

- The docs page names the legacy route and the option as the switch. Proof: `rg -n 'ip-allowlists|/ip-allowlist' docs/guides/ip-allowlists.md`.
- No e2e case sets the namespace list through the view. Proof: `rg -n 'settings/ip-allowlist' e2e` prints nothing.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 55: Sign-in and provisioning methods in milestone 4** (not owner-tagged).

- Decisions that apply: 8 (current), 11 (changed).
- Changed by: ADR 70 changes decisions 4, 9 and 11; ADR 285 changes decision 5; ADR 297 changes decision 9; ADR 301 extends decisions 6 and 7; ADR 301 extends decision 10; ADR 320 changes decisions 1 and 2; ADR 321 extends decision 1; ADR 321 extends decision 6; ADR 321 extends decision 7; ADR 321 extends decision 9; ADR 403 changes decision 8. Chain to the end: ADR 70, ADR 285, ADR 297, ADR 301, ADR 320, ADR 321, ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 332, ADR 354, ADR 369, ADR 312, ADR 333, ADR 149, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 339, ADR 295, ADR 370.
- Current rule: this ADR, with ADR 70, 285, 297, 301, 320, 321, 403.
- Quote (decision 8, `docs/adr/0055-sign-in-methods-in-milestone-4.md:89`): "IP allowlists are off by default, and each scope opts in."
- Quote: "An administrator of the installation turns the feature on first."
- Quote: "Then each scope opts in on its own: the installation, each namespace and each access token."
- Quote: "A scope that did not opt in has no list."
- Quote: "When the feature is on, each list applies to console sign-in and to requests with an access token."
- Quote (decision 11, line 104): "Each change writes an audit entry."
- Effect: The change follows decision 8 for off-by-default opt-in lists and decision 11 for an audit entry on each change. Decision 8 puts a list on each namespace and each token. Main has the namespace list on a legacy route. The new tasks of this change move it into the settings resource. The token list is in `ip-allowlists-token-lists`. Together the two changes do not narrow the spec.
- Conflict: none.

**ADR 403: IP allowlists hold for every credential and for break-glass, and the bootstrap token skips "require MFA"** (owner-tagged (all decisions)).

- Decisions that apply: 1, 2, 3, 4, 5 (current).
- Changes: ADR 55 decision 8. Extends: ADR 70 decision 24. Changed by: -. Current rule: this ADR.
- Quote (decision 1): "A request must pass each list that is on and that applies to it."
- Quote (decision 2): "When the feature is on, the lists apply to every credential of a principal."
- Quote (decision 3): "The way out of such a lockout is the host recovery of ADR 245, or a break-glass person inside the list."
- Quote (decision 2, as amended): "They also include a SCIM token, a job token, a runner token and the bootstrap admin token."
- Quote (decision 5, as amended): "The exemption is from "require MFA" only. The IP allowlists apply to the bootstrap admin token (decision 2)."
- Effect: The ADR 55 decision 8 quote above names console sign-in and access tokens only. ADR 403 widens it to every credential: sessions, access, exchanged, SCIM, job and runner tokens, and the bootstrap admin token. On main, only the installation list runs before authentication ((read only) `pkg/dustpan/ipallow.go:480`), so it holds for each credential. The namespace lists run after authentication, in the authorizer gate ((read only) `pkg/dustpan/area_ipallow.go:214` and `:235`). That gate exempts the bootstrap admin token by default ((read only) `pkg/ipallow/gate.go:244`, flag `--ip-allowlists-include-bootstrap`). Task 2.5 of `ip-allowlists-namespace-key` removes the flag and the exemption. Break-glass accounts get no exemption from the installation list. The guide says each of these facts (task 1.1).
- Conflict: none.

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

## Open questions

Open questions: none. The questions of the earlier parts are answered in their own changes. This part has none of its own.

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
