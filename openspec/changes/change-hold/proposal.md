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
  signed result of that phase, in time, removes it. Else it stays until a person releases it.
- Each write path that takes a state lock or an apply claim refuses while the hold blocks the unit.
  Reads and plans go on.
- The job document gets the outcome, its reason code and the hold. A new notification has the
  severity critical.
- A finish with `leaseLost` keeps the hold, also when the claim is still live on the server.

Out of scope:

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
    The hold is that fence as a stored row. It agrees, except for open question 1.
  - Decision 2 (lead): one outcome, unknown; "End not confirmed" is a reason of it. It agrees.
  - Decision 3 (owner): "the job keeps its recorded result." It agrees: a hold never changes a result.
  - Decision 15 (owner): "a separate event with a high severity", and a banner on both pages. It agrees.
  - Decision 16.2 (owner): "the state lock stays held until a person examines the infrastructure and
    releases it." 16.3 (owner): "The release is the audited force-unlock with `unit:write-forced`". It
    agrees.
  - Decision 17 (lead): the release needs `unit:write-forced` for both tools; "The cancel of a Pulumi
    update that runs normally keeps `unit:write`." It agrees.
- **ADR 302** decisions 1 and 2: concurrent applies on one state hold a claim each. It agrees: a hold
  does not stop a claim that was live before the hold.
- **ADR 239** (its title is the rule): a force-unlock needs `unit:write-forced` on every OpenTofu
  route. It agrees.
- **ADR 28** decision 6, changed by ADR 239 and ADR 439: the cancel route of a Pulumi update. It
  agrees with the current rule.
- **ADR 100** decisions 7, 9 and 14, changed by ADR 439: the outcome is unknown and not failed. It
  agrees: `state` stays `failed`, and a separate field has the outcome, as `operation-lifecycle` says.
- **ADR 362**: a stored reference uses the stable ID. It agrees: the key is the unit ID.

A conflict with an owner-tagged decision is possible in open question 1 only.

## Open questions

1. **A signed failure in time (the owner, through the lead).** `tofu apply` ends by itself with the exit
   code 1, for example because of a quota. The launcher reports it in time, with a signed finish. Does
   the hold stay?
   - ADR 439 decision 1 (owner) says that the fence ends when the signed result arrives.
   - The lead asked for a hold after "any finish in a changing operation without a signed success". Then a
     person with `unit:write-forced` must act after each apply that fails.
   - Proposal: the hold ends when each changing step that began has an end record with an exit code of
     its own process. It stays when a step has no end record, or when a signal ended it. A killed apply
     is then held, and a normal failure is not.
2. **A restore (the owner).** Does a hold that started after the backup stay after the restore of that
   backup? Does a hold that a person released after the backup come back? This belongs to the open
   question on freezes and locks after a restore. The design names the two forms and what each costs.
