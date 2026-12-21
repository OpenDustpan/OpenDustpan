# 437. What an approved Pulumi apply promises, and its oldest CLI

Status: accepted · 2026-12-21. Records three decisions of the project owner of 21 December 2026 on the apply of an approved Pulumi plan on a runner. The points marked (PM) are readings of the PM, and the owner accepts them with the merge.

Changes:

- Changes ADR 102 decision 7: the last sentence of the decision does not apply to a Pulumi apply. Decision 2 below has the new rule.
- Extends ADR 102 decision 2: the part `plan-apply` of a Pulumi plan always has the flag `secret`.
- Extends ADR 102 decision 7: a destroy binds to the state version, and an apply has an oldest Pulumi CLI version.
- Extends ADR 299 decision 9: the approval of a Pulumi plan shows each property that the plan leaves unknown.

## Context

ADR 102 decision 7 lets a runner apply an approved Pulumi preview with
`pulumi preview --save-plan` and `pulumi up --plan`. ADR 299 decision 9
gives such an approval the level L1, the set of operations, and refuses L2
for Pulumi until the Pulumi CLI marks update plans stable.

On 21 December 2026 we tested what the Pulumi CLI does with a saved plan. We
used the real CLI versions 3.200.0, 3.250.0, 3.262.0, 3.268.0 and 3.282.0, a
local file backend, and a Node.js program with a dynamic provider that logs
each create, update and delete. A runner and the OpenDustpan server were not
part of the test.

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

- **Secret values in the saved plan.** The CLI encrypts a value that the
  program marks as secret. The plan also holds the outputs of each resource
  that existed before. When a provider computes an output from a secret and
  does not mark it, the plan holds it in plain text. We saw this on 3.200.0,
  3.250.0, 3.262.0 and 3.282.0.

The last sentence of ADR 102 decision 7 is: "OpenDustpan never lets an update
make a change that no person approved." It promises more than the Pulumi CLI
can give. The PM gave the owner three questions with a recommendation for
each one. The owner answered:

```text
"Yes to all three"
```

## Decision

1. **How a Pulumi apply binds to its approval (owner).** The plan phase runs
   `pulumi preview --save-plan`. The apply phase runs `pulumi up --plan` with
   that file, on the same commit, and the runner checks the hash of the file
   first. The server refuses the apply when the state version of the stack
   changed after the preview. It checks this at the dispatch, and again when
   the update starts. A destroy has no plan file: its approval binds to the
   state version, with the same two checks. This is the level L1 of ADR 299
   decision 9, and not L2.
2. **What the platform promises (owner).** This text replaces the last
   sentence of ADR 102 decision 7 for a Pulumi apply:
   - The apply makes no operation that the approved plan does not hold, and
     sets no known property to another value than the plan. When the program
     asks for one, the Pulumi CLI stops the update and the job fails. The
     changes before the stop stay.
   - A property that the plan leaves unknown can get any value.
   - What the program does outside its resources is not part of the plan, and
     no approval limits it.
3. **The approver sees what the plan leaves unknown (owner).** The approval
   of a Pulumi plan shows each property that the plan leaves unknown, with
   its resource. The approver decides. The server does not refuse such a plan,
   and there is no strict option for now.
4. **An apply needs the Pulumi CLI 3.262.0 or newer (owner).** A runner
   refuses an apply with an older CLI before the apply runs. The error names
   the version that it found, and the fix. A preview runs with every
   version. A destroy is an apply for this rule (PM).
5. **A plan that the server cannot read is not a plan with no unknown
   property (PM).** When the server cannot read the saved plan, the approval
   says that the unknown properties are not available.
6. **The saved plan always counts as secret (PM).** The part `plan-apply` of
   a Pulumi plan always has the flag `secret` of ADR 102 decision 2.

## Consequences

- A person who approves a Pulumi plan knows which values are open. A first
  deployment often has many of them, for example the address of a new
  database.
- A team that keeps an older Pulumi CLI gets previews on a runner, and no
  applies. It can still run `pulumi up` outside a runner.
- The exit test of milestone 5 runs `pulumi up` and `pulumi destroy` on a
  runner from 3.262.0 on. The older versions of its matrix prove the
  refusal.
- The CLI marks `--save-plan` and `--plan` as a preview feature. A new CLI
  version can change what a plan stops. The e2e suite must test, for each
  version of its matrix, that the CLI stops an operation outside the plan.

## Not decided here

- The form in which the server gives the unknown properties to the console
  and the CLI.
- A strict option that refuses a plan with an unknown property.
- What happens to the level L2 when the Pulumi CLI marks update plans
  stable. ADR 299 decision 9 has the rule.
