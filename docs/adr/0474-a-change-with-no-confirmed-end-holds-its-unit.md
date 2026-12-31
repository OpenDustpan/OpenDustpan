# 474. A change with no confirmed end holds its unit

Status: accepted · 2026-12-26. Every decision is of the lead. The owner decisions that they carry out are in ADR 368 and ADR 439

Changes:

- Extends ADR 439 decisions 1 and 16: a stored hold on the unit is the fence, and a restore keeps it and its release.
- Extends ADR 368 decision 4: the held address set is a hold with a scope, and the whole unit is an interim state.
- Extends ADR 28 decision 6: one more route releases a hold, because the tools cannot send a reason.

Changed by:

- ADR 481 changes decision 2: a signed result ends the hold only when the server has the durable final state of the attempt. A missing or refused final state keeps the hold, even after an exit code of the tool.

## Context

ADR 439 (owner) keeps the state lock of an apply that gave no signed result, until a person releases it. An
apply that holds only an apply claim has no state lock. For that apply, ADR 368 decision 4 (owner) holds the
address set of the claim. The two decisions have another release and another reach. ADR 439 does not name
ADR 368. On 26 December 2026, the server had neither hold: the apply claims of a job ended with the job, and
the next apply could start.

A code path that sets a hold at the end of a job can be forgotten. A job can end in many ways, and some of
them run no code at all, for example when the only runner dies.

## Decision

1. **The hold starts with the step (lead, 2026-12-26).** The server stores the hold in the transaction that
   records the start of a step that changes resources. The key holds the stable ID of the unit. The hold
   survives the job, its claims and a lock that the tool released.
2. **What ends it (lead, 2026-12-26).** A signed result in time ends the hold, when each changing step that
   began has an end record with an exit code of its own process and the server stored the durable final state
   of the attempt. This applies to a success and to a failure. The hold stays after a step with no end record,
   a step that a signal ended, a step whose process the launcher lost, and a result that says that the lease
   was lost. This is a reading of ADR 439 decision 1. ADR 481 decision 1 adds that a missing or refused final
   state keeps the hold, and a kept or lost recovery file keeps it too. A refresh cannot clear it.
3. **Two scopes (lead, 2026-12-26).** Both owner decisions apply as they are written.
   - The apply held the state lock: the hold is on the whole unit. The release needs `unit:write-forced`
     (ADR 439 decision 16).
   - The apply held only an apply claim: the hold is on the address set of the claim. An apply claim that
     shares no address with it goes on (ADR 368 decision 4).
   - The address set is not known or not complete: the hold is on the whole unit. A set that a caller sent and
     that the server did not derive from the stored plan is not known.
   - For each scope, the outcome of the job is unknown, and the alert and the banners of ADR 439 decision 15
     apply.
4. **The interim state (lead, 2026-12-26).** ADR 368 decision 4 does not change. The first change holds the whole
   unit for each runner job, and each release needs `unit:write-forced`. The reason is that the server takes each
   address set from the caller today. The change `openspec/changes/change-hold-address-set` ends this state: it
   adds the hold on an address set, its release with `unit:manage` and its end by a refresh job. Milestone 8
   needs that change, and the first release does not. A plan-only refresh never ends a hold.
5. **The release (lead, 2026-12-26).** Only a person releases a hold, with a reason and an audit entry. A job
   token never does. The release of a hold on the whole unit also does what a force-unlock does, with the
   new lineage of ADR 44 decision 1. The server refuses it while another holder has a state lock or a live apply
   claim, because the new lineage would refuse the last upload of that holder.
6. **One more release route (lead, 2026-12-26).** ADR 28 decision 6 says that the server adds no other
   force-release route. `tofu force-unlock` and `pulumi cancel` cannot send a reason, and an apply claim
   leaves no lock that they could release. So the server has one tool-neutral route. On a held unit, both
   commands get a refusal that names the command of the release.
7. **A restore (lead, 2026-12-26).** A restore keeps each hold of the installation, and each release. A hold
   of the backup comes in only when the installation has no record of it. So a released hold does not come
   back, and a new installation gets the holds of the backup. The result of the restore lists the held units.

## Not decided here

- **A state that a tool could not save.** ADR 481 decides this question. A tool that ends with an exit code of
  its own and leaves `errored.tfstate`, or whose last state save the server refused, keeps the hold. The server
  can keep the encrypted recovery file of the attempt and a person can store a timely whole-workspace file once,
  after reconciliation. A late file serves only as evidence.
- **The claim of the local wrapper.** ADR 368 decision 4 covers it too. It has no job and no recorded start. No
  change builds its hold yet.
- **A refresh that finds too little.** A refresh reads only the resources that are in the state. It does not
  find a resource that the lost apply made, and it still ends a hold on an address set. ADR 368 decision 4
  (owner) says so. The documentation names this case.

## Consequences

- One lost apply stops each change of its unit until a person acts. Until the later change, this applies also
  to applies that share no address with it.
- An end that nobody thought of leaves the hold in place. The mistake is a hold too much, and never one too few.
- A tool that returns an exit code from 129 to 159 by itself keeps the hold, because the server reads it as a
  signal.
