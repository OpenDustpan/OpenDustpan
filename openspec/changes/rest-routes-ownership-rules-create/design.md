## Context

Ownership rules are stored gate data with no REST access today. The change adds thin REST routes over the gate package with ETag preconditions and one weakens check for the ownership rules.

## Decisions

1. **Ownership rule routes.** Add list, read, put and delete routes for ownership rules at the installation, namespace scope, collection scope and unit scope, each with its authorization action and object in the route table. A put carries ETag and honors If-Match; a stale match answers 409 gate.version-conflict (ADR 355) and changes nothing. A put with no If-Match stores a new rule only; an update or delete with no If-Match answers 428.
2. **One weaken rule.** Put one weakens function in the gate domain next to the rule types that maps each field of an ownership rule to weaken or tighten. A lower count, a longer or removed freshAuthSeconds, a move out of `enforce` mode and a delete weaken. Each change of the paths or of the approvers weakens too, because the server cannot prove the direction. The `when` entries follow decision 4. A create does not weaken. The service calls the function before it writes. The routes of the approval rules and the approval defaults need a fresh authentication for each write, so they do not call it. A write that weakens security needs a fresh authentication and fails with 403 mfa.fresh-step-required on an access token, a service principal without a fresh step or an agent. A create, or a change of a rule in `evaluate` mode, that does not weaken security works with a session or an access token, unless decision 4 or decision 5 applies.
5. **Fresh authentication for a rule in `enforce` mode (ADR 230 decision 2).** Each change or delete of an ownership rule in `enforce` mode needs a fresh authentication, also a change that tightens the rule. The rule is in `enforce` mode for this check when its stored mode or the mode of the request body is `enforce`. ADR 410 decision 4 confirms this reading. On an unknown or unreadable stored mode the check fails closed. With an access token, a service principal without a fresh step or an agent, the service answers 403 mfa.fresh-step-required, stores nothing and writes an audit entry of the refusal. The check runs in the service at the point of use, next to the weakens check. A create is not a change of a stored rule, so decision 2 applies to it. So an access token can create a rule in `enforce` mode (ADR 410 decision 5).

3. **Entries of `when` (owner, 2026-12-05).** `when` is an ordered list of entries, each with `if` and `result` (`auto` or `never`). The save refuses an entry with no `result` with 422 gate.invalid. It stores no rule and writes an audit entry of the refusal with the rule ID, the entry index and the cause. The save also refuses, in the same way, a `when` of more than 20 entries (ADR 410 decision 2), a `when` that is not a list of entries and a `result` that is not `auto` or `never`. These are the stored forms for which the evaluation of add-ownership-rules-conditional-auto gives `never` as a second layer.
4. **Fresh authentication for `auto` (owner, 2026-12-05).** A save that adds an `auto` entry, or changes an entry to `auto` or changes the `if` of an `auto` entry, needs the manage action and a fresh authentication. The check runs in the service at the point of use, next to the weakens check. The audit entry of the save names each such entry by index. A save changes an `auto` entry also when it changes the index of that entry or changes an entry before it. One example is a reorder that moves an `auto` entry above a `never` entry. Another example is a delete or a narrower `if` of a `never` entry before an `auto` entry. A save with no `auto` change needs no fresh authentication by this rule.

## Structure

No new tool and no new analyzer. The unexported ownership rule record keeps its constructor check in pkg/gate. The weakens function is a pure function on old and new rule values. The service reads the stored rule and writes with its version, so the check and the write see the same rule.

## Risks

- A weaken definition that misses a field lets a pipeline weaken a rule with an access token.
- A missing action on one route breaks the route policy check.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | Handler checks sign-in, authorization action on the scope object, ETag If-Match, JSON shape and size limit before it calls the service. | Send a stale If-Match, an unknown field and an oversize body directly at the handler; each is refused and the stored rule is unchanged. |
| service | Service holds the weakens check, the `enforce`-mode check and the fresh-authentication check at the point of use for each write, independent of the handler. | Call the service write with an access token that weakens the rule, and one that tightens a rule in `enforce` mode, while the handler check is bypassed; the service refuses each with 403 mfa.fresh-step-required. |
| port adapter | Store write runs in the namespace fence transaction with a version compare, and a replace also compares the stored rule with the rule that the service read, because a delete and a new create give version 1 again; a concurrent winner makes the loser fail with no partial write. | Race two puts with the same ETag directly at the port; one wins and the other gets a version conflict with no lost update. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant A as Namespace administrator
participant B as API
participant C as gate service
participant D as store
A->>B: GET ownership-rules
B->>C: list by scope
C->>D: read fenced rows
B->>A: items with ETag
A->>B: PUT rule with If-Match and Idempotency-Key
B->>C: weakens, enforce-mode and fresh-auth checks
C->>D: version compare and write
B->>A: rule with new ETag
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/gate]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| correctness | 409 within 500 ms with no state change | ms | PUT ownership rule with stale If-Match |
| correctness | 403 mfa.fresh-step-required within 500 ms with no state change | ms | weakening write, or change of a rule in `enforce` mode, with access token |
| availability | first page within 1000 ms for 100 rules | ms | list ownership rules page |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph client[untrusted client]
A[Namespace administrator or pipeline with access token]
end
subgraph server[server boundary]
B[API handler]
C[gate service]
D[store with fence]
end
A -->|HTTPS with If-Match and Idempotency-Key| B
B --> C
C --> D
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| server boundary | S | A caller forges or replays a write to relax or delete an ownership rule | boundary check | Handler rejects stale If-Match, unknown fields and oversize bodies before service call | Send stale If-Match and oversize glob set directly at handler; both refused with no write |
| server boundary | S | A caller forges or replays a write to relax or delete an ownership rule | encode or contain | Paths and when text are stored as data and never resolved as file paths or code | Send path traversal in paths; server answers 422 with no file access |
| server boundary | S | A caller forges or replays a write to relax or delete an ownership rule | limit | Body size and evaluator limits bound CPU and memory on when and glob sets | Send when expression above limit; server answers 422 without evaluation |
| server boundary | S | A caller forges or replays a write to relax or delete an ownership rule | authorize at point of use | Handler enforces ownership-rule action on the scope object at point of use | Call put without the manage action; server answers 403 |
| server boundary | E | A caller adds an `auto` entry with an access token | authorize at point of use | The service needs a fresh authentication for a save that adds or changes an `auto` entry | Create a rule with an `auto` entry and change a `never` entry to `auto`, each with an access token; both answer 403 mfa.fresh-step-required |
| server boundary | E | A stored entry with no `result` gets an `auto` result by default | boundary check | The save refuses an entry with no `result` with 422 gate.invalid and audits the refusal | Save an entry with no `result` directly at the service; 422, no rule stored, one audit entry with the entry index |
| server boundary | S | A caller forges or replays a write to relax or delete an ownership rule | fail closed | Weakening write with access token fails closed with 403 mfa.fresh-step-required | Send weaken with valid token bypassing handler check; service still refuses |
| server boundary | E | A pipeline with a stolen access token changes a rule in `enforce` mode under the cover of a tightening change | authorize at point of use | The service needs a fresh authentication for each change or delete of a rule in `enforce` mode, also a tightening change | Access token tightens a rule in `enforce` mode: 403 mfa.fresh-step-required, nothing stored, one audit entry of the refusal |
| server boundary | D | A hostile rule body exhausts the evaluator or escapes its scope | boundary check | Handler checks shape, size and content type before evaluation | Send malformed body directly at handler; server answers 400 with no evaluation |
| server boundary | D | A hostile rule body exhausts the evaluator or escapes its scope | encode or contain | When expression runs in the bounded evaluator with no file or network access | Send when text with traversal; evaluator treats it as data with no escape |
| server boundary | D | A hostile rule body exhausts the evaluator or escapes its scope | limit | When expression size and evaluator limits bound CPU and memory | Send when expression above limit; server answers 422 without evaluation |
| server boundary | D | A hostile rule body exhausts the evaluator or escapes its scope | authorize at point of use | Evaluation runs only after authorization on the scope object | Call put without manage action; server answers 403 before evaluation |
| server boundary | D | A hostile rule body exhausts the evaluator or escapes its scope | fail closed | Undecidable when or glob comparison fails closed as weakening | Send undecidable expression; server treats it as weakening and needs fresh auth |

## Contracts

**ownership rule**

- Invariant: Rule ID is immutable within its scope
- Invariant: Stored ETag changes on each write
- Invariant: Delete is a weakening change
- Invariant: Each change or delete of a rule in `enforce` mode holds a fresh authentication
- `put`: pre: Caller holds manage action on the scope object; If-Match equals stored ETag for update, or no If-Match for create; Weakening write holds fresh authentication; a change of a rule whose stored mode or new mode is `enforce` holds fresh authentication; a write that adds or changes an `auto` entry holds fresh authentication; each entry has a `result`. Post: Stored rule equals request body and ETag advances.
- `delete`: pre: Caller holds manage action on the scope object; If-Match equals stored ETag; Caller holds fresh authentication. Post: Rule is absent and audit entry exists.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| put or delete ownership rule | Stale If-Match on put or delete | Read again and retry once with the new ETag | Stored rule unchanged |
| put ownership rule | Entry with no `result` | Do not retry; add `result` and send again | Stored rule unchanged, 422 gate.invalid and an audit entry of the refusal |
| put ownership rule | `when` of more than 20 entries, or not a list | Do not retry; send at most 20 entries as a list | Stored rule unchanged, 422 gate.invalid and an audit entry of the refusal |
| put ownership rule | `auto` entry added or changed with no fresh authentication | Sign in as a person with fresh authentication and retry | Stored rule unchanged with 403 mfa.fresh-step-required |
| put ownership rule | Change of a rule in `enforce` mode with access token, also a tightening change | Do not retry with the token; sign in as a person with fresh authentication and retry | Stored rule unchanged with 403 mfa.fresh-step-required and an audit entry of the refusal |
| put or delete ownership rule | Weakening write with access token | Do not retry with the token; sign in as a person with fresh authentication and retry | Stored rule unchanged with 403 mfa.fresh-step-required |
| concurrent writes on one rule ID | Concurrent put and delete race | Read again and retry once with the new ETag | One winner applied, loser gets 409 or 404 with no partial write |
