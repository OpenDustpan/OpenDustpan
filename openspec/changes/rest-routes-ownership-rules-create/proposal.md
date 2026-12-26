---
version: 11
---

Issue: #1238, #1240.

## Why

**Persona: namespace administrator.** A namespace administrator manages who must approve a change of each area of code. Today the administrator cannot read or write ownership rules through the API, and a pipeline cannot create a rule with an access token because each token write answers 403. This change gives the administrator list, read, put and delete routes with safe concurrency. It lets automation create a rule and tighten a rule in `evaluate` mode. A weakening change and each change or delete of a rule in `enforce` mode still need a fresh authentication.

The user path this change must make work:

1. **Docs page.** Read the ownership rules guide and list the rules of the namespace.
2. **API.** Read one rule, edit it and put it back with If-Match; retry after a 409 with a fresh read.
3. **API.** Create a rule, or tighten a rule in `evaluate` mode, from a pipeline with an access token. Sign in as a person for a weakening change, for each change or delete of a rule in `enforce` mode, and for a save that adds or changes an `auto` entry.
4. **Console.** Check the audit entry for each write.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Put with a stale If-Match fails. | 409 with code gate.version-conflict. The rule is unchanged. Send the list again, merge the change and send the put with the new ETag. | `GET /api/dustpan/v1/namespaces/{namespace}/ownership-rules` |
| Weakening write with an access token fails. | 403 with code mfa.fresh-step-required. The rule is unchanged. Sign in again as a person and repeat the write within the fresh window. | `opendustpan status` |
| Change of a rule in `enforce` mode with an access token fails, also when the change tightens the rule. | 403 with code mfa.fresh-step-required. The rule is unchanged. Sign in again as a person and repeat the change within the fresh window. | `opendustpan status` |
| Save of an `auto` entry with no fresh authentication fails. | 403 with code mfa.fresh-step-required. The rule is unchanged. Sign in again as a person and repeat the save within the fresh window. | `opendustpan status` |
| Save of an entry with no `result` fails. | 422 with code gate.invalid. The answer names the entry index. Add `result` with `auto` or `never`. | `GET /api/dustpan/v1/namespaces/{namespace}/ownership-rules` |
| Save of a `when` with more than 20 entries fails. | 422 with code gate.invalid: "when has 21 entries; the limit is 20". The rule is unchanged. Send at most 20 entries. | `GET /api/dustpan/v1/namespaces/{namespace}/ownership-rules` |
| Read of an unknown rule ID fails. | 404 with code not-found. Nothing changes. List the scope and use an ID from the list. | `GET /api/dustpan/v1/namespaces/{namespace}/ownership-rules` |

Evidence for the claims above:

- No REST route reads or writes ownership rules today. Proof: Issue #1238: The gate package stores ownership rules (ADR 225 decision 9). No REST route reads or writes them.
- Access-token writes to gate configuration answer 403 with a plain message and no fresh-step code. Proof: Issue #1240: Every write to approval rules and approval defaults with an access token answers `403` with a plain message. It has no `mfa.fresh-step-required` code.
- The error code mfa.fresh-step-required exists in the catalog. Proof: internal/errcode/catalog_mfa.go:15
- The error code gate.invalid exists in the catalog. Proof: internal/errcode/catalog_gate.go:22

## What Changes

- New route GET /api/dustpan/v1/namespaces/{namespace}/ownership-rules for list, with pages through `pageSize` and `pageToken` (default and maximum 256, the most rules that a scope holds) and `nextPageToken` in the answer, action namespace:read-gates on the namespace (the existing action)
- New route GET /api/dustpan/v1/namespaces/{namespace}/ownership-rules/{id} for read with ETag, action namespace:read-gates on the namespace (the existing action)
- New routes PUT and DELETE /api/dustpan/v1/namespaces/{namespace}/ownership-rules/{id} with If-Match, 409 gate.version-conflict on a stale match (ADR 355), 428 on a missing one and action namespace:manage-gates on the namespace (the existing action)
- New routes for list, read, put and delete at collection scope, GET and PUT and DELETE /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/ownership-rules[/{id}], with namespace:read-gates and namespace:manage-gates on the collection
- New routes for list, read, put and delete at unit scope, GET and PUT and DELETE /api/dustpan/v1/namespaces/{namespace}/units/by-name/{tool}/{name}/ownership-rules[/{id}], with namespace:read-gates and namespace:manage-gates on the unit
- `when` of an ownership rule is an ordered list of entries with `if` and `result` (ADR 409 decision 6). The save refuses an entry with no `result` with 422 gate.invalid, stores no rule and writes an audit entry of the refusal with the rule ID, the entry index and the cause.
- The save refuses a `when` of more than 20 entries, a `when` that is not a list of entries and a `result` that is not `auto` or `never` with 422 gate.invalid. It stores no rule and writes an audit entry of the refusal (ADR 410 decision 2).
- A save that adds or changes an `auto` entry needs the manage action and a fresh authentication. A save changes an `auto` entry also when it changes the index of that entry or changes an entry before it. One example is a reorder that moves an `auto` entry above a `never` entry. Another example is a delete or a narrower `if` of a `never` entry before an `auto` entry. Without a fresh authentication it answers 403 mfa.fresh-step-required. The audit entry of the save names the `auto` entry (ADR 409 decision 7).
- A change or a delete of an ownership rule in `enforce` mode needs a fresh authentication, also when the change tightens the rule (ADR 230 decision 2). A rule is in `enforce` mode for this check when its stored mode or the mode of the request body is `enforce`. ADR 410 decision 4 confirms this reading. With an access token it answers 403 mfa.fresh-step-required, stores nothing and writes an audit entry of the refusal. A create and a change of a rule that stays in `evaluate` mode keep the weakens rule. So an access token can create a rule in `enforce` mode (ADR 230 decision 2, ADR 410 decision 5). The docs page states the effect.
- One definition of a weakening change of an ownership rule, with 403 mfa.fresh-step-required for an access token. The existing routes of the approval rules and the approval defaults already need a fresh authentication for each write (ADR 230 decision 2), so they refuse each weakening write and do not change.
- Each fresh authentication of this change is needed only when the installation setting `freshAuthEnabled` is on (ADR 385).
- The same routes at the installation (ADR 230 decision 4)
- User documentation page for the new routes in the same pull request
- Route tests, service tests and an e2e step that drives each route first

Out of scope:

- Approval rule and approval default routes: they already need a fresh authentication for each write
- Gate evaluation and decision records, which add-ownership-rules-conditional-auto provides. It also gives `never` for a stored entry with no `result`, as a second layer.
- CLI and provider releases that use the new routes
- Collection update route, shipped as a separate change of the ADR 270 decision 5 order

Depends on:

- add-named-path-sets-paths

## Usability

Where the path still costs the person time or surprises them:

- The namespace administrator must find the correct scope path for a rule; the docs page shows one copyable example for each scope.
- A stale 409 surprises a pipeline; the error names the read command that gives the new ETag.
- A weaken refusal with an access token surprises automation; the error names the fresh sign-in path.
- A pipeline cannot change a rule in `enforce` mode with an access token, also to tighten it. The docs page says this, and the error names the fresh sign-in path.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Issuer settings type exposes ETag computation (`pkg/profile/issuer_settings.go:86`)
- Stable error code mfa.fresh-step-required exists in catalog (`internal/errcode/catalog_mfa.go:15`)
- Stable error code gate.invalid exists in catalog (`internal/errcode/catalog_gate.go:22`)
- `when` of an ownership rule is one string (`pkg/gate/rules.go:347`)
- Access test enforces that routes without actions are classified (`pkg/access/access_test.go:484`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 225: Approval rules, approval defaults and ownership rules** (owner-tagged: decision 2, 5, 9).

- Decisions that apply: 2 (current), 5 (current), 9 (changed).
- Changed by: ADR 286 changes; ADR 299 changes decisions 1, 7 and 12; ADR 385 changes decision 5; ADR 409 changes decision 9. Chain to the end: ADR 286, ADR 299, ADR 385, ADR 409.
- Current rule: this ADR, with ADR 286, 299, 385 and ADR 409.
- Quote: "Ownership rules (owner). An ownership rule is stored in the server and configured through the API."
- Quote: "Sources of requirements (owner, 2026-10-18). A requirement comes from one of three sources: a gate whose outcome names an approval rule (ADR 224 decision 14), an approval default (decision 4), or an ownership rule in `enforce` mode that applies (decision 9)."
- Effect: The routes expose the stored ownership rule of decision 9 as a requirement source of decision 2. Approval of a change that holds a destroy still needs a fresh authentication under decision 5. No words of an owner-tagged decision change.
- Conflict: none.

**ADR 409: The ref of a plan, one namespace for each view, ownership rule entries, server-made grants, upgrade offers and drafts** (owner-tagged: decisions 6, 7).

- Decisions that apply: 6 (current), 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "refuse an entry with no `result` at save."
- Quote: "the existing action that manages the rule, plus a fresh authentication when the save adds or changes an `auto` entry; an audit entry names it."
- Effect: The save refuses an entry with no `result` and audits the refusal. A save that adds or changes an `auto` entry needs a fresh authentication, and its audit entry names the entry.
- Conflict: none.

**ADR 410: Ownership rules: no match, entry limit, source kind and enforce-mode authentication** (owner-tagged: decisions 1, 2, 3, 4, 5).

- Decisions that apply: 2 (current), 4 (current), 5 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The save refuses a rule with more than 20 entries."
- Quote: "A change of an ownership rule needs a fresh authentication when its stored mode or its new mode is `enforce`."
- Quote: "A create is not a change of a stored rule. An access token can create an ownership rule in `enforce` mode."
- Effect: The save refuses a `when` of more than 20 entries with 422 gate.invalid and audits the refusal. A change where the stored or the new mode is `enforce` needs a fresh authentication. A create in `enforce` mode with an access token is saved, and the docs page states the effect.
- Conflict: none.

**ADR 230: Gate configuration: actions, routes, errors and audit entries** (owner-tagged: decision 1).

- Decisions that apply: 2 (current), 4 (current).
- Changed by: ADR 268 changes decision 3; ADR 286 changes; ADR 299 changes decisions 1, 2, 3 and 7; ADR 335 extends decision 4; ADR 355 changes decision 3; ADR 355 changes decision 4. Chain to the end: ADR 268, ADR 286, ADR 299, ADR 335, ADR 355.
- Current rule: this ADR, with ADR 268, 286, 299, 335, 355.
- Quote: "| `GET {scope}/ownership-rules`, `GET`, `PUT`, `DELETE {scope}/ownership-rules/{id}` | read, manage |"
- Quote: "| `gate.ErrInvalid` | 422 | `gate.invalid` |"
- Quote: "A change or a delete of a gate in `enforce` mode, of an ownership rule in `enforce` mode, of an access limit, of an approval rule, of a path set or of an approval default needs a fresh authentication (ADR 227)."
- Effect: The routes use the existing actions namespace:read-gates and namespace:manage-gates, and a refused entry answers 422 gate.invalid. Each change or delete of an ownership rule in `enforce` mode needs a fresh authentication, also a change that tightens the rule. ADR 299 changes decision 2 only for the signature carry-over setting, so this sentence stays. The decision names no create, so a create keeps the weakens rule.
- Conflict: none.

**ADR 210: The tool-neutral API: one prefix, resource paths, action names, versions and a style guide** (owner-tagged: decision 6).

- Decisions that apply: 3 (extended), 6 (current), 10 (current).
- Changed by: ADR 247 extends decision 3; ADR 286 changes. Chain to the end: ADR 247, ADR 286.
- Current rule: this ADR, with ADR 247, 286.
- Quote: "Resource-oriented paths. A path names a collection or a resource in it."
- Quote: "**Every mutating route takes an `Idempotency-Key` (owner decision 2026-10-18).**"
- Effect: The routes use resource paths under the namespace, use ETag with If-Match, follow the JSON style guide and take Idempotency-Key on writes (task 2.6). The other gate routes ignore the header until a separate change adds it.
- Conflict: none.

**ADR 227: One fresh-authentication window** (not owner-tagged).

- Decisions that apply: 6 (extended).
- Changed by: ADR 301 extends decision 1; ADR 320 extends decision 1; ADR 339 extends decision 6; ADR 354 extends. Chain to the end: ADR 301, ADR 320, ADR 339, ADR 354, ADR 332.
- Current rule: this ADR, with ADR 301, 320, 339, 354.
- Quote: "Errors. A step with no fresh authentication answers `403` with the error code `mfa.fresh-step-required` and changes nothing (ADR 212 decision 3)."
- Quote: "An access token never gives a fresh authentication."
- Effect: A weakening write, and a change or delete of a rule in `enforce` mode, with an access token fail closed with the stable code and change nothing. An access token never gives a fresh authentication.
- Conflict: none.

**ADR 212: The planner role, SMTP settings, fresh MFA for weaker settings and approvals, trusted proxies, restore audit entries, the branding preset and one settings API** (owner-tagged: decision 3).

- Decisions that apply: 3 (changed).
- Changed by: ADR 227 changes decision 3; ADR 232 changes decision 6; ADR 235 changes decision 6; ADR 301 extends decision 2; ADR 365 changes decision 5. Chain to the end: ADR 227, ADR 232, ADR 235, ADR 301, ADR 365, ADR 320, ADR 339, ADR 354, ADR 288, ADR 332.
- Current rule: this ADR, with ADR 227, 232, 235, 301, 365.
- Quote: "Fresh MFA for a change that reduces security, and for approvals."
- Effect: A change that reduces security needs a fresh authentication. The weakens function applies this rule to gate-configuration writes; the token rule comes from ADR 227 decision 6.
- Conflict: none.

**ADR 270: Manage OpenDustpan as code with a CLI and two providers** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 5 (current), 7 (current), 8 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Ownership rules are managed as code through the providers."
- Quote: "**The order of work is the CLI, then the OpenTofu provider, then the Pulumi provider.**"
- Effect: The routes are the ownership-rule route step of the owner-ordered sequence in decision 5. They let the CLI and providers manage ownership rules as code with access tokens, ETag preconditions and no adopt on create under decisions 3, 7 and 8.
- Conflict: none.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 315 extends. Chain to the end: ADR 315.
- Current rule: this ADR, with ADR 315.
- Quote: "Docs in the same pull request. A pull request that adds or changes a feature that a person or a client can see adds or changes its page in the user documentation."
- Effect: The pull request adds the user documentation page for the new routes in the same pull request.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Can an access token create an ownership rule in `enforce` mode? Yes, as ADR 230 decision 2 is written. A create is not a change of a stored rule. Such a rule can block each merge of the units that it covers, and the docs page states this effect (ADR 410 decision 5, owner, 2026-12-05).
- Does a change from `evaluate` to `enforce` need a fresh authentication? Yes. The rule is in `enforce` mode for the check when its stored mode or its new mode is `enforce`. With an access token the server answers 403 mfa.fresh-step-required (ADR 410 decision 4, owner, 2026-12-05).
- Which actions do the routes use? The existing namespace:read-gates and namespace:manage-gates of ADR 230 decision 2. The earlier draft named actions that do not exist.
- What does the save do with an entry with no `result`? It refuses it with 422 gate.invalid and writes an audit entry of the refusal (ADR 409 decision 6, owner, 2026-12-05).
- What does the save do with a `when` of more than 20 entries? It refuses it with 422 gate.invalid and writes an audit entry of the refusal (ADR 410 decision 2, owner, 2026-12-05). It refuses a `when` that is not a list in the same way.
- What does an evaluation error do? It stops at that entry with `never`, and the server records the error (ADR 409 decision 6, owner, 2026-12-05). add-ownership-rules-conditional-auto does the evaluation. This change only stores the entries.
- Who can save an `auto` entry? The existing manage action, plus a fresh authentication when the save adds or changes an `auto` entry. An audit entry names it (ADR 409 decision 7, owner, 2026-12-05).

- Do ownership rules need REST routes? ADR 225 decision 9 says an ownership rule is stored in the server and configured through the API, and ADR 270 decision 3 says providers manage it as code; the routes are required.
- What concurrency and list shape do the routes use? ADR 210 decisions 3 and 10 plus ADR 270 decision 8: resource paths, ETag with If-Match for updates, 409 gate.version-conflict on a stale match (ADR 355 changes ADR 230 decisions 3 and 4) and 428 on a missing one. A put with no If-Match stores a new rule only.
- When does a gate-configuration write work with an access token? ADR 212 decision 3 needs a fresh authentication for a weaker change; ADR 227 decision 6 gives the 403 code and says an access token never gives it. ADR 230 decision 2 needs a fresh authentication for each change or delete of an ownership rule in `enforce` mode, also a tightening change. So an access token works only for a create, or a change of a rule in `evaluate` mode, that does not weaken security and adds or changes no `auto` entry.
- How does this change meet the owner order of ADR 270 decision 5? This change ships the ownership rule routes, with the create-only write that the other gate routes have; a separate change ships the collection update route.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
