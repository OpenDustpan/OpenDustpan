---
version: 9
---

Issue: #902.

## Why

**Persona: namespace administrator.** A namespace administrator names owners for units and paths, so a change needs owner approval. The administrator allows an apply with no owner approval only when an entry of the rule's `when` list matches the source of the operation.

The user path this change must make work:

1. **API.** Create ownership rules and named path sets for units and paths through the routes of the depended changes. The `when` of a rule is an ordered list of entries, each with `if` and `result`.
2. **API.** Start a plan from a push, a schedule, a trigger or the API, and read the decision record: the matched entry, the result and autoApply.
3. **Console.** Approve as an owner when required, or let a scheduled plan that matches an `auto` entry apply with no owner approval.
4. **Docs page.** Follow the docs page to set owners and the `when` entries.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Apply without the owner approval waits in approval wait. | The job stays in approval wait. Read the gates of the unit to see the matched rule, the matched entry and the owners. | `GET /api/dustpan/v1/namespaces/{namespace}/units/by-name/{tool}/{name}/gates` |
| A warn on the plan stops automatic apply. | The change stays in approval wait and the record shows autoApply false. Get the owner approval. | `GET /api/dustpan/v1/namespaces/{namespace}/units/by-name/{tool}/{name}/gates` |
| An entry could not be evaluated. | The rule gives `never`, and the record names the entry index and the cause. Get the owner approval, or fix the entry. | `GET /api/dustpan/v1/namespaces/{namespace}/units/by-name/{tool}/{name}/gates` |
| Save of an ownership rule with a bad entry fails. | The save fails with 422 gate.invalid and names the entry index and the field. | `GET /api/dustpan/v1/namespaces/{namespace}/ownership-rules` |

Evidence for the claims above:

- Ownership matching, conditional automatic apply and autoApply in the decision record are the scope of this item. Proof: Issue #902 scope: matching on units and named path sets; a condition on the facts of change.planned; the autoApply result in the decision record.
- The gate package names the change.planned decision point and stores autoApply in the record. Proof: pkg/gate/gate.go:180 PointChangePlanned DecisionPoint = "change.planned"; pkg/gate/record.go:173 AutoApply bool.
- The gate facts already have the source kind of a change. Proof: pkg/gate/facts.go:329 Kind SourceKind `json:"kind"`.
- On main, `when` of an ownership rule is one string. Proof: pkg/gate/rules.go:347 When string.

## What Changes

- `when` of an ownership rule becomes an ordered list of entries, at most 20 (ADR 410 decision 2). The save refuses more, and a stored rule above the limit gives `never`. Each entry has an `if` Cedar condition and a `result` of `auto` or `never`. There is no `unless` field and no `operationSource` fact.
- Evaluation in order at change.planned: the first entry whose `if` is true gives the result. No match, or an empty `when`, gives `never` (ADR 410 decision 1).
- An evaluation error, a timeout or an unknown value stops at that entry with `never`. The server records the error and never goes to the next entry.
- A stored rule that does not decode, or a stored entry with no `result`, gives `never` with no evaluation. This is a second layer after the refusal at save.
- `source.kind` comes from the stored job source through a fixed table, with the new value `trigger` (ADR 410 decision 3). An empty or unknown kind, or an unread fact group that the source needs, gives `never` for each rule. A request never sets the kind.
- `auto` excuses only the requirement of its own rule. A warn still blocks automatic apply.
- Decision-record fields: the rule, the matched path set, the index of the matched entry or the failed entry and its cause, the result and autoApply. The apply recheck only adds requirements.
- Docs page for ownership rules and conditional automatic apply

Out of scope:

- IaC provider resources for ownership rules
- Review modes, mirrored approvals and plan comments
- Trigger setup, which #901 provides
- The route shapes, the refusals at save, the fresh authentication for an `auto` entry, the limits and the audit entries of a save, which rest-routes-ownership-rules-create and add-named-path-sets-paths provide
- Multi-requirement counting, which several-approval-requirements-one-change provides
- A change of the built-in gate of drift remediation. A scheduled apply still waits at that gate unless an installation administrator switches it to `evaluate`.

Depends on:

- rest-routes-ownership-rules-create
- add-named-path-sets-paths
- several-approval-requirements-one-change

Builds on (not a change):

- #899
- #901

## Usability

Where the path still costs the person time or surprises them:

- A broad pattern adds surprise approvals. The record names the rule, the matched path set and the matched entry.
- The first matching entry wins. A broad `auto` entry must come after each `never` entry that it must not hide. The docs page says this.
- Automatic apply is clear, because the record shows the matched entry index and any warn.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The gate package defines the change.planned decision point. (`pkg/gate/gate.go:180`)
- The decision record stores the autoApply result. (`pkg/gate/record.go:173`)
- The source facts have the kind of the source. (`pkg/gate/facts.go:329`)
- `when` of an ownership rule is one string. (`pkg/gate/rules.go:347`)
- The store keeps `when` as a JSON string. (`internal/store/gatestore/codec.go:45`)
- The job stores its source kind: api, agent, self-service, forge, schedule or trigger. (`pkg/job/source.go:47 (func ParseSourceKind)`)
- The record fixture uses the change.planned schema. (`pkg/gate/testdata/record.json:3`)
- The facts fixture uses the change.planned schema. (`pkg/gate/testdata/facts.json:85`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 315 extends. Chain to the end: ADR 315.
- Current rule: this ADR, with ADR 315.
- Quote: "A pull request that adds or changes a feature that a person or a client can see adds or changes its page in the user documentation."
- Effect: The change ships its docs page in the same pull request.
- Conflict: none.

**ADR 225: Approval rules, approval defaults and ownership rules** (owner-tagged: decision 2, 9).

- Decisions that apply: 2 (current), 9 (changed).
- Changed by: ADR 286 changes; ADR 299 changes decisions 1, 7 and 12; ADR 385 changes decision 5; ADR 409 changes decision 9. Chain to the end: ADR 286, ADR 299, ADR 385, ADR 409.
- Current rule: this ADR, with ADR 286, 299, 385 and ADR 409.
- Quote: "An ownership rule needs no gate."
- Quote: "An ownership rule is stored in the server and configured through the API."
- Effect: Ownership rules in enforce mode add requirements. `when` becomes the ordered list of entries of ADR 409 decision 6. Each `if` keeps the Cedar schema and the type check at save of decision 9.
- Conflict: none.

**ADR 409: The ref of a plan, one namespace for each view, ownership rule entries, server-made grants, upgrade offers and drafts** (owner-tagged: decisions 6, 7).

- Decisions that apply: 6 (current), 7 (current).
- Changed by: ADR 410 extends decision 6. Chain to the end: ADR 410.
- Current rule: this ADR, with ADR 410.
- Quote: "use the existing `when`, with no `unless` field."
- Quote: "refuse an entry with no `result` at save."
- Quote: "an evaluation error stops at that entry with `never` and is recorded; never the next entry."
- Quote: "the existing action that manages the rule, plus a fresh authentication when the save adds or changes an `auto` entry; an audit entry names it."
- Quote: "Examples are the limit of 20 entries, the no-match result and the source kind table."
- Effect: The change drops `unless` and `operationSource`. The evaluation stops at an entry that fails, with `never`, and records the error. The save rules of decisions 6 and 7 are in rest-routes-ownership-rules-create. This change adds the second layer at evaluation. ADR 409 does not decide the no-match result, the limit of 20 entries and the source kind table. ADR 410 decides them.
- Conflict: none.

**ADR 410: Ownership rules: no match, entry limit, source kind and enforce-mode authentication** (owner-tagged: decisions 1, 2, 3, 4, 5).

- Decisions that apply: 1 (current), 2 (current), 3 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "When no entry of `when` matches, the result of the rule is `never`."
- Quote: "The `when` of one ownership rule holds at most 20 entries."
- Quote: "The values are `api`, `agent`, `self-service`, `forge`, `schedule` and the new value `trigger`."
- Effect: No match gives `never`. A stored rule with more than 20 entries gives `never`. The fixed table sets `source.kind`, with `trigger`.
- Conflict: none.

**ADR 229: Decision records, the simulate route and starter packs** (owner-tagged: decision 3).

- Decisions that apply: 3 (current).
- Changed by: ADR 286 changes. Chain to the end: ADR 286.
- Current rule: this ADR, with ADR 286.
- Quote: "**A warn blocks auto-apply (owner).**"
- Effect: An `auto` entry does not excuse a warn. autoApply stays false.
- Conflict: none.

**ADR 230: Gate configuration: actions, routes, errors and audit entries** (owner-tagged: decision 1).

- Decisions that apply: 1 (current), 6 (current).
- Changed by: ADR 268 changes decision 3; ADR 286 changes; ADR 335 extends decision 4; ADR 355 changes decision 3; ADR 355 changes decision 4. Chain to the end: ADR 268, ADR 286, ADR 335, ADR 355.
- Current rule: this ADR, with ADR 268, 286, 335, 355.
- Quote: "Gates, access limits, approval rules, approval defaults, ownership rules, path sets and the signature carry-over setting are stored in the server."
- Quote: "A scope holds at most 256 gates, 64 access limits, 64 approval rules, 256 ownership rules and 64 path sets."
- Effect: Rules stay stored in the server with the limits. Routes come from the depended changes.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- What is the result of a rule when no entry of `when` matches, or `when` is empty? `never`. The requirement of the rule stays (ADR 410 decision 1, owner, 2026-12-05). benchmark: GitLab CI `rules:` does not add the job when no rule matches.
- How many entries can the `when` of one rule hold? At most 20. The save refuses more. A stored rule above the limit gives `never` at evaluation (ADR 410 decision 2, owner, 2026-12-05).
- Which values can `source.kind` have, and where does the value come from? A fixed table in code from the stored job source: api, agent, self-service, forge, schedule and the new value `trigger`. An empty or unknown kind gives `never`. A request never sets it (ADR 410 decision 3, owner, 2026-12-05).
- Does an ownership rule carry its own `unless` body? No. ADR 409 decision 6 (owner, 2026-12-05): `when` is an ordered list of entries with `if` and `result`, with no `unless` field. RFC 141 option 1.
- Which fact names the operation source? The existing `source.kind`. No `operationSource`: two facts for one source can disagree (RFC 141 proposal item 8). The values of `source.kind` are in ADR 410 decision 3.
- What does the save do with an entry with no `result`? It refuses it (ADR 409 decision 6, owner, 2026-12-05). rest-routes-ownership-rules-create does the refusal and its audit entry. This change gives `never` for such a stored entry as a second layer.
- What does an evaluation error do? It stops at that entry with `never`, and the server records the error. It never goes to the next entry (ADR 409 decision 6, owner, 2026-12-05).
- Who can save an `auto` entry? The existing action that manages the rule, plus a fresh authentication when the save adds or changes an `auto` entry, with an audit entry (ADR 409 decision 7, owner, 2026-12-05). rest-routes-ownership-rules-create does it.
- Where do ownership rules live and how do they add requirements? ADR 225 decisions 2 and 9: a rule in enforce mode adds one requirement with no gate. ADR 230 decision 1 keeps them in the server.
- What does `auto` excuse? Only the requirement of its own rule. Other rules, approval defaults, gate outcomes, a warn and the built-in gate of drift remediation still apply.
- How do count and fresh authentication interact? ADR 225 decisions 5 and 9 stay: count and freshAuthSeconds apply, and a destroy needs fresh authentication.
- Does a rule saved after the plan change the approval set? The apply recheck adds requirements and removes none.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
