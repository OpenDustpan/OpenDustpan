## Context

Ownership evaluation runs at change.planned in the gate engine over stored rules and path sets. Each matched enforce rule adds one requirement. The owner decided on 2026-12-05 (ADR 409 decisions 6 and 7) that `when` is an ordered list of entries, each with `if` and `result`. The semantics follow GitLab CI `rules:` with `if:`. RFC 141 gives the proposal that this design follows.

## Decisions

1. **One requirement per matched rule.** Match by unit scope and by overlap of named path sets with the touched paths. An unreadable path set fails closed to no match and is recorded.
2. **Ordered entries, first match wins.** The server evaluates the entries of `when` in their stored order. The first entry whose `if` is true gives the result. No match, or an empty `when`, gives `never`. This result is pending owner answer, open question 1.
3. **Stop on an error (owner, 2026-12-05).** An error, a timeout or an unknown value in an `if` stops at that entry. The result is `never`, and the record names the entry index and the cause. The server never reads the next entry.
4. **Check the stored rule before evaluation.** A stored rule that does not decode, an entry with no `result`, a `result` that is not `auto` or `never`, or more than 20 entries gives `never` with no evaluation. The limit of 20 is pending owner answer, open question 2. The save refuses these too (rest-routes-ownership-rules-create). This is a second layer.
5. **Source kind from the stored job.** `source.kind` comes from the stored job source kind through a fixed table in code. The table maps api, agent, self-service, forge, schedule and trigger to the same names. The gate fact gets the new value `trigger`. An empty or unknown kind, or an unread fact group that the source needs, gives `never` for each rule. The table and the value `trigger` are pending owner answer, open question 3. The `never` result for an empty or unknown kind, and for an unread fact group, is not pending.
6. **`auto` excuses only its own rule.** Another rule that gives `never`, an approval default, a gate outcome, a warn and the built-in gate of drift remediation still hold. The apply recheck only adds requirements.

## Structure

An unexported ownershipMatcher, made only by newOwnershipMatcher, which checks rule IDs, globs, groups, path set references and the entries of `when`. An unexported whenEntry type with a constructor that refuses an entry with no `result`, so the evaluator cannot hold such an entry.

## Risks

- A broad glob adds surprise approvals. The record names the rule, the path set and the matched entry.
- A broad `auto` entry before a `never` entry hides it. The docs page says that the first match wins.
- A `when` in the string form of main does not decode and gives `never`. No tag shipped that form, so it gets no conversion.

## Diagrams

After this change:

```mermaid
sequenceDiagram
  participant Admin as Namespace administrator
  participant Server as Server
  Admin->>Server: save ownership rules with when entries
  Server->>Server: evaluate entries in order at change.planned
  Server->>Server: wait for owner approval, or apply on autoApply
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| ownership evaluation latency | 500 | ms | change.planned evaluation with 256 ownership rules of 20 entries each (the limit of 20 is pending owner answer, open question 2) |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 A[Administrator saves rules] --> S[(Store)]
 J[Plan starts with a stored source kind] --> E[Gate engine at change.planned]
 S --> E
 E --> R[Runner applies on approval or autoApply]
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Store to gate engine | E | A stored rule with no `result` gives `auto` by default. | boundary check | The whenEntry constructor refuses an entry with no `result` | Stored entry with no `result` gives `never`, and the record names the cause |
| Store to gate engine | E | A stored rule of the wrong form widens automatic apply. | fail closed | A rule that does not decode, a `result` of `always` or 21 entries gives `never` (the limit of 20 is pending owner answer, open question 2) | Each stored form gives `never` with the cause in the record |
| Job source to gate engine | E | A source kind that a client sets opens an `auto` entry. | encode or contain | `source.kind` comes only from the stored job source, through a fixed table | Empty kind and kind `pipeline` with `if` `context.source.kind != "forge"` give `never` |
| Job source to gate engine | E | An unread fact group makes a negated condition true. | fail closed | An unread forge event or run trigger gives `never` for each rule | Forge source with no stored event and `if` `!context.source.protected` gives `never` |
| Gate engine | E | An evaluation error skips to a later `auto` entry. | fail closed | An error stops at that entry with `never` and is recorded | Entry 0 times out, entry 1 is `auto`: the result is `never`, and the record names `when[0]` |
| Gate engine | E | An `auto` entry excuses more than its rule. | limit | `auto` excuses only the requirement of its own rule | `auto` rule with a warn, a second `never` rule and a gate outcome: the change waits |
| Gate engine | E | An evaluation of many entries exhausts the server. | limit | At most 20 entries (pending owner answer, open question 2) and the 4 KiB condition limit | 256 rules of 20 entries evaluate within 500 ms |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Evaluate an entry at change.planned | Unknown fact, error or Cedar timeout | No retry | The rule gives `never`. The change stays in approval wait with autoApply false, and the record names the entry and the cause. |
| Decode a stored rule | The rule does not decode | No retry | The rule gives `never`, and the record names the rule and the cause. |
| Apply after plan | A path set or rule is deleted while the plan waits | The recheck adds requirements from stored rules | The plan record stays and a recorded requirement waits for approval. |
