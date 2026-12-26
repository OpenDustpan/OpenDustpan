# Hold a unit after a change with no confirmed end

Issue: #4843. Extracts a part of (read only) `openspec/changes/operation-lifecycle/tasks.md`.

## Why

Omar is an on-call operator. The node of a runner disappears during an apply of the workspace
`shop-prod`. Nobody knows if the provider made the change. Today the job ends as failed, its apply
claim ends with it, and the next apply can start at once. An apply that held only a claim leaves
no lock at all. An apply that took the state lock leaves a lock, but a person can release it with no reason.

What Omar does after this change:

1. **API.** `GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}` shows the outcome `unknown` with the
   reason code `end-not-confirmed`, and the change hold of the unit.
2. **OpenTofu or Pulumi.** A new apply stops with: "Workspace shop-prod has a change hold: the end of
   the apply of job 4f2c is not confirmed. Examine the infrastructure, then run opendustpan units
   release-hold --namespace acme UNIT_ID --reason TEXT."
3. **API or CLI.** He examines the infrastructure and releases the hold with a reason. The call needs
   `unit:write-forced`. Without it, he gets 403, and the audit log has an entry with the outcome denied.
4. **Docs page.** `docs/guides/runners.md` gets the section "A change with no confirmed end".
5. **Console.** The page of the unit and the page of the job show the banner from the same API fields.
   The console is in its own repository.

## What changes

- The server stores a **change hold** on the unit ID when a step that changes resources starts. Only a
  signed result of that phase, in time, ends it. Else it stays until a person releases it.
- In this change, each hold is on the whole unit. ADR 368 decision 4 holds only the address set of an apply
  claim. Today the server takes that set from the caller and never compares it with the stored plan, so it
  does not know the set. A later change adds the scope (see "Out of scope").
- Each write path that takes a state lock or an apply claim refuses while a hold is on the unit. Reads and
  plans go on.
- The job document gets the outcome, its reason code and the hold. A new notification has the
  severity critical.
- A finish with `leaseLost` keeps the hold, also when the claim is still live on the server. The field
  comes with the change `launcher-late-result`, which must be on main first.

Out of scope:

- The hold on an address set, its release with `unit:manage`, and its end by a refresh job (ADR 368 decision
  4). It needs an address set that the server derives from the stored plan, as (read only)
  `openspec/changes/claim-register-uses-closure-check/proposal.md` reads it. No refresh job that writes state
  can start today: the only refresh that the server starts is a drift check, and it has only a plan.
  The change `change-hold-address-set` has it.
- The claim of the local wrapper. It has no job, so the server has no recorded start.

- The late window: a result that arrives after the lease, until the stored deadline (ADR 439
  decisions 5, 6 and 16.1). It is the next change. Until then the server answers `claim-lost`, and the
  hold stays. That is the strict side.
- A hold for a state that the server refused to store (#6107). The table can take a second cause. This
  change does not build one.
- An operation that runs on the machine of a person. It has no job, so the server has no recorded
  start.

## What blocks the first apply on a runner

| Blocker | Where |
| --- | --- |
| The refusal `job.no-resource-claim` | stays until the claim at the take, the state upload and this change are on main |
| The change hold | this change |

## ADR check

- **ADR 439** (accepted; its index row names no later change).
  - Decision 1 (owner): "The fence of an apply or a destroy starts at its recorded start. It ends when
    the signed result arrives. A failure inside the fence gives an unknown outcome. The state lock stays
    until a person examines the infrastructure and releases the lock with an audited force-unlock."
    The hold is that fence as a stored row. It agrees.
  - Decision 2 (lead): one outcome, unknown; "End not confirmed" is a reason of it. It agrees.
  - Decision 3 (owner): "the job keeps its recorded result." It agrees: a hold never changes a result.
  - Decision 15 (owner): "a separate event with a high severity", and a banner on both pages. It agrees.
  - Decision 16.2 (owner): "the state lock stays held until a person examines the infrastructure and
    releases it." 16.3 (owner): "The release is the audited force-unlock with `unit:write-forced`". It
    agrees.
  - Decision 17 (lead): the release needs `unit:write-forced` for both tools; "The cancel of a Pulumi
    update that runs normally keeps `unit:write`." It agrees.
- **ADR 302** decisions 1 and 2 (owner): "Concurrent applies are a feature of OpenDustpan." and "The
  server refuses overlapping claims before anything runs." It agrees: a hold does not stop a claim that
  was live before the hold.
- **ADR 368** decision 4 (owner; its index row names no later change): "An apply claim that ends with no
  final upload keeps its address set held. A new apply claim that overlaps the held set fails". "The hold
  stays until a person with `unit:manage` clears it with a reason, or a refresh job of the unit ends."
  This change is stricter for a runner job, until the later change adds the scope. It does not build the rule
  for the local wrapper. Main has no code for the held set. Decision 7 (owner) keeps the cases of the
  whole-unit lock, and this change adds none.
- **ADR 44** decision 1: "`force-unlock` writes a new state version" with a new lineage, so that the old
  holder fails. It agrees: the release does the same.
- **ADR 239** (its title is the rule): a force-unlock needs `unit:write-forced` on every OpenTofu
  route. It agrees. Decision 4: the release of a client-encrypted state also needs the forced-write switch.
  It agrees: the release keeps this check.
- **ADR 28** decision 6, changed by ADR 239 and ADR 439: "The server adds no other force-release route."
  The release route is a new one, so ADR 474 extends that decision. See question 4.
- **ADR 100** decisions 7, 9 and 14, changed by ADR 439: the outcome is unknown and not failed. It
  agrees: `state` stays `failed`, and a separate field has the outcome, as `operation-lifecycle` says.
- **ADR 362**: a stored reference uses the stable ID. It agrees: the key is the unit ID.

Conflict with an owner-tagged decision: no rule of an owner is taken away for good, but two parts of ADR 368
decision 4 wait for later changes: the smaller hold, and the hold of the local wrapper. ADR 474 says so.

## Open questions

none

The table gives the questions that have an answer. Each answer is a lead decision of 26 December 2026,
from the text of the owner decisions that it names.

| Question | Answer |
| --- | --- |
| 1. Does a signed failure in time hold the unit? | No, when each changing step that began has an end record with an exit code of its own process. ADR 439 decision 1 says that the fence ends when the signed result arrives. A step with no end record, a step that a signal ended, a step whose process the launcher lost, and `leaseLost` keep the hold. The same rule applies to a success, because a step that may fail can be killed in a phase that succeeds. |
| 2. What does a restore do with a hold? | It keeps the live holds, because only a person ends a hold (ADR 439 decision 16). The holds of the backup come in only when the installation has no row for them, for example a new installation. A hold that a person released stays released, so the release is stored on the row. The result of the restore lists the held units. |
| 3. Which rule applies to a runner job that held only a claim? | The lead gave the rule: ADR 439 when the apply held the state lock, ADR 368 decision 4 when it held only a claim, and the whole unit when the address set is not known or not complete. The server does not know the set today, because the caller sends it (`registerClaim` in the runner API). So this change holds the whole unit. |
| 4. Is a new release route allowed? | Yes. ADR 28 decision 6 says "The server adds no other force-release route" and has no owner tag. ADR 368 decision 4 needs a route that no tool has. The owner delegated that decision, so ADR 474 (lead) extends it. |

**A neighbor that this change does not decide.** A tool can end with an exit code of its own and fail to
save its state, for example with a file `errored.tfstate`. ADR 439 decision 1 ends the fence at the signed
result. ADR 368 decision 4 keeps the address set held after an apply claim with no final upload. The case
belongs to the open owner question on unsaved state (#6107). Until the answer, it does not end in silence: the
reason of the job says "no state was stored after the apply".
