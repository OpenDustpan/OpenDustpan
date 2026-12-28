# Merge OpenTofu state uploads

Each runner job registers an apply claim for the resource instances in its
plan. The claim names the base state version that the plan used. When the
job reads the current state, it gets that base, even after another job
commits. A caller without a claim reads the latest state.

Use the job credential when you create a state version. Upload the state
to the URL in the response. Keep that URL private. The server uses the job
from creation to find the claim. An upload cannot select another claim.

For example, two jobs plan from serial 4. One changes instance A and the
other changes instance B. The first upload commits serial 5. The second
upload keeps A and adds the change to B at serial 6. Both jobs can send
serial 5 in their state, because both start from serial 4. The server gives
each merged version its own serial. A retry with the same
content and upload URL does not add another version.

## If the upload fails

- For 409 `claim.ended`, `state-version.base-superseded` or
  `state-version.instance-conflict`, run `tofu plan` again from the latest
  state. Review the plan before you apply it.
- For 423 `state-version.whole-unit-locked`, wait for the other apply to
  finish. Use the workspace lock for a change that the server cannot merge.
  Examples include a provider or lineage change, a data resource, an
  encrypted state file and changes to top-level fields such as outputs. The
  apply of a strict claim can change data resources and outputs. See
  [Strict claims take turns](strict-case-takes-turns.md). When the message
  names a claim and a case, a strict claim holds the workspace.
- For 403 `state-version.upload-denied`, check that the upload URL belongs
  to this version. Do not reuse a URL for different content.
- For 422 `state-version.stale-serial`, the serial of the state is not higher
  than the serial of the last upload that this job committed under its claim.
  For the first upload, it is not higher than the serial of the base. An older
  or repeated state file can cause this. Upload the latest state of the job,
  or run `tofu plan` again.
- For 422 `state-version.invalid`, the upload is not valid state, or it
  changes an instance outside the claim of the job. The message names the
  instance. Run `tofu plan` again and apply only the planned instances.
  The message can also name two serials: the serial in the state document must
  be equal to the serial in the request that created the state version.
  OpenTofu sends equal serials. If you use another client, send the serial of
  the document.

The audit log records the holder of a verified upload that the server
refuses, also for an instance outside the claim. It also records a create
that the server refuses for its serial under a claim. If the capability check
fails, the installation audit log records `state-upload-capability`. It does
not record the URL. If the server cannot write the audit entry of a refusal,
the create or the upload answers 500 and the server stores no state version.
