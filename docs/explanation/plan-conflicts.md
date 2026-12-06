# Plan conflicts

This page explains when two plans on one OpenTofu workspace can apply at the
same time. The checker proves that two plans are disjoint. No route calls the
checker yet: the register route of an apply claim still refuses each
replacement, so an apply does not use the check today.

No command shows the reason of a conflict today: the checker answers each
conflict with one fixed reason, and no route shows that reason to a person.
The command below shows each resource change of the plan file `plan.tfplan`,
which is the plan that the checker reads:

```sh
tofu show -json plan.tfplan
```

## The closure of a replacement

A replacement gives an instance a new identity. Each instance that reads the
replaced instance can change too. The checker calls this set of instances the
closure of the replacement. A reference in the configuration, a `depends_on`
block and a dependency of the state each add an instance to the closure.

The plan that replaces an instance must change each instance of the closure.
The other plan must not touch an instance of the closure. When the checker
cannot prove each edge of the closure, the answer is a conflict.

## The reasons

The checker answers each conflict with one fixed reason. No route shows the
reason to a person today. The command that shows the plan that the checker
reads is `tofu show -json plan.tfplan`, for the plan file `plan.tfplan`.

| Reason | What it means | The command that shows the plan |
| --- | --- | --- |
| `closure-reaches-other-plan` | The closure holds an instance of the other plan, or the other plan reads one. A plan that touches an address of the other plan gives this reason too. | `tofu show -json plan.tfplan` |
| `closure-not-in-write-set` | An instance reads the replaced instance, and the plan does not change that instance. | `tofu show -json plan.tfplan` |
| `closure-unproven` | The checker cannot prove each edge of the closure. A delete and an operation kind that the checker does not know give this reason too. | `tofu show -json plan.tfplan` |

## Why an unproven closure is a conflict

A module output that the plan does not resolve can hide a reader. A data
source and a provider configuration can hide one too. The checker cannot prove
the closure in these cases, even when a person can see that the plan is safe.
So the answer is a conflict. The register route does not call the checker yet,
so this rule does not decide an apply today.
