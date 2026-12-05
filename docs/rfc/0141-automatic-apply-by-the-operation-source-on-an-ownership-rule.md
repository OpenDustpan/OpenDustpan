---
rfc: 141
title: Automatic apply by the operation source on an ownership rule
status: discussing
created: 2026-12-05
---

# RFC 141. Automatic apply by the operation source on an ownership rule

Status: discussing. This RFC edits no ADR. It is security text: it decides when a change applies with no approval of a person.

The owner chose the direction on 2026-12-05 (answer R1-1): use the existing `when`, with no `unless` field, and model it on GitLab CI `rules:` with `if:`. This RFC gives the semantics for the owner to accept. The ADR comes after that.

## Problem

The OpenSpec change `add-ownership-rules-conditional-auto` (issue #902) adds an `unless` Cedar body to an ownership rule. When `unless` is true, the rule excuses its own requirement, and a change can apply with no owner approval. The change also adds a new fact `operationSource` with the values `push`, `schedule`, `follows`, `merge` and `api`.

The owner gave the shape of an ownership rule in ADR 225 decision 9. That shape has no `unless` field:

> `when` is a Cedar condition over the facts of `change.planned`. It is type-checked at save with the same schema as the gates. Empty means true.

> A rule applies when its `paths` and its `when` match. It needs no gate (owner, 2026-10-18).

The owner also said, in answer 24.3 of 18 October 2026 (issue #902): "unattended apply is gated by the approval rules. An advanced ownership rule can allow automatic apply by conditions on the operation source."

ADR 225 decision 4 (owner) gives `unless` to an approval default only: "The `unless` of a default exempts a change from that default only, never from a default of a wider scope."

So the change adds a field that the owner's rule shape does not have. The question: how does an ownership rule allow automatic apply by the operation source?

The owner answered (R1-1, 2026-12-05): "use the existing `when`, with no `unless` field. Model the semantics on GitLab CI `rules:` with `if:`." GitLab deprecated its separate `only` and `except` keywords in favor of `rules`. So the project keeps one condition keyword, not two.

## Facts on main

- `pkg/gate/facts.go` already has the fact group `source`, with `source.kind` in `api`, `cli`, `forge`, `self-service`, `agent` and `schedule`. A `when` condition can read it now, for example `context.source.kind != "schedule"`.
- `pkg/job/source.go:9` has the type `job.SourceKind`, with the values `api`, `agent`, `self-service`, `forge`, `schedule` and `trigger`. The job stores its source kind. The server sets it from the caller of `Service.Start`. A client of the REST API cannot choose it.
- The gate fact has no value `trigger`, and the job source has no value `cli`. A state write through a tool protocol gets `cli` from its HTTP adapter.
- `gate.SourceFacts.Kind` (`pkg/gate/facts.go:329`) has the type `gate.SourceKind`, a string type with no check of its value. An empty or unmapped kind can reach Cedar as `""`. `source.protected` is a `bool`, so a forge source with no facts read gets `false`.
- On main, `OwnershipRule.When` is a string (`pkg/gate/rules.go:347`), and the store keeps it as a JSON string (`internal/store/gatestore/codec.go:45`). The doc comment of the type (`pkg/gate/rules.go:334`) says: "Each rule in enforce mode whose Paths and When match gives one requirement owners/<ID>." So on main a false `when` gives no requirement.
- `pkg/gate/record.go:173` stores `AutoApply` in the decision record.
- ADR 229 decision 3 (owner): "A warn blocks auto-apply."
- ADR 267 decision 3 records answer 24.3: "A job that a trigger starts without a person passes the approval rules like any other job." It also says that a scheduled job that writes state "waits for the approval of a person at the built-in gate of ADR 258 decision 3. No trigger turns that gate off."
- ADR 258 decision 3: the built-in gate enforces by default. An installation administrator can switch it to `evaluate`, with a fresh authentication and an audit entry.

## Options

1. **The existing `when`, as an ordered list of rules (owner answer R1-1).** No new field. `when` becomes an ordered list of entries. Each entry has an `if` Cedar condition and a `result`. The first entry whose `if` is true gives the result. Cost: it changes the words of ADR 225 decision 9 ("`when` is a Cedar condition"). The owner directed that change. A rule author must keep the entries in the correct order.
2. **A new `unless` field on the ownership rule.** As the change proposes. Not taken: the owner refused a second condition keyword (R1-1).
3. **No exemption on an ownership rule.** Only the `unless` of an approval default excuses. Not taken: ADR 225 decision 4 (owner) says that an `unless` excuses "from that default only". An ownership requirement is never excused, so answer 24.3 is not met.

## Proposal

Option 1.

### The rule shape

1. An ownership rule keeps the fields of ADR 225 decision 9: `id`, `mode`, `paths`, `when`, `groups`, `users`, `count` and `freshAuthSeconds`. It gets no `unless` field. The change `add-ownership-rules-conditional-auto` drops its `unless`.
2. `when` is an ordered list of at most 20 entries. Each entry has exactly two fields:
   - `if`: a Cedar condition over the facts of `change.planned`. The server type-checks it at save with the same schema as the gates, as for the `when` of ADR 225 decision 9.
   - `result`: `auto` or `never`. No other value.

   ```json
   {
     "id": "net-cidr",
     "mode": "enforce",
     "paths": ["modules/network/**"],
     "when": [
       { "if": "context.plan.replace > 0", "result": "never" },
       { "if": "context.source.kind == \"schedule\"", "result": "auto" },
       { "if": "!context.change.inputKeys.contains(\"cidr\")", "result": "auto" }
     ],
     "groups": ["netops"], "users": [], "count": 2,
     "freshAuthSeconds": 0
   }
   ```

   In this example, a change that replaces a resource always needs `netops`. A scheduled change with no replacement applies with no owner approval. Another change needs `netops` only when it changes the input `cidr`: no entry matches it, so the result is `never`.

3. The save refuses, with `gate.ErrInvalid`:
   - an entry with no `if`, with no `result`, or with a field that is not `if` or `result`;
   - a `result` that is not `auto` or `never`;
   - an `if` that does not type-check;
   - more than 20 entries;
   - an entry after an entry whose `if` is the literal `true`, because no change can reach it. This is the only check for an entry that no change can reach. The save does not find other such entries.

   Each refusal writes a denial entry with the error code, the rule ID, the index of the entry and the cause. The save stores no rule. RFC 142 item 2 does the same for an hours approval.

   Hostile case for the save test:

   | Saved rule | Result |
   | --- | --- |
   | `[{ "if": "true", "result": "never" }, { "if": "context.source.kind == \"schedule\"", "result": "auto" }]` | refused with `gate.ErrInvalid`; one denial entry with the rule ID and the index `1`; no rule stored |

   An entry never gets a result by default. GitLab gives an `if` with no `when` the result `on_success`. That default would allow an automatic apply, so this RFC does not copy it.

### The evaluation

4. The server evaluates a rule only when its `paths` match. Then it evaluates the entries of `when` in their stored order:
   - If the `if` of an entry is true, its `result` is the result of the rule. The server reads no later entry.
   - If the `if` is false, the server goes to the next entry.
   - If no entry matches, the result is `never`. An empty `when` gives `never` too.
5. The results:
   - `never`: the rule applies. It is one requirement named `owners/<id>`, as in ADR 225 decision 9. The change needs the owners' approval. This rule never allows an automatic apply.
   - `auto`: the rule adds no requirement. As far as this rule goes, the change can apply with no owner approval.
6. Fail closed. The server checks the stored rule and the facts before it evaluates an entry. Each check is a separate layer, and each gives `never` alone:
   - **The stored rule.** The save is not the only check. If a stored rule does not decode, or has an entry with no `result`, a `result` that is not `auto` or `never`, or more than 20 entries, no entry is evaluated. The rule gives `never`, and the record names the rule and the cause. On main, `when` is stored as a string (`pkg/gate/rules.go:347`, `internal/store/gatestore/codec.go:45`). No tag shipped that form, so it gets no conversion. A row in that form does not decode and fails closed.
   - **The facts.** If `source.kind` is not in the table of item 8, or the server could not read a fact group that the source needs (the forge facts, `source.upstreamUnit`), no entry is evaluated. Each rule gives `never`, and the record names the cause, for example `source.kind unknown: ""` or `source.forge facts unread: no stored event`. Reason: an empty kind makes `context.source.kind != "forge"` true, and an unread forge event makes `source.protected` false. A negated condition on such a fact could give `auto`.
   - **The entry.** If an `if` cannot be evaluated, the server stops at that entry and the result is `never`. It does not go to the next entry. This holds for an error, a timeout and an unknown value. The record names the entry and the cause, for example `when[1]: evaluation timeout`.

   Hostile cases for the tests, each with the result `never` and a record that names the cause:

   | Stored or read value | Rule entry | Result |
   | --- | --- | --- |
   | `source.kind` empty | `{ "if": "context.source.kind != \"forge\"", "result": "auto" }` | `never` |
   | `source.kind` `"pipeline"` (not in the table) | `{ "if": "context.source.kind != \"forge\"", "result": "auto" }` | `never` |
   | `source.kind` `forge`, no stored forge event | `{ "if": "!context.source.protected", "result": "auto" }` | `never` |
   | `source.kind` `trigger`, the run trigger could not be read (no `source.upstreamUnit`) | `{ "if": "context.source.kind == \"trigger\"", "result": "auto" }` | `never` |
   | stored `when` in the string form of main | any | `never` |
   | stored entry with no `result`, or `result` `"always"` | any | `never` |
   | stored rule with 21 entries | any | `never` |
7. `auto` excuses only the requirement of its own rule. It does not excuse:
   - another ownership rule that gives `never`;
   - an approval default (ADR 225 decision 4), which keeps its own `unless`;
   - a requirement from a gate outcome (ADR 225 decision 2);
   - a warn, which still blocks an automatic apply (ADR 229 decision 3);
   - the built-in gate of ADR 258 decision 3.

### The operation source

8. A rule reads the operation source through the existing fact `source.kind`. The change does not add the second fact `operationSource`. Two facts for one source can disagree.

   The server sets `source.kind` from the source kind that the job stores. It never reads the value from a request body, a header, a query parameter or a forge payload. The mapping is a fixed table in code:

   | Stored job source (`job.SourceKind`) | `source.kind` | Other facts that the server sets |
   | --- | --- | --- |
   | `api` | `api` | none |
   | `agent` | `agent` | none |
   | `self-service` | `self-service` | none |
   | `forge` | `forge` | `source.ref`, `source.protected` and `source.commit` from the stored forge event |
   | `schedule` | `schedule` | none |
   | `trigger` | `trigger` | `source.upstreamUnit` from the stored run trigger |
   | empty, or a value not in this table | none: no entry is evaluated, and each rule gives `never` (item 6) | none |

   The gate fact gets the new value `trigger`, so that each job source kind has one fact value with the same name. A state write through a tool protocol is not a job. It keeps `cli` from its HTTP adapter, as on main.

9. The values of issue #902 map to these `if` conditions. The change uses these conditions, not the issue values:

   | Value of issue #902 | `if` condition |
   | --- | --- |
   | `push` | `context.source.kind == "forge"`, with `source.ref` and `source.protected` as needed |
   | `merge` | `context.source.kind == "forge" && context.source.protected == true`: a merge usually lands as a push to a protected branch |
   | `follows` | `context.source.kind == "trigger"`, with `source.upstreamUnit` as needed |
   | `schedule` | `context.source.kind == "schedule"` |
   | `api` | `context.source.kind == "api"` |

   If the stored forge event cannot tell a push from a merge, a rule cannot tell them apart either. This RFC adds no fact for that.

### The record and the docs

10. The decision record shows, for each rule: the `paths` match, the index of the matched entry (or "no match", or the entry that failed and the cause), the result and `autoApply`. So a reader sees which condition excused a rule, not only that the rule did not ask.
11. `mode` is unchanged. A rule in `evaluate` mode is in the record with its result and no requirement.
12. The docs page says that the first matching entry wins, so a broad `auto` entry must come after each `never` entry that it must not hide. It says that the save refuses only the entries after a literal `true`. It does not say that the save finds every entry that no change can reach. It also says that a scheduled apply waits at the built-in gate of ADR 258 decision 3, unless an installation administrator switches that gate to `evaluate`. The acceptance test of issue #902 ("A schedule-started plan with no changes outside an `unless` condition applies with no approval") needs that switch, and it changes to an `auto` entry. This RFC does not change the gate.
13. The change `add-ownership-rules-conditional-auto` is re-scoped to these items before a lane starts it.

## Precedent: GitLab CI rules

GitLab CI decides with `rules` whether a job goes into a pipeline. The semantics:

- "Rules are evaluated in order until the first match. When a match is found, the job is either included or excluded from the pipeline, depending on the configuration." (https://docs.gitlab.com/ci/jobs/job_rules/)
- "If an `if` statement is true, but it's combined with `when: never`, do not add the job to the pipeline. If an `if` statement is false, check the next `rules` item (if any more exist)." (https://docs.gitlab.com/ci/yaml/#rulesif)
- "The job is not added to the pipeline: If no rules match. If a rule matches and has `when: never`." (https://docs.gitlab.com/ci/yaml/#rules)
- "If a rule matches and has no `when` defined, the rule uses the `when` defined for the job, which defaults to `on_success` if not defined." (https://docs.gitlab.com/ci/yaml/#rulesif)
- `if` takes a CI/CD variable expression: `==`, `!=`, `=~`, `!~`, `&&`, `||` and parentheses, where `&&` binds before `||`. An undefined variable compares equal to `null`. (https://docs.gitlab.com/ci/jobs/job_rules/)
- "`only` and `except` are deprecated and not being actively developed. [...] To control when to add jobs to pipelines, use `rules` instead." (https://docs.gitlab.com/17.11/ci/yaml/, section "Deprecated keywords")

How this RFC maps it. The GitLab job is the automatic apply. `when: on_success` maps to `auto`, and `when: never` maps to `never`.

| GitLab CI | This RFC | Same? |
| --- | --- | --- |
| Evaluation in order, first match wins | The same (item 4) | Same |
| `if` false: next rule | The same (item 4) | Same |
| `when: never`: job not added | `never`: no automatic apply, the requirement holds | Same |
| No rule matches: job not added | No entry matches: `never` | Same |
| Matched `if` with no `when`: `on_success` | Refused at save (item 3) | Differs: the GitLab default would allow an automatic apply |
| `when: always`, `manual`, `delayed` | No counterpart; refused at save | Differs: no use case |
| `if` is a CI/CD variable expression | `if` is a Cedar condition over the gate facts | Differs: the rule keeps the Cedar schema of ADR 225 decision 9 |
| An undefined variable is `null`, so a comparison is false and the next rule runs | An error, a timeout or an unknown value stops at that entry with `never` (item 6) | Differs: the next entry could give `auto`, so this RFC does not go on |
| Rules can also use `changes` and `exists` | `paths` stays a separate field, matched before `when` | Differs: ADR 225 decision 9 keeps `paths` |

## Open questions

1. **No result by default (security).** GitLab gives a matched `if` with no `when` the result `on_success`. In this RFC that would be `auto`, an automatic apply. Recommendation: refuse an entry with no `result` at save (item 3). The owner confirms or changes this.
2. **Stop on an error (security).** GitLab has no evaluation error for an undefined variable: the comparison is false, and the next rule runs. Recommendation: stop at the failed entry with `never` (item 6), because the next entry could give `auto`. The owner confirms or changes this.

3. **Who can save an `auto` entry (security).** An `auto` entry lets a change apply with no owner approval. Who can save a rule that has one, and does that save need a fresh authentication? This RFC does not decide it. The owner decides.

The form of the exemption is answered (R1-1). The no-match result `never` is the same as GitLab, so it needs no owner question.

## ADR check

Read: `docs/adr/INDEX.md`, `pkg/job/source.go`, `pkg/gate/facts.go`, ADR 225 decisions 2, 4 and 9, ADR 229 decision 3, ADR 258 decision 3 and ADR 267 decisions 3 and 9.

- ADR 225 decision 9 (owner) says: "`when` is a Cedar condition over the facts of `change.planned`. It is type-checked at save with the same schema as the gates. Empty means true." This RFC changes `when` to an ordered list of Cedar conditions with results. The owner directed that change (R1-1, 2026-12-05). The ADR that records it amends decision 9, with a Changed-by item and a `## Changelog` line. Each `if` keeps the Cedar schema and the type check at save. "Empty means true" keeps its effect: an empty `when` gives `never`, so the rule applies. A non-empty `when` that is false changes effect. On main, a false `when` gives no requirement (`pkg/gate/rules.go:334`). With this RFC, no match gives `never`, so the requirement holds. This is stricter. For example, the rule `when: "c"` on main becomes `when: [{ "if": "!(c)", "result": "auto" }]`: the rule applies when `c` is true, and also when `c` cannot be evaluated.
- ADR 225 decision 9 (owner): "A rule applies when its `paths` and its `when` match." With this RFC, a rule applies when its `paths` match and its `when` gives `never`.
- ADR 225 decision 4 (owner) keeps its words: the `unless` of an approval default is unchanged, and `auto` does not excuse a default (item 7).
- ADR 229 decision 3 (owner), ADR 258 decision 3 and ADR 267 decision 3 keep their words (item 7).
- Answer 24.3 is met: an `auto` entry allows an automatic apply by conditions on the operation source.
- The new fact value `trigger` and the mapping table of item 8 change no owner word.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). An ownership rule belongs to one namespace and is evaluated in that namespace. This RFC adds no write path.

## Outcome

Empty until the RFC is accepted or dropped.
