# Choose settings before a preview

Build a private previewDecision before dispatch. Compare canonical resolved fields and source head, record policy provenance and recheck under the current fence before a grant. Evaluate trusted rules even for automatic mode. A reviewer sees both revisions, the exact settings difference, requested authority and each outstanding requirement. Never load a candidate rule or accept a mode from a branch.

## Execution and failure handling

Separate the decision to run a preview from the choice of settings. The
first decision retains fork and credential checks, validation, and all
applicable change.plan requirements. Evaluate the second under trusted
policy. If no candidate exists, use the trusted settings. If a selected
candidate is invalid, report the error. Never silently substitute defaults.

| Mode | Settings of the preview |
| --- | --- |
| Trusted | The trusted settings |
| Approval | The trusted settings, or the proposed settings after an explicit choice and consent |
| Automatic | The proposed settings, with the policy reason |

Automatic mode never applies to a fork or to an author without a stored
grant on the unit. Such a source waits as in approval mode, with a record.

A trusted choice cannot satisfy the proposed choice. No approval option
overrides an explicit denial. An emergency pass by itself has no effect on a
preview.

Bind the source head, unit, operation, choice and resolved settings to the
decision. Canonicalize keyed fields, preserve command order and record the
digest format version. Keep metadata revisions distinct from the digest.
At dispatch evaluate current policy, compare effective values and pin the
approved inputs under the fence. If the check races a change, retry the
decision before any grant. Require new consent on a material difference.
A profile revision can change without altering effective settings.
Include credential reference and declared access, never a secret hash.
Each change of a static secret value is material. Only a change that the
server can compare, for example the same role of a login block, keeps
consent.

## Design rules

Each rule fails closed. Each refusal and each wait writes an audit entry
with the reason. A refusal has the outcome denied.

1. **The mode.** The mode is a field of the unit settings. Only
   `PUT .../units/{unit_id}/settings` with `unit:manage` sets it. The stored
   value has the principal and the time of the change, and each change writes
   an audit entry. The API shows the effective mode and its origin. The
   decision reads the mode only from the stored unit settings. A mode or a
   selector in a file of the branch has no field in
   `proposedSettings` (operation-settings), so the decode refuses it.
2. **The phase kind.** The server derives the phase kind from the operation,
   never from a command. The job token of a preview phase is a token of a
   plan phase. Defense in depth: the backend refuses, with a token of a plan
   phase, each state write, each force unlock and each state operation of
   ADR 310, and writes a denied audit entry. The token can take and release the
   lock or the update lease of its own plan only (ADR 224 decision 16). It does not rely on
   the phase kind of the job, so a proposed command such as
   `run --all apply -auto-approve`, `state rm` or `force-unlock` fails at
   the backend alone.
3. **The pool, the identity and the network access.** They come from the
   trusted source only. A proposed file that names them is refused by
   operation-settings. Defense in depth: the decision compares the pool, the
   identity and the network access of the candidate with the trusted values
   and refuses a difference. It does not rely on the decode.
4. **The ambient identity.** A preview of an untrusted ref gets an identity
   only when the identity carries the equivalent of "allowed for untrusted
   previews". Otherwise the preview runs with no identity. The decision
   never calls `runner.ServiceAccountFor` with an empty service account for
   such a preview, so the default service account of the pool is never the
   fallback. If the flag is removed between the decision and the dispatch,
   the recheck refuses.

## Contract

Use an unexported decision function in the job service. Its input has a
trusted mode, optional validated candidate, resolved context, current
independent gate results and prior consent. Only a constructor that receives
trusted policy results makes it. No request decoder populates it. The result is one of deny,
wait, use trusted or use proposed, with a reason and the applicable
context digest. A denial wins over a wait. Unknown modes, unresolved
references and missing independent results deny. Missing consent waits
when proposed settings require it. Keep the approved selection with the
decision so a trusted selection never upgrades to proposed on retry.

The independent results are named fields of the input. The constructor
refuses an input where one is missing:

1. `fork`: the source is not a fork, or it is a fork under the fork rules.
2. `authorGrant`: each pusher of the head has a stored grant on the unit.
3. `planPolicy`: the trusted `change.plan` rules and approval defaults.
4. `platformLimits`: the image, the pool and the resources are inside the
   limits of the pool.
5. `profileAccess`: the profile rules of ADR 409 for an unprotected ref.
6. `credentialFlags`: each entry carries the flags of ADR 413.
7. `identityFlag`: the identity carries the equivalent of "allowed for
   untrusted previews", or there is no identity.

A test can remove each one and see the denial.

Rechecking takes a prior decision and fresh verified inputs. Recompute
the digest from a versioned, length-delimited representation of the
resolved fields, sort map keys, and preserve list order. Compare the head
separately. Never reuse approval on mismatch. The same inputs must give
the same reason and selection across adapters. Return a decision to the
trusted caller, never mint a grant in this function.

The mode is the field `previewMode` of the unit settings, with the values
`trusted`, `approval` and `automatic`. The default is `trusted`. A value that
the server does not know is refused at the write, and denies the preview at the
read. Specify the fenced grant transaction in the integration change before
live wiring.
