---
version: 12
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A site administrator opts one namespace in to an allowlist and wants the list to be a stored setting of that namespace, so that the settings API, the audit log and the lock all treat it the same way as every other setting (ADR 212 decision 7).

The user path this part must make work:

1. **API.** `PATCH /api/dustpan/v1/namespaces/{namespace}/settings` with the key `ipAllowlist.namespace` sets the list of the namespace.
2. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/settings` shows the effective value and its source.
3. **Console.** Sign in from an allowed and from a denied address of that namespace.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Save of a list with an entry that is not a valid CIDR or address. | 400 with error code ip-allowlist.invalid-cidr that names the bad entry. | `GET /api/dustpan/v1/settings` |
| Save of a list that is longer than the stored value can hold. | 400 that names the limit that failed: 64 entries or 4096 bytes. | `GET /api/dustpan/v1/settings` |
| Widen of a list without a fresh step when the installation requires it. | 403 with error code mfa.fresh-step-required. | `GET /api/dustpan/v1/settings` |
| The bootstrap admin token calls a namespace route from an address outside the list of that namespace. | 403 with error code access.ip-not-allowed. | `GET /api/dustpan/v1/namespaces/{namespace}/settings` from an allowed address |

## What Changes

- Open in this part: the key `ipAllowlist.namespace` of the namespace settings resource, the port `ipallow.Store` that reads the list from the settings row, the removal of the column `namespaces.ip_allowlist` from both baselines, and the removal of the legacy route and of `SetNamespaceList`.
- The generated files (API description, clients, `sqlc`, error catalog) change in this part with their generators.
- The bootstrap admin token loses its default exemption from the namespace lists (ADR 403 decision 2). The option `--ip-allowlists-include-bootstrap` and the server option `WithIPAllowlistsIncludeBootstrap` go. No tag shipped them, so there is no compatibility shim.
- A test proves that a runner token and a job token from a denied address get the same refusal on a namespace route.
- A test proves that a write of the key `ipAllowlist.namespace` runs no count of working break-glass accounts (ADR 403 decision 4). The test moved here from the change `break-glass-floor-other-writes`, because this change adds the key (lead, 2026-12-06).

Out of scope: the view, the docs page, the e2e step, the lock entry, the own list of an access token.

Depends on:

- ip-allowlists
- ip-allowlists-list-limit

## Usability

- The legacy route goes before the console moves. The follow-up issue in `OpenDustpan/console` lists the screen that uses it, and it merges before the next server tag.

## What main lacks

- No setting key for a namespace list. Proof: `rg -n 'ipAllowlist\.' pkg internal --glob '*.go' --glob '!*_test.go'` prints only (read only) `pkg/ipallow/settings.go`, lines 13 and 16.
- The namespace list lives in the column `namespaces.ip_allowlist` (`internal/store/sqlite/migrations/0168_baseline.sql:23`, `internal/store/postgres/migrations/0168_baseline.sql:900`), not in the settings table (`internal/store/sqlite/migrations/0168_baseline.sql:1565`).
- The gate exempts the bootstrap admin token from the namespace lists unless `--ip-allowlists-include-bootstrap` is set. Proof: `pkg/ipallow/gate.go:244` (`bootstrapExempt`) and the test `TestGateBootstrapExemption` (`pkg/ipallow/gate_test.go:360`).
- No test sends a runner token or a job token from a denied address to a namespace route. Proof: task 1.3 gives the `rg` command; it prints nothing.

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
- Effect: The ADR 55 decision 8 quote above names console sign-in and access tokens only. ADR 403 widens it to every credential: sessions, access, exchanged, SCIM, job and runner tokens, and the bootstrap admin token. On main, only the installation list runs before authentication ((read only) `pkg/dustpan/ipallow.go:480`), so it holds for each credential. The namespace lists run after authentication, in the authorizer gate (`pkg/dustpan/area_ipallow.go:214` and `:235`). That gate exempts the bootstrap admin token by default (`pkg/ipallow/gate.go:244`, flag `--ip-allowlists-include-bootstrap`). Task 2.5 of this change removes the flag and the exemption. Break-glass accounts get no exemption from the installation list. The namespace list and its key follow the same rule: any deny wins.
- Conflict: none. Main differs from decision 2, because the gate exempts the bootstrap admin token from the namespace lists by default. Task 2.5 removes the exemption and the flag, so the change follows the words of decision 2 quoted above. No ADR names the flag or the exemption: `rg -n 'include-bootstrap|bootstrapExempt' docs/adr` finds nothing.

**ADR 212: The planner role, SMTP settings, fresh MFA for weaker settings and approvals, trusted proxies, restore audit entries, the branding preset and one settings API** (not owner-tagged as a whole). Decision 7 carries "(owner decision 2026-10-18)".

- Decisions that apply: 3 (changed), 7 (current, owner), 8 (current).
- Changed by: ADR 227 changes decision 3; ADR 232 changes decision 6; ADR 235 changes decision 6; ADR 301 extends decision 2; ADR 365 changes decision 5; ADR 373 extends decision 1; ADR 385 changes decision 3. Chain to the end: ADR 227, ADR 232, ADR 235, ADR 301, ADR 365, ADR 373, ADR 385. ADR 385 is owner-tagged (owner, 2026-11-15).
- Current rule: this ADR, with ADR 227, 232, 235, 301, 365, 373, 385.
- Quote (decision 7, `docs/adr/0212-planner-role-smtp-settings-fresh-mfa-proxies-restore-audit-and-branding.md:256`): "`/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`. A view answers the keys of its group, with the same revision, `ETag`, `PATCH` and lock rules. A view adds no setting and no rule of its own. A change through a view is a change of the resource."
- Quote (decision 7): "The actions are `installation:read-settings` and `installation:manage-settings` on `@server`, and `namespace:read-settings` and `namespace:manage-settings` on the namespace." Main names the installation actions `server:read-settings` and `server:manage-settings` ((read only) `pkg/identity/identity.go`, lines 257 and 271).
- Quote (decision 3): "A change of an installation setting or of a namespace setting through the API needs a fresh MFA step when it makes the installation or the namespace less secure. When one key of a `PATCH` reduces security, the whole `PATCH` needs the step."
- Quote (decision 3 list): "IP allowlists from on to off,".
- Quote (ADR 385 decision 3): "An access token never gives one. The refusal is `403` with `mfa.fresh-step-required`." Quote (ADR 385 decision 2): "When the setting is off, the server asks a person for no fresh authentication." Main has the setting `freshAuthEnabled` ((read only) `pkg/setting/setting.go`, line 371, default off, read at (read only) `internal/api/server/settings.go`, line 570), so the fresh step on main is on only when an administrator sets the setting to on.
- Effect: The namespace list becomes a key of the namespace settings resource, and the view only groups it. The key declares `ReducesSecurity` (the same hook as `listReducesSecurity`, which is in (read only) `pkg/ipallow/settings.go` at line 47), so only a change that widens or clears the list needs a fresh step. Main today needs a step for every `PUT` and `DELETE` only while `freshAuthEnabled` is on. The ADR settles this for settings, so it is not an open question.
- Conflict: none. Owner-tagged decision 7 is followed by its words.

**ADR 216: Namespace administration and operator scope: where each installation action goes (owner)** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current).
- Changed by: ADR 273 changes decision 8. Chain to the end: ADR 273, ADR 286.
- Current rule: this ADR, with ADR 273.
- Quote: "Operator actions keep the area `installation:`."
- Effect: The action names follow the map of decision 3. Main names the operator settings actions with the area `server:` ((read only) `pkg/identity/identity.go`, lines 257 and 271). This change adds no operator action name.
- Conflict: none.

**ADR 210: The tool-neutral API: one prefix, resource paths, action names, versions and a style guide** (not owner-tagged).

- Decisions that apply: the path table at `docs/adr/0210-the-tool-neutral-api-prefix-paths-actions-versions-and-style.md:292`.
- Changed by and current rule: the row of ADR 210 in `docs/adr/INDEX.md`.
- Quote: "`/api/server/session-policy`, `/api/server/token-policy`, `/api/server/namespaces/{namespace}/ip-allowlist` | views of the settings resource (ADR 212 decision 7)".
- Effect: The legacy route `/api/server/namespaces/{namespace}/ip-allowlist` is replaced by the view. Task 4.3 removes it and names the console follow-up.
- Conflict: none.

## Open questions

Open questions: none. The questions that this part considered are answered: the namespace list is a key of the settings resource (ADR 212 decision 7 and the path table of ADR 210), narrowing needs no fresh step (ADR 212 decision 3), and the namespace scope holds no empty list (an empty value of a key means "no list"). The bootstrap admin token is in the namespace lists (ADR 403 decision 2, as amended), so the option that exempts it goes.

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
