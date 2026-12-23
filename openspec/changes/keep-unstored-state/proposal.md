Issue: #6106.

## Why

**Persona: developer.** A developer applies an OpenTofu workspace on a runner. The
provider makes the resources. Then the last upload of the state fails, or the
server refuses it. OpenTofu writes the new state to `errored.tfstate` in its
working directory and ends with the exit code 1. This file is then the only
record of the new resources.

Today the file is lost:

- `git grep -n 'errored' origin/main -- pkg/launcher pkg/runner internal/api/runnerapi`
  gives no line. The launcher does not look for the file and does not name it.
- On Kubernetes, the checkout is a new `emptyDir` (`pkg/launcher/pod.go`, read
  only), so the file goes away with the pod.
- On a machine runner, the file goes away with the work directory.

The stored state is now older than the real resources. The next apply, also an
automatic one, can make the same resources a second time.

The user path:

1. **Job page or API.** The job ended as failed. It says that a state was not
   stored, with the size and the SHA-256 of the kept file.
2. **Workspace page or API.** The workspace is locked. It names the job and the
   reason. No other apply starts.
3. **API or CLI.** The developer downloads the file and compares it with the
   infrastructure.
4. **API or CLI.** A person with `unit:write-forced`, `unit:write` and a fresh
   authentication releases the lock. They say if the server stores the kept file as the next state version, or refuses it.

| Error | What the person reads | What helps |
| --- | --- | --- |
| The file is above the limit of a state upload. | `the state of the apply is lost: the file has <size> bytes, SHA-256 <hash>, and the limit is <limit>` | Examine the infrastructure, then import the resources. |
| The upload of the file failed. | `the state of the apply is lost: the server did not accept the file` | The same. |
| The state changed after the job. | `409`: the current version is not the last one that the job read or wrote | Download the file and compare it by hand. |

## What Changes

- After a step that changes resources, the launcher looks for `errored.tfstate`
  in the directory of the step. It uploads the file over the job session.
- The server seals the file and ties it to the job, the step and the claim. It is
  not a state version.
- The lock of the workspace stays held after such a job, as after a result that
  arrived late.
- The audited force-unlock of such a workspace takes a choice: store the file as
  the next version, or refuse it.
- A person can download the file. A job token cannot.
- The log names the file, its size and its hash. It never holds its content.

Out of scope:

- Pulumi. Its CLI writes no such file.
- A copy on the host of a machine runner. The file can hold secret values in plain
  text.
- The state that OpenTofu prints when it cannot write the file. See the design,
  "A state in the output".

The code starts after the server part of ADR 439 (the hold and the late window) is
on main.

## ADR check

- ADR 439 (accepted; current rule: this ADR).
  - Decision 1 (owner): "The fence of an apply or a destroy starts at its
    recorded start. It ends when the signed result arrives." **This change
    needs an exception.** The result arrives (exit code 1), and the lock must stay.
  - Decision 3 (owner): "the job keeps its recorded result". It agrees: the job
    stays failed. This change does not use the outcome unknown, because the
    outcome is known.
  - Decision 16.2 (owner): "the state lock stays held until a person examines the
    infrastructure and releases it". Its reason is "the apply can lose its last
    state write after the lease expired". The same loss occurs here before the
    lease expires. This change extends the rule to that case.
  - Decision 16.3 (owner) and 17 (lead): the release needs `unit:write-forced`, and
    the job gets the alert and the banners. It agrees.
- ADR 44 (accepted; current rule: this ADR, with ADR 239 and 335). Decision 1: "Its
  content is the current state with a new lineage and serial 1 more than the
  current serial." **This change extends it:** with the choice "store", the content
  is the kept file. Without this, the hint of OpenTofu fails: after the release,
  the lineage is new, and the server refuses `tofu state push errored.tfstate`.
  The ADR has no decision with the tag "(owner)". The lead decided this extension on
  23 December 2026 (lead).
- ADR 26 decision 3 (accepted): a new version "needs a higher serial than the
  current state". It agrees: the server sets the serial. For a client-encrypted
  file, the server cannot, and the check applies to the serial of the file.
- ADR 240 decision 1 (product manager): "A state download by a person is a
  reveal". It agrees: the download writes an entry of the kind `reveal`.
- ADR 227 (accepted): a secret reveal needs a fresh authentication. It agrees.
- ADR 302 decision 2 (owner) and ADR 368: under a claim, other jobs can write the
  same state. The choice "store" refuses a file whose base is not the current
  version, so it never removes the change of another job.
- ADR 250 (owner, defense in depth): see "Layers" in the design.

Conflict with an owner-tagged ADR: decision 1 of ADR 439 needs one sentence. See
the open question.

## Open questions

1. ADR 439 decision 1 says that the fence ends when the signed result arrives.
   Proposed sentence: "When the result says that the last state was not stored, the
   lock stays held as in decision 16.2." Decides: the project owner, because
   decision 1 has the tag "(owner)".

Questions considered:

- Who decides that the server keeps the file? The lead decided it on
  23 December 2026 (lead). No ADR speaks about this file.
- How long does the server keep it? As long as the job. While the workspace is
  still blocked because of this job, the retention does not remove it (lead).
- Is the outcome of the job "unknown"? No. The exit code is known. The hold does
  not need another outcome.
- Does a state with client encryption reach the server in plain text? No.
  OpenTofu 1.10.10 and 1.12.12 write the file with the encryption of the state:
  `statemgr.NewFilesystem("errored.tfstate", b.encryption)` in
  `internal/backend/local/backend_apply.go`.
- Can a step forge the file? Yes. A step of the job can write any file. So the file
  is untrusted, it never becomes a version without a person, and the job names it as
  the file that the step left. A step that forges it can only keep the lock held.
- Is there a file from an earlier run? The checkout of each phase is new. A file
  that the source holds is there before the step starts, and the launcher does
  not report it.
- An adversarial second pass by a model of another provider did not run: this
  session has no access to one.
