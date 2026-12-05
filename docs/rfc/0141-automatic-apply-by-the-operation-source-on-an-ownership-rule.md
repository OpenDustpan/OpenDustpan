---
rfc: 141
title: Automatic apply by the operation source on an ownership rule
status: discussing
created: 2026-12-05
---

# RFC 141. Automatic apply by the operation source on an ownership rule

Status: discussing. This RFC edits no ADR. It is security text: it decides when a change applies with no approval of a person.

## Problem

The OpenSpec change `add-ownership-rules-conditional-auto` (issue #902) adds an `unless` Cedar body to an ownership rule. When `unless` is true, the rule excuses its own requirement, and a change can apply with no owner approval. The change also adds a new fact `operationSource` with the values `push`, `schedule`, `follows`, `merge` and `api`.

The owner gave the shape of an ownership rule in ADR 225 decision 9. That shape has no `unless` field:

> `when` is a Cedar condition over the facts of `change.planned`. It is type-checked at save with the same schema as the gates. Empty means true.

> A rule applies when its `paths` and its `when` match. It needs no gate (owner, 2026-10-18).

The owner also said, in answer 24.3 of 18 October 2026 (issue #902): "unattended apply is gated by the approval rules. An advanced ownership rule can allow automatic apply by conditions on the operation source."

ADR 225 decision 4 (owner) gives `unless` to an approval default only: "The `unless` of a default exempts a change from that default only, never from a default of a wider scope."

So the change adds a field that the owner's rule shape does not have. The question: how does an ownership rule allow automatic apply by the operation source, and does that need a change to the words of ADR 225 decision 9?

## Facts on main

- `pkg/gate/facts.go` already has the fact group `source`, with `source.kind` in `api`, `cli`, `forge`, `self-service`, `agent` and `schedule`. A `when` condition can read it now, for example `context.source.kind != "schedule"`.
- `pkg/job/source.go:32` has the type `job.SourceKind`, with the values `api`, `agent`, `self-service`, `forge`, `schedule` and `trigger`. The job stores its source kind. The server sets it from the caller of `Service.Start`. A client of the REST API cannot choose it.
- The gate fact has no value `trigger`, and the job source has no value `cli`. A state write through a tool protocol gets `cli` from its HTTP adapter.
- `pkg/gate/record.go:173` stores `AutoApply` in the decision record.
- ADR 229 decision 3 (owner): "A warn blocks auto-apply."
- ADR 267 decision 3 records answer 24.3: "A job that a trigger starts without a person passes the approval rules like any other job." It also says that a scheduled job that writes state "waits for the approval of a person at the built-in gate of ADR 258 decision 3. No trigger turns that gate off."
- ADR 258 decision 3: the built-in gate enforces by default. An installation administrator can switch it to `evaluate`, with a fresh authentication and an audit entry.

## Options

1. **The existing `when` field.** No new field. A rule that must not apply to scheduled work says so in `when`, for example `context.change.inputKeys.contains("cidr") && context.source.kind != "schedule"`. The rule then does not apply, and the decision record shows the `when` result. Cost: the record says "rule did not apply", not "rule excused". A rule author writes a negation. No owner word changes.
2. **A new `unless` field on the ownership rule.** As the change proposes. Cost: it changes the words of ADR 225 decision 9 (owner), so it needs the owner. A reader must learn the order of `when` and `unless` on one rule.
3. **No exemption on an ownership rule.** Only the `unless` of an approval default excuses. Cost: ADR 225 decision 4 (owner) says that an `unless` excuses "from that default only". An ownership requirement is never excused, so answer 24.3 is not met.

## Proposal

Option 1.

1. An ownership rule keeps the fields of ADR 225 decision 9, with no `unless`.
2. A rule reads the operation source through the existing fact `source.kind`. The change does not add the second fact `operationSource`. Two facts for one source can disagree.
3. If `when` cannot be evaluated (an error, a timeout or an unknown value), the rule applies and its requirement holds. The record shows the error. This fails closed. An empty or unmapped source kind is an unknown value (item 4 gives the mapping). The rule applies, and the record names the cause, for example `source.kind unknown: ""`.
4. The server sets `source.kind` from the source kind that the job stores. It never reads the value from a request body, a header, a query parameter or a forge payload. The mapping is a fixed table in code:

   | Stored job source (`job.SourceKind`) | `source.kind` | Other facts that the server sets |
   | --- | --- | --- |
   | `api` | `api` | none |
   | `agent` | `agent` | none |
   | `self-service` | `self-service` | none |
   | `forge` | `forge` | `source.ref`, `source.protected` and `source.commit` from the stored forge event |
   | `schedule` | `schedule` | none |
   | `trigger` | `trigger` | `source.upstreamUnit` from the stored run trigger |
   | empty, or a value not in this table | unknown (item 3) | none |

   The gate fact gets the new value `trigger`, so that each job source kind has one fact value with the same name. A state write through a tool protocol is not a job. It keeps `cli` from its HTTP adapter, as on main.

   The values of issue #902 map to these facts. The change uses these facts, not the issue values:

   | Value of issue #902 | Facts |
   | --- | --- |
   | `push` | `source.kind == "forge"`, with `source.ref` and `source.protected` |
   | `merge` | `source.kind == "forge"` and `source.protected == true`: a merge usually lands as a push to a protected branch |
   | `follows` | `source.kind == "trigger"`, with `source.upstreamUnit` |
   | `schedule` | `source.kind == "schedule"` |
   | `api` | `source.kind == "api"` |

   If the stored forge event cannot tell a push from a merge, a rule cannot tell them apart either. This RFC adds no fact for that.
5. A warn still blocks automatic apply (ADR 229 decision 3).
6. The decision record shows, for each rule, the `paths` match, the `when` result and `autoApply`.
7. The docs page says that a scheduled apply also waits at the built-in gate of ADR 258 decision 3, unless an installation administrator switches that gate to `evaluate`. The acceptance test of issue #902 ("A schedule-started plan with no changes outside an `unless` condition applies with no approval") needs that switch. This RFC does not change the gate.
8. The change `add-ownership-rules-conditional-auto` is re-scoped to these items before a lane starts it.

## Open questions

1. **The form of the exemption.** Options 1, 2 and 3 above. Recommendation: option 1. It meets answer 24.3 with the owner's own rule shape, and it changes no owner word.

## ADR check

Read: `docs/adr/INDEX.md`, `pkg/job/source.go`, `pkg/gate/facts.go`, ADR 225 decisions 4 and 9, ADR 229 decision 3, ADR 258 decision 3 and ADR 267 decisions 3 and 9. Option 2 conflicts with the owner-tagged words of ADR 225 decision 9. Option 3 conflicts with answer 24.3. Option 1 keeps every owner-tagged word. The new fact value `trigger` and the mapping table of item 4 change no owner word.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). An ownership rule belongs to one namespace and is evaluated in that namespace. This RFC adds no write path.

## Outcome

Empty until the RFC is accepted or dropped.
