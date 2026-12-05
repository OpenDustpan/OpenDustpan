# Plan conflicts

This page explains when two plans on one OpenTofu workspace can apply at the
same time. The server proves that the plans are disjoint. A plan that the
server cannot prove disjoint waits until the other plan ends.

The command below shows each resource change of the plan file `plan.tfplan`:

```sh
tofu show -json plan.tfplan
```

## The closure of a replacement

A replacement gives an instance a new identity. Each instance that reads the
replaced instance can change too. The server calls this set of instances the
closure of the replacement. A reference in the configuration, a `depends_on`
block and a dependency of the state each add an instance to the closure.

The plan that replaces an instance must change each instance of the closure.
The other plan must not touch an instance of the closure. When the server
cannot prove each edge of the closure, the answer is a conflict.

## The reasons

Each conflict result carries one fixed reason. The command that shows the plan
that the server read is `tofu show -json plan.tfplan`, for the plan file
`plan.tfplan`.

| Reason | What it means | The command that shows the plan |
| --- | --- | --- |
| `closure-reaches-other-plan` | The closure holds an instance of the other plan, or the other plan reads one. | `tofu show -json plan.tfplan` |
| `closure-not-in-write-set` | An instance reads the replaced instance, and the plan does not change that instance. | `tofu show -json plan.tfplan` |
| `closure-unproven` | The server cannot prove each edge of the closure. | `tofu show -json plan.tfplan` |

## Why an unproven closure takes turns

A module output that the plan does not resolve can hide a reader. A data
source and a provider configuration can hide one too. The server cannot prove
the closure in these cases, even when a person can see that the plan is safe.
So the apply takes turns, and the next plan starts after the first plan ends.
