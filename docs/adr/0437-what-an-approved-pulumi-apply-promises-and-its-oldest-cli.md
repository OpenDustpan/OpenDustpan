# 437. What an approved Pulumi apply promises, and its oldest CLI

Status: accepted · 2026-12-22, by the project owner. Records three answers of the owner. The answer of 21 December 2026 is on three questions about the apply of an approved Pulumi plan on a runner. The two answers of 22 December 2026 are on the reset of an approval. The points marked (lead) are decisions of the project lead.

Changes:

- Changes ADR 102 decision 7: the last sentence of the decision does not apply to a Pulumi apply. Decision 2 below has the new rule. The approval of a Pulumi destroy binds to the state version, and not to a part hash.
- Extends ADR 102 decision 2: the part `plan-apply` of a Pulumi plan always has the flag `secret`. The plan of a Pulumi destroy has the part `plan-display` only.
- Extends ADR 102 decision 7: an apply has an oldest Pulumi CLI version.
- Extends ADR 299 decision 9: the approval of a Pulumi plan shows each property that the plan leaves unknown.
- Changes ADR 299 decisions 9 and 11: at each level, the approval of a Pulumi destroy binds to the state version. A new version resets it.
- Changes ADR 299 decision 11: for a Pulumi plan, a new unknown property also resets an approval at L1.

## Context

ADR 102 decision 7 lets a runner apply an approved Pulumi preview with
`pulumi preview --save-plan` and `pulumi up --plan`. ADR 299 decision 9
gives such an approval the level L1, the set of operations, and refuses L2
for Pulumi until the Pulumi CLI marks update plans stable.

On 21 December 2026 we tested what the Pulumi CLI does with a saved plan. We
used the real CLI versions 3.200.0, 3.250.0, 3.262.0, 3.268.0 and 3.282.0, a
local file backend, and a Node.js program with a dynamic provider that logs
each create, update and delete. A runner and the OpenDustpan server were not
part of the test. For the case of secret values in the log, we also used
3.253.0, 3.255.0, 3.257.0 and 3.259.0.

| Case: the difference between the approved plan and the apply | All five versions |
| --- | --- |
| No difference | applies |
| A new resource, another known property value, an update that was not planned | stops |
| A replace that was not planned, also when only the provider asks for it | stops |
| A delete that was not planned, or a planned create or delete that does not happen | stops |
| Another configuration value, another secret value, another output | stops |
| An empty plan file | stops |
| A state that another update changed, or a drift that a refresh finds | stops |
| A property that the preview showed as computed gets any other value | **applies** |

The tests also show these limits:

- **An unknown value.** The preview showed a property as computed. The apply
  gave it the value `HOSTILE` and ended with exit code 0, on all five
  versions. When the program also dropped the dependency of the property,
  3.200.0 to 3.268.0 stopped the update and 3.282.0 did not.
- **A stop is not a rollback.** The CLI compares each resource when the
  program registers it. A change before the stop stays. In one test the CLI
  made `a=1`, and then it refused `b`.
- **The program runs again.** The apply runs the program of the team one more
  time. The plan limits the resources, and not what the program does by
  itself, for example a request to a service.
- **A destroy has no saved plan.** `pulumi destroy --yes --skip-preview`
  deleted each resource of the current state, also a resource that another
  update added after the preview of the destroy. It did not run the program.
  We tested this on 3.200.0, 3.250.0, 3.262.0 and 3.282.0.
- **Secret values in the log.** When a secret value differs from the plan,
  3.200.0, 3.250.0, 3.253.0, 3.255.0, 3.257.0 and 3.259.0 print both values
  in plain text in the error. 3.262.0, 3.268.0 and 3.282.0 mask them. We did
  not test 3.260 and 3.261. The runner masks the secrets of the profile
  before it sends a log chunk (ADR 101 decision 10). It cannot know a secret
  value that the program makes.

- **An unknown value that is secret.** The preview JSON and the saved plan
  show it as unknown, and not as a secret. We saw this on 3.200.0, 3.262.0 and
  3.282.0, for a secret of the program and for a secret output of a resource.
  Another test of the project saw `[secret]` for such a value on 3.262.0. We
  do not know the difference between the two programs.
- **Secret values in the saved plan.** The CLI encrypts a value that the
  program marks as secret. The plan also holds the outputs of each resource
  that existed before. When a provider computes an output from a secret and
  does not mark it, the plan holds it in plain text. We saw this on 3.200.0,
  3.250.0, 3.262.0 and 3.282.0.

The last sentence of ADR 102 decision 7 is: "OpenDustpan never lets an update
make a change that no person approved." It promises more than the Pulumi CLI
can give. The lead gave the owner three questions, with these recommendations:

- **a.** Change that sentence to what the tests show. The apply uses the
  saved plan, its hash, the same commit and the state version. A destroy
  binds to the state version. The level is L1 (decisions 1 and 2).
- **b.** Refuse an apply on a runner with a Pulumi CLI older than 3.262.0, and
  keep the preview open for each version (decision 4).
- **c.** Show the unknown properties and let the approver decide. A strict
  option would block most first deployments (decision 3).

The owner answered:

```text
"Yes to all three"
```

On 22 December 2026 the lead asked the owner one more question: to ask for an
approval again when a new Pulumi plan has an unknown value that the approver
did not see, also for a property that is newly masked. This changes ADR 299
decision 11. The owner answered yes.

On the same day the lead asked if this rule applies only to an approval of a
plan (L1), and not to an approval of a commit only (L0). The owner answered
yes.

## Decision

1. **How a Pulumi apply binds to its approval (owner).** The plan phase runs
   `pulumi preview --save-plan`. The apply phase runs `pulumi up --plan` with
   that file, and the runner checks the hash of the file first. The code is
   the planned commit, or a merged commit with the same tree (ADR 299
   decision 9). The server refuses the apply when the state version of the stack
   changed after the preview. It checks this at the dispatch, and again when
   the update starts. For an update, this is the level L1 of ADR 299
   decision 9, and not L2: the approval binds to the set of operations.
   A destroy has no plan file: its approval binds to the state version, with
   the same two checks. This holds at each level (lead).
   Each apply uses the saved plan of the latest plan phase (lead). When a new
   plan has the same set of operations, the approval stays (ADR 299 decision
   11), unless the plan has a new unknown property (decision 3 below). So an
   apply at L1 can use a known property value that the approver did not see.
   When the two parts of the plan differ, it can also make an operation that
   the approver did not see (decision 2).
2. **What the platform promises (owner. Details by the lead).** This text replaces the last
   sentence of ADR 102 decision 7 for a Pulumi apply:
   - With a CLI version that the e2e suite tests, the apply makes no
     operation that its saved plan does not hold, and sets no known property
     to another value than that plan. For a newer version, the CLI gives the
     same check, but we have no test of it. When the program asks for such a
     change, the Pulumi CLI stops the update and the job fails. The changes
     before the stop stay.
   - A property that the plan leaves unknown can get any value. With some CLI
     versions, it can also lose its dependency on another resource.
   - The approver reads the part `plan-display`, and the CLI enforces the part
     `plan-apply`. The plan step writes both. A hostile program could make
     them differ. The check that they agree is an opt-in setting (ADR 353
     decision 4), so with the setting off, the platform does not promise it.
   - A destroy deletes the resources of the state version that its approval
     binds to. The server checks that version. The CLI does not compare the
     destroy with its preview. The check of ADR 353 decision 4 cannot cover a
     destroy, because it has no `plan-apply`. A false `plan-display` can hide a
     resource that the destroy deletes.
   - These promises need a runner that works as designed. The runner checks the
     hash of the plan and the CLI version, and it starts the CLI. A runner that
     an attacker controls can skip them.
   - What the program does outside its resources is not part of the plan, and
     no approval limits it.
3. **The approver sees what the plan leaves unknown (owner. Details by the
   lead).** The approval
   of a Pulumi plan shows each property that the plan leaves unknown, with
   its resource. The list comes from the part `plan-display`, so it can miss a
   property when the two parts differ (decision 2). For this list, the server
   never opens the part `plan-apply` (lead). Only the opt-in check of ADR 353
   decision 4 reads that part. The approver decides.
   The server does not refuse such a plan, and there is no strict option for
   now.
   - **A new unknown property needs a new approval (owner, 22 December
     2026. Details by the lead).** This applies when a new plan leaves a property unknown that the approved plan did not show
     as unknown, also when the set of operations is the same. Each approval at L1 records the
     unknown and the masked properties that the approver saw. When the server
     cannot read this record, it asks for a new approval. The server names
     the resource and the property. A property that became known does not void
     the approval. The reason: nobody can decide about a property that they
     did not see.
   - **The rule is for L1 only (owner, 2026-12-22).** An approval at L0,
     also a review on the Git host, binds to the commit and not to a plan, so it
     does not get this rule. ADR 299 decision 3 has the level of such a review. So with such an approval, an apply can use
     an unknown property that the approver did not see.
   - **A masked value (owner, 22 December 2026).** `plan-display` can hide the
     value of a secret. The approval shows such a property as a secret that may be unknown. It
     never says that such a plan has no unknown property. For the rule above, a
     masked property counts as unknown. So a new plan that masks a property
     needs a new approval, unless the approved plan showed that property as
     masked or as unknown.
4. **An apply needs the Pulumi CLI 3.262.0 or newer (owner).** A runner
   refuses an apply with an older CLI before the apply runs. The error names
   the version that it found, and the fix. A preview runs with every
   version. A destroy is an apply for this rule (lead). When a job has an apply
   phase and its plan phase finds an older CLI, the job fails before it asks
   for an approval (lead). A plan job of a change order still runs and shows
   its preview. The server refuses the approval of that plan, and the error
   names the version and the fix (lead). The runner checks the version again
   before the apply.
5. **A plan that the server cannot read has no approval (lead).** When the server
   cannot read the unknown properties from `plan-display`, it refuses the
   approval and says why. It never shows such a plan as a plan with no
   unknown property.
6. **The saved plan always counts as secret (lead).** The part `plan-apply` of
   a Pulumi plan always has the flag `secret` of ADR 102 decision 2.
7. **The plan of a destroy has one part (lead).** A Pulumi destroy stores
   `plan-display` and no `plan-apply`. The approval binds to the state version
   (decision 1), and not to the text of `plan-display`: one state version gives
   one set of resources to delete. The server decides this from the
   operation that it recorded at the start of the job, and never from a value
   that the runner sends. An update whose runner reports a plan with no
   `plan-apply` stays refused, and so does each OpenTofu apply with no such
   part.

## Consequences

- A person who approves a Pulumi plan sees the properties that `plan-display`
  shows as unknown or masked. The list can miss a property (decision 3). A first
  deployment often has many of them, for example the address of a new
  database.
- A team that keeps an older Pulumi CLI gets previews on a runner, and no
  applies. It can still run `pulumi up` outside a runner.
- The reset for a new unknown property must exist before a user can start a
  Pulumi apply on a runner.
- The exit test of milestone 5 runs `pulumi up` and `pulumi destroy` on a
  runner from 3.262.0 on. The older versions of its matrix prove the
  refusal.
- The CLI marks `--save-plan` and `--plan` as a preview feature. A new CLI
  version can change what a plan stops. The e2e suite must test, for each
  version of its matrix, that the CLI stops an operation outside the plan.

## Not decided here

- How a change order holds the plan of a Pulumi destroy. ADR 191 decision 4
  puts two part hashes in its digest, and such a plan has one part.
- The saved plan of a Pulumi refresh (ADR 258).
- The form in which the server gives the unknown properties to the console
  and the CLI.
- A strict option that refuses a plan with an unknown property.
- What happens to the level L2 when the Pulumi CLI marks update plans
  stable. ADR 299 decision 9 has the rule.
