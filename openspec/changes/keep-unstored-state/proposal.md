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
2. **Workspace page or API.** The workspace is held. It names the job and the
   reason. No other apply starts. For a job with an apply claim, the hold covers only the instances of that claim.
3. **API or CLI.** The developer downloads the file and compares it with the
   infrastructure.
4. **API or CLI.** A person with `unit:write` and `unit:write-forced` stores the kept file as
   the next state version. This step is optional.
5. **API, CLI or OpenTofu.** A person with `unit:write-forced` releases the workspace with the
   audited force-unlock of today.

| Error | What the person reads | What helps |
| --- | --- | --- |
| The file is above the limit of a state upload. | `the state of the apply is lost: the file has <size> bytes, SHA-256 <hash>, and the limit is <limit>` | Examine the infrastructure, then import the resources. |
| The upload of the file failed. | `the state of the apply is lost: the server did not accept the file` | The same. |
| The job had an apply claim for a part of the state, or the workspace was released first. | `409` with the reason | Download the file and compare it by hand. |

## What Changes

- After a step that changes resources, the launcher looks for `errored.tfstate`
  in the directory of the step. It uploads the file over the job session.
- The server seals the file and ties it to the job, the step and the claim. It is
  not a state version.
- The workspace stays held after such a job, as after a result that arrived late.
- A new route of the jobs API stores the kept file as the next version. The hold stays until
  the force-unlock, whose rights and effect do not change.
- While nobody stored the file, the workspace document, the alert, the lock information of the HTTP
  backend, the answer of the force-unlock and its audit entry name the file.
- After a step left a file, the launcher starts no later step that changes
  resources, and the job fails.
- A person can download the file. A job token cannot.
- The log names the file, its size and its hash. It never holds its content.

Out of scope:

- Pulumi. Its CLI writes no such file.
- A copy on the host of a machine runner. The file can hold secret values in plain
  text.
- An apply on the machine of a person, with no runner. The file stays on that machine.
- The state that OpenTofu prints when it cannot write the file. See the design,
  "A state in the output".

The code starts after the server part of ADR 439 (the hold and the late window) is
on main.

## ADR check

- ADR 439 (accepted; current rule: this ADR).
  - Decision 1 (owner): "The fence of an apply or a destroy starts at its
    recorded start. It ends when the signed result arrives." **This change
    needs an exception.** The result arrives (exit code 1), and the hold must stay.
  - Decision 3 (owner): "the job keeps its recorded result". It agrees: the job
    stays failed. This change does not use the outcome unknown, because the
    outcome is known.
  - Decision 16.2 (owner): "the state lock stays held until a person examines the
    infrastructure and releases it". Its reason is "the apply can lose its last
    state write after the lease expired". The same loss occurs here before the
    lease expires. This change extends the rule to that case.
  - Decision 12 (owner): "The job token can still write state under its own lock and
    release that lock". It agrees: the job releases the lock of OpenTofu, and the hold
    is another record that this release does not end.
  - Decision 16.1 (lead): "The server accepts the signed result until the deadline".
    It changes ADR 133 decision 11 (owner), and it opens the finish only. **This
    change needs one more route in that window.** See open question 3.
  - Decision 16.3 (owner) and 17 (lead): the release needs `unit:write-forced`, and
    the job gets the alert and the banners. It agrees.
- ADR 44 (accepted; current rule: this ADR, with ADR 239 and 335). Decision 1: "Its
  content is the current state with a new lineage and serial 1 more than the
  current serial." It agrees: the person stores the file first, so the fence of the release
  has the content of the file.
- ADR 26 decision 3 (accepted): a new version "needs a higher serial than the
  current state". It agrees: the server sets the serial. For a client-encrypted
  file, the server cannot, and the check applies to the serial of the file.
  The same decision "needs the lock of the caller". **This change adds a case (lead):** the
  person has no lock, and the hold takes its place. The store needs `unit:write-forced` for it.
- ADR 335 decision 3 (owner) and ADR 224 decision 16: a write without the lock goes through the
  gate `state.write`, and "Its operation kind is `unlocked-write`." It agrees: the store meets
  that gate with that operation kind.
- ADR 302 decision 2 (owner): "The server merges each upload one resource instance at a time".
  It agrees: a kept file is a whole state, so the server refuses the store for a job
  with an apply claim for a part of the state.
- ADR 239 decision 4 (accepted): the release of a client-encrypted state "needs
  `unit:write-forced` and the effective forced-write switch". It agrees: the release does
  not change. The guide says that an administrator turns the switch on first.
- ADR 240 decision 1 (product manager): "A state download by a person is a
  reveal". It agrees: the download writes an entry of the kind `reveal`.
  Decision 7: a download "does not fall under the window of fresh authentication
  (ADR 56, ADR 227) now". It agrees: the download asks for none.
- ADR 227 decision 6: "An access token never gives a fresh authentication." So a
  required fresh step would refuse each command of the CLI. This change asks for none.
  RFC 80 holds the question for a force-unlock and a download. Its answer applies to
  the two new routes too. ADR 385 decision 1 (owner) keeps the step off by default.
- ADR 302 decision 2 (owner): "The server refuses overlapping claims before
  anything runs." It agrees: the hold of a job with an apply claim covers the
  instances of that claim, and a disjoint apply starts.
- ADR 368 decision 4 (owner): "An apply claim that ends with no final upload keeps its
  address set held." It agrees, and this change uses that hold. The hold ends when "a
  person with `unit:manage` clears it with a reason, or a refresh job of the unit
  ends." **The second part needs an exception.** See open question 2.
- ADR 250 (owner, defense in depth): see "Layers" in the design.

Conflicts with an owner-tagged ADR: ADR 439 decision 1, ADR 368 decision 4 and ADR
133 decision 11. Each needs one sentence. See the open questions.

## Open questions

1. ADR 439 decision 1 says that the fence ends when the signed result arrives.
   Proposed sentence: "When the result says that the last state was not stored, or the
   server refused the last state write of the job, the workspace stays held as in
   decision 16.2."
2. ADR 368 decision 4 says that a refresh job ends the hold of an ended apply claim. A
   refresh does not find the new resources that only the kept file names. Proposed
   sentence: "When the last state of the job was not stored, only a person ends the hold."
   The same decision gives the release to `unit:manage`, and ADR 439 decision 16.3 gives it to
   `unit:write-forced`. A change that is not on main yet gives each runner job a claim of the
   whole workspace. With it, both rules name the same hold. Proposed sentence: "When the claim covers the whole workspace, the
   audited force-unlock of ADR 439 decision 16.3 ends the hold."
3. ADR 133 decision 11, as ADR 439 changes it, accepts one signed finish after the
   lease. Proposed sentence: "In the same window, the server also accepts the state
   file that the step could not store, until the finish. It is not a state write. A force-unlock
   does not end this, so that the file is not lost." After a release, the file is only for reading.

Decides each of them: the project owner, because each decision has the tag "(owner)".

Questions considered:

- Who decides that the server keeps the file? The lead decided it on
  23 December 2026 (lead). No ADR speaks about this file.
- How long does the server keep it? As long as the record of the job (lead). ADR 100
  leaves the retention of that record open, and no sweep removes it today. A later
  sweep must keep a job whose hold is not ended. A redaction of the job does not cover the file: the
  file is no log.
- Is the outcome of the job "unknown"? No. The exit code is known. The hold does
  not need another outcome.
- Does a state with client encryption reach the server in plain text? No.
  OpenTofu 1.10.10 and 1.12.12 write the file with the encryption of the state:
  `statemgr.NewFilesystem("errored.tfstate", b.encryption)` in
  `internal/backend/local/backend_apply.go`.
- Can a step forge the file? Yes. A step of the job can write any file. So the file
  is untrusted, it never becomes a version without a person, and the job names it as
  the file that the step left. A step that forges it can keep the workspace held. A person who stores it with no
  check of the file would store false content, so the guide says to compare it first, and
  the audit entry names the hash. A step with a job token can write a false state today too.
- Is there a file from an earlier run? The checkout of each phase is new. A file
  that the source holds is there before the step starts, and the launcher does
  not report it.
- An adversarial second pass by a model of another provider did not run: this
  session has no access to one.
