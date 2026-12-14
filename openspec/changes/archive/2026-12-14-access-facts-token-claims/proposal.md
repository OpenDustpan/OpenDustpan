Roadmap: `docs/roadmap.md:284` (An access limit, a Cedar `forbid` policy, refuses an apply, and the decision).

Issue: #4127

## Why

**Persona: namespace administrator.** A namespace administrator wants one rule: a job applies state only when it started from a protected branch. The administrator writes an access limit on the ref of the job. Main gives the limit no such fact.

The user path this change must make work:

1. **API.** Store an access limit that forbids a state write of a job from an unprotected ref
2. **CLI.** Run `tofu apply` in a runner job that started from an unprotected branch and read the refusal
3. **API.** Read the decision record and see the limit that refused the write
4. **E2e.** Run one job from a protected ref and one from another ref and check that only the first writes state
5. **Docs page.** Read the facts of an access limit and an example limit on the docs page

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An access limit refuses the write of a job | Server answers 403 with the code gate.limited. Message names the limit. Read the decision record. | `dustpan gate record show <id>` |
| A limit names a fact that does not exist | Server answers 400 when the limit is stored. Message: Policy uses an attribute that the access schema does not have. | `dustpan access-limit put <id>` |

Evidence for the claims above:

- The access limits run on every state write, also for a job token, and read only the kind and the credential of the principal, the age of the authentication and the unit. Proof: `pkg/gate/facts.go:487 (type AccessFacts)` has the fields Schema, Principal, AuthAgeSeconds and Unit, and `rg -n "RefProtected|EventSource" pkg/gate/facts.go` finds only the profile group (`ProfileFacts.RefProtected`).
- The claim of a job token holds no ref, no protected flag and no source. Proof: `pkg/gate/service.go:23 (type JobClaim)` has the fields Job, Phase, PassedApply and Units.
- The engine accepts one schema minor for every subject. Proof: `pkg/gate/cedargo/schema.go:31 (const knownMinor)` is one constant, and `schemaCache.get` compares each schema to it. A new field of the access schema needs the minor 1 and leaves each decision point at 0, so the check must know the subject.

## What Changes

- NEW: the access facts hold `ref`, `refProtected` and `eventSource`. The access schema moves to version 1.1 and declares the three fields.
- NEW: a job claim holds the ref, the protected flag and the source of the start. The server reads them from the job record (job-record-token-claims).
- NEW: the engine knows one minor for each subject: 1 for the access schema, 0 for each decision point. A fact schema at minor 1 and the access schema at minor 0 fail closed.
- NEW: for a subject with no job, the facts hold the zero value: an empty ref, `false` and an empty source. A limit on `context.refProtected` then refuses such a subject.
- The docs page lists the new facts and gives one example limit.

Out of scope:

- The job record field and its source, covered by job-record-token-claims
- The same facts in the gates of the decision points (gates read the facts of their own groups)
- A claim that a token of the issuer carries
- Any compatibility code for the access schema 1.0

Depends on:

- job-record-token-claims

Builds on (not a change):

- ADR 369 on main

## Usability

Where the path still costs the person time or surprises them:

- A person who writes `context.refProtected` for a person's own session gets a refusal, because a session has no job. The docs page says that a limit must test the credential first, and gives the example.
- A refusal must name the limit, and the decision record must hold the facts that the limit read.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The access facts hold the schema, the principal, the age of the authentication and the unit. (`pkg/gate/facts.go:487 (type AccessFacts)`)
- The service builds the access facts of each limit check from the subject and the unit. (`pkg/gate/access.go:51 (func Service.checkLimits)`)
- The access schema is version 1.0. (`pkg/gate/access.go:27 (func accessSchema)`)
- The job claim of a job token holds the job, the phase, the apply flag and the units. (`pkg/gate/service.go:23 (type JobClaim)`)
- The subject source reads the job of a job token and builds its claim. (`pkg/dustpan/jobclaim.go:63 (func jobClaimSubjects.claim)`)
- The Cedar context of an access limit declares the principal, the age and the unit. (`pkg/gate/cedargo/schema.go:68 (const accessContext)`)
- The schema cache compares each schema to one known minor. (`pkg/gate/cedargo/schema.go:92 (func schemaCache.get)`)
- The access limits run on every state write, also with a job token. (`pkg/gate/statewrite.go:73 (func Service.GuardStateWrite)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 369: The actor of a job: trust rules, conditions on token claims, and external service principals** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 2 (current).
- Changed by: ADR 370 changes; ADR 378 extends decision 1. Chain to the end: ADR 370, ADR 378, ADR 394.
- Current rule: this ADR, with ADR 370, 378.
- Quote: "Conditions: the access limits and the gates read the verified claims of the token: `ref`, `ref_protected` and the event source."
- Quote: "A branch rule, for example "a plan from any branch, an apply only from the protected default branch", is a condition. It is never a second identity."
- Quote: "They hold no claim of the token: no ref, no protected flag and no event source."
- Effect: The access limits read the three facts. A limit is a condition: it grants nothing and names no second identity. The facts come from the job record that the server fixed at start.
- Conflict: none.

**ADR 222: One model for access gates, approvals and facts** (not owner-tagged).

- Decisions that apply: the version rule of the fact schemas.
- Current rule: see `docs/adr/INDEX.md`.
- Quote: "A new field is a new minor version, so a later version of this package knows more than one."
- Effect: The access schema gets a new minor for the new fields. The decision points stay at their minor.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which facts does a subject with no job get? The zero value: an empty ref, `false` and an empty source. A limit that forbids unless `context.refProtected` is true then refuses it. This is the fail-closed side and no silent fallback, because the zero value is a stated fact.
- Does a person who signs in with a token get these facts? No. The facts come from the job record of a job token. A person has no job. The docs page shows a limit that tests the credential first.
- Why a new minor and not a new schema? ADR 226 and the schema rule say that a new field is a new minor. No tag shipped, so access 1.0 has no stored user, and the engine drops it with no compatibility code. A stored decision record keeps its own version text.
- Why a minor for each subject? One global minor would force every decision point to 1.1 with no new field. A per-subject minor changes only what changed.
- What if a job claim carries a ref and the credential is not a job token? The facts ignore the claim and hold the zero value. The subject source sets a claim only for a job token. The service does not rely on it.
- Does a gate of a decision point read the same facts? No. The groups of the gate facts have their own fields. This change is for access limits.
