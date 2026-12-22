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
upload keeps A and adds the change to B at serial 6. A retry with the same
content and upload URL does not add another version.

OpenTofu uploads the state more than once during a long apply. Each upload of
one apply can change the same instance again, for example when a replacement
deletes the instance first and makes the new one later. The server stores each
upload as a new version. It refuses an upload only when another run changed an
instance of the claim. A new attempt of the job after a lost runner counts as
another run.

## If the upload fails

- For 409 `claim.ended`, `state-version.base-superseded` or
  `state-version.instance-conflict` after an apply, follow the steps in
  [Save the state of an apply](#save-the-state-of-an-apply). If no apply ran,
  run `tofu plan` again from the latest state.
- For 423 `state-version.whole-unit-locked`, wait for the other apply to
  finish. Use the workspace lock for a change that the server cannot merge.
  Examples include a provider or lineage change, a data resource, an
  encrypted state file and changes to top-level fields such as outputs. The
  apply of a strict claim can change data resources and outputs. See
  [Strict claims take turns](strict-case-takes-turns.md). When the message
  names a claim and a case, a strict claim holds the workspace.
- For 403 `state-version.upload-denied`, check that the upload URL belongs
  to this version. Do not reuse a URL for different content.
- For 422 `state-version.invalid`, the upload is not valid state, or it
  changes an instance outside the claim of the job. The message names the
  instance. Run `tofu plan` again and apply only the planned instances.

The audit log records the holder of a verified upload that the server
refuses, also for an instance outside the claim. If the capability check
fails, the installation audit log records `state-upload-capability`. It does
not record the URL. If the server cannot write the audit entry of a refusal,
the upload answers 500 and the server stores no state version.

## Save the state of an apply

When the server refuses the last upload of an apply, the resources exist and
the stored state does not name all of them. OpenTofu writes its state to
`errored.tfstate` in the working directory and shows the status of the answer.

1. Keep `errored.tfstate`. Do not apply again. OpenTofu would make each missing
   resource a second time.
2. Wait until the job of the apply ended and no other run uses the workspace.
3. Save the stored state: `tofu state pull > stored.tfstate`.
4. Compare the resources: `tofu state list -state=errored.tfstate` and
   `tofu state list -state=stored.tfstate`. Compare the IDs also, with
   `tofu state show -state=<file> <address>`.
5. Look at the state versions of the workspace. If no other run stored a version
   after the start of the apply, push the file:
   `tofu state push errored.tfstate`. Do not use `-force`.
6. If another run stored a version, do not push the file. It does not hold the
   changes of that run. For an address with an old ID in the stored state, run
   `tofu state rm <address>`. Then bring in each missing resource with
   `tofu import <address> <id>`.
7. Run `tofu plan`. The plan must show no resource that already exists as new.
