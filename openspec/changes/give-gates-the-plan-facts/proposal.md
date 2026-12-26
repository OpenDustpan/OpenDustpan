# Give the gates the counts of the stored plan

## Why

**Persona: namespace administrator.** The administrator wants a gate that stops a job which destroys resources. The API accepts the condition `context.plan.available && context.plan.destroy > 0`, but the server never fills the group `plan`. So `context.plan.available` is `false` for each job, the condition never matches, and nothing tells the administrator.

The path of the administrator:

1. **API.** Save a gate at `change.planned` that reads `context.plan.destroy`. The answer warns when the gate cannot match while the plan is unknown.
2. **Job.** A developer starts a destroy. The plan phase stores its plan, the gate reads the counts, and the job ends.
3. **Record.** The decision record holds the counts, or says which gate did not check the plan, because the plan is unknown.
4. **Docs.** The page of the gate API shows the condition that also holds an unknown plan first.

| Error | What the person sees | The call that helps |
| --- | --- | --- |
| The plan has no readable part | The decision has the result `warn` and names the facts that are not available | `GET /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}` |
| A gate denies the plan | The job is `failed` and its reason names the decision record | The same call |

Evidence:

- The server has no producer of facts: `git grep -n 'Producers:' origin/main -- pkg/dustpan` gives `pkg/dustpan/stateguard.go: Store: store, Engine: newGateEngine(), Producers: nil,`.
- The readers of the plans exist: `pkg/dustpan/jobs.go` gives the jobs API `tofuplan.SummaryReader` and `pulumiplan.SummaryReader`.

Part of #1033.

## What Changes

- The server reads the readable part of the stored plan of a job and fills `plan.available`, `add`, `change`, `replace`, `destroy` and `resourceTypes`. It uses the readers of the plan summary of the jobs API, so a person and a gate see the same changes.
- A plan that is missing, redacted, damaged, too large or not completely readable gives `available` with the value `false` and a warning. It never gives a count.
- The record and the answer of the job name each gate that did not match, and that could match when the server knew a group of facts.
- The answer of a save warns about a `deny` or an approval gate that cannot match while a group is not available.

Out of scope:

- The built-in gate that denies a plan which is not readable. It gets a change of its own.
- The facts of `change`, `cost` and `paths`.

## Capabilities

### New Capabilities

- `gate-plan-facts`: the facts of the stored plan, and how an unknown fact shows.

## Impact

- `internal/planfacts` is new. `pkg/dustpan` wires it. `pkg/gate/gatetest` gets a suite for producers of facts.
- When the facts `change` have a source, a job whose plan has no readable part waits for a person who starts it after the warning. Until then, each evaluation of a plan ends with `error`, and no apply after a plan phase starts.

## ADR check

**ADR 226: Facts: typed, versioned fact documents.**

- Decision 3 (owner): "A fact that a producer can fail to give belongs to a group with an `available` flag." and "A gate that needs the fact names `available`." This change keeps the rule. A gate that says `available &&` still does not match an unknown plan. The change makes that visible.
- Decision 4: the group `plan` has `available`, `add`, `change`, `replace`, `destroy` and `resourceTypes`. This change fills these fields and adds none.
- Decision 7: "The plan summary and the resource policy reports (ADR 194 decision 8) are facts." No conflict.
- Decision 12: "Each group of facts has one producer port in `pkg/gate`, with a conformance suite. A producer that fails gives `available == false`, never a guessed value." This change adds the suite and the producer.
- Changed by: ADR 240, 241, 258, 263, 267, 286, 342, 353 and 354. ADR 354 extends decisions 3 and 4 with facts of agents. ADR 353 changes decisions 2 and 4: each fact group names its origin, which also covers `plan`. This change adds no origin, because the schema has no field for it yet. None of the ADRs changes the fields of the group `plan`.

**ADR 194: The review view of a big plan** (not owner-tagged). Decisions 6 and 8 are changed by ADR 222 and ADR 226 decision 7. No conflict.

## Open questions

none

- Does an unknown plan make a gate match by itself? No. ADR 226 decision 3 lets the author choose with the flag. The lead decided on 2026-12-26 to keep the rule and to make the unknown visible.
- Does a fault of a store make the server read the plan again? Yes, up to three times in one minute. Then the plan is unknown, as ADR 226 decision 12 says, and the record says that the storage did not answer. ADR 224 decision 13 is about an error of a gate or of the engine, so it does not conflict. The lead decided this on 2026-12-26.
- What does an import, a move and a forget count as? As a change. The group has no field for them, and each one changes the state.
