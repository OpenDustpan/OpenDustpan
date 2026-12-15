# Choose settings before a preview

Build a private previewDecision before dispatch. Compare canonical resolved fields and source head, record policy provenance and recheck under the current fence before a grant. Evaluate trusted rules even for automatic mode. A reviewer sees both revisions, the exact settings difference, requested authority and each outstanding requirement. Never load a candidate rule or accept a mode from a branch.

## Execution and failure handling

Separate the decision to run a preview from the choice of settings. The
first decision retains fork and credential checks, validation, and all
applicable change.plan requirements. Evaluate the second under trusted
policy. If no candidate exists, use the trusted settings. If a selected
candidate is invalid, report the error. Never silently substitute defaults.

| Mode | No exemption | Trusted exemption for this rule |
| --- | --- | --- |
| Trusted | Protected settings | Protected settings |
| Approval | Explicit selection and consent for proposed settings | Proposed settings with an audited exemption |
| Automatic | Proposed settings with the policy reason | Same result |

A trusted choice cannot satisfy the proposed choice. Evaluate exemptions
on verified identities with a trusted rule. A forge comment by itself does
not prove exemption. Never let a user exempt a different author's changes
by merely rerunning the job. Decline an exemption when attribution is
uncertain. No approval option overrides an explicit denial. An emergency
pass by itself has no effect on a preview.

Bind the source head, unit, operation, choice and resolved settings to the
decision. Canonicalise keyed fields, preserve command order and record the
digest format version. Keep metadata revisions distinct from the digest.
At dispatch evaluate current policy, compare effective values and pin the
approved inputs under the fence. If the check races a change, retry the
decision before any grant. Require new consent on a material difference.
A profile revision can change without altering effective settings.
Include credential reference and declared access, never a secret hash.
Treat an opaque key replacement of unknown authority as material.

## Contract

Use an unexported decision function in the job service. Its input has a
trusted mode, optional validated candidate, resolved context, verified
exemption for this rule, current independent gate results and prior consent.
Only a constructor that receives trusted policy results can set the
exemption. No request decoder populates it. The result is one of deny,
wait, use trusted or use proposed, with a reason and the applicable
context digest. A denial wins over a wait. Unknown modes, unresolved
references and missing independent results deny. Missing consent waits
when proposed settings require it. Keep the approved selection with the
decision so a trusted selection never upgrades to proposed on retry.

Rechecking takes a prior decision and fresh verified inputs. Recompute
the digest from a versioned, length-delimited representation of the
resolved fields, sort map keys, and preserve list order. Compare the head
separately. Never reuse approval on mismatch. The same inputs must give
the same reason and selection across adapters. Return a decision to the
trusted caller, never mint a grant in this function.

No new public port, schema or route. Before live wiring, specify the
producer of verified exemption facts and the fenced grant transaction
in the integration change. A caller without exemption support uses none.

Use operation-settings. Test the decision before work becomes claimable and again before launch. The existing jobgate adapter handles later approvals.

## ADR check

- ADR 417 decisions 1–3 (owner), “Separate sources” and “Provenance”, extends ADR 411 decision 4 (owner), “One source for each unit”. ADR 418 extends decision 2 for execution settings only.
- ADR 418 decisions 1–4 (owner and owner direction), “Three modes” and “Independent checks”, extends ADR 353 decision 4 and ADR 413 decision 2 (owner). Keep “A write entry never reaches a plan” and ADR 409 decision 1 (owner), “opens no profile” under none.
- ADR 225 decision 4 (owner) with 286, 299, 385 and 409 limits an exemption to “that default only”. ADR 373 decision 3 (owner) limits a pass to “one use”. Neither supplies a blanket preview bypass.
