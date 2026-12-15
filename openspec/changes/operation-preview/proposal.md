# Choose settings before a preview

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

A sole operator wants automatic previews. A reviewer needs to distinguish permission to run code from permission to try a new image.

## What changes

Build a private previewDecision before dispatch. Compare canonical resolved fields and source head, record policy provenance and recheck under the current fence before a grant. Evaluate trusted rules even for automatic mode. A reviewer sees both revisions, the exact settings difference, requested authority and each outstanding requirement. Never load a candidate rule or accept a mode from a branch.

## Impact

Use operation-settings. Test the decision before work becomes claimable and again before launch. The existing jobgate adapter handles later approvals. Show the outcome and reason in the API and console. Let an operator
check pool availability with `opendustpan runner pools list --namespace acme`.
Link the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 417 decisions 1–3 (owner), “Separate sources” and “Provenance”, extends ADR 411 decision 4 (owner), “One source for each unit”. ADR 418 extends decision 2 for execution settings only.
- ADR 418 decisions 1–4 (owner and owner direction), “Three modes” and “Independent checks”, extends ADR 353 decision 4 and ADR 413 decision 2 (owner). Keep “A write entry never reaches a plan” and ADR 409 decision 1 (owner), “opens no profile” under none.
- ADR 225 decision 4 (owner) with 286, 299, 385 and 409 limits an exemption to “that default only”. ADR 373 decision 3 (owner) limits a pass to “one use”. Neither supplies a blanket preview bypass.

## Scope of this change

Implement the internal decision and recheck over verified inputs. The caller
must supply a verified exemption for this rule or none. Default to none.
The identity adapter that produces that proof and any emergency route need
separate review before exposure. Neither is required to evaluate the three
modes. This change adds no external action, stored permission or bypass.

## Open questions

none

ADR 418 decides the default, the automatic choice, independent restrictions
and the effect of a changed context. Unavailable identity evidence never
qualifies for exemption. The internal decision accepts no emergency pass.
