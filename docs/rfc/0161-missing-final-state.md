---
rfc: 161
title: What ends a hold when the final state is missing
status: accepted
created: 2026-12-31
adr: 481
---

# What ends a hold when the final state is missing

Accepted in [ADR 481](../adr/0481-missing-final-state.md) on 31 December 2026.

OpenTofu can change resources, fail to save the state and leave the only
copy in `errored.tfstate`. Cleanup removes the directory of the step.

## Options

1. Accept a signed finish as proof of a save. Even exit code zero gives
   no evidence of the version that the server stored.
2. Let a refresh end the hold. A refresh can miss new resources that
   the current state does not name.
3. Keep the hold until a person reconciles the resources. Accept a
   signed upload of the file before the finish, even in the existing
   late window. This costs storage and requires a separate release.
   It preserves evidence without giving the launcher another state write.
   A person can install an eligible file under a whole-workspace hold.
   A late file serves only as evidence.

## Decision

The owner selected option 3. The restore fence still applies.
