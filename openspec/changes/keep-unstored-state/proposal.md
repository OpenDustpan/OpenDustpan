Issue: #6106.

## Why

**Persona: developer.** A developer applies an OpenTofu workspace on a runner. The
provider makes the resources. Then the last upload of the state fails, or the
server refuses it. OpenTofu writes the new state to `errored.tfstate` in its
working directory and ends with the exit code 1. This file is then the only
record of the new resources.

Runner applies stay disabled. The current launcher would lose the file:

- `git grep -n 'errored' origin/main -- pkg/launcher pkg/runner internal/api/runnerapi`
  gives no line. The launcher does not look for the file and does not name it.
- On Kubernetes, the checkout is a new `emptyDir` (`pkg/launcher/pod.go`, read
  only), so the file goes away with the pod.
- On a machine runner, the file goes away with the work directory.

The stored state is now older than the real resources. The next apply, also an
automatic one, can make the same resources a second time.

The recovery guide takes the developer through these steps.

1. Read “Final state missing. Further writes are blocked.” on the job page.
   Use `opendustpan job unstored-state show <namespace> <job> --attempt <attempt> --invocation <invocation>`
   to inspect the last durable version and the file status.
2. Check the workspace page or API. A released tool lock can leave a hold.
   A complete claim that the server derives can limit the hold to its addresses.
3. With state reveal rights, use the displayed read command. Compare the
   file, the stored state and the real resources. If the file was lost,
   unreadable or too large, use the same show command for the reason and
   reconcile the real resources explicitly.
4. Use the displayed store command only for a timely file under the
   original whole-workspace hold. On conflict, repeat the comparison.
   A late file serves only as evidence.
5. After reconciliation, use `opendustpan units release-hold --namespace NAME UNIT_ID --reason TEXT`.
   If the jobs changed, review the current holds again before release.

## What Changes

- The launcher uploads a new `errored.tfstate` before the finish.
  It stops later changing steps and reports failure.
- The server seals the original file and binds it to the invocation and
  attempt. A person can download it under state reveal controls.
- A missing or refused final state keeps the hold, even without a file.
  A manual recovery write and the release are separate audited actions.
- State retention protects the evidence independently of job logs.
  The job, alert and workspace show the recovery steps. No log holds the
  file that the launcher uploads; OpenTofu's own emergency dump to its
  output is a separate risk (ADR 481, issue #6105).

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

- ADR 439 (accepted, with ADR 481).
  - Decision 1 (owner): "The fence of an apply or a destroy starts at its
    recorded start. It ends when the signed result arrives." ADR 481 decision 1 adds the exception for missing final state.
  - Decision 3 (owner): "the job keeps its recorded result". A failed job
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
    It changes ADR 133 decision 11 (owner), and it opens the finish only. ADR 481 decision 2 also permits the signed recovery file.
  - Decision 16.3 (owner) and 17 (lead): the release needs `unit:write-forced`, and
    the job gets the alert and the banners. It agrees.
- ADR 459 changes ADR 439 decisions 6, 15 and 16: a restore refuses pre-swap
  signed writes after the swap, records verified late outcome metadata without
  changing restored history, and keeps an accepted recovery artifact under its
  original authorization boundary. It agrees: a restore fence precedes the
  late window, the recovery file is accepted only before that fence and the
  finish, and a preserve never reopens a recorded release or mutates restored
  history.
- ADR 44 (accepted; current rule: this ADR, with ADR 239 and 335). Decision 1: "Its
  content is the current state with a new lineage and serial 1 more than the
  current serial." It agrees: the person stores the file first, so the fence of the release
  has the content of the file.
- ADR 26 decision 3 (with ADRs 31, 44, 45, 220, 281, 368, 478 and 481)
  “needs the lock of the caller”. ADR 481 decision 5 (lead) permits a
  manual write under a whole-workspace hold. ADR 478 decision 1 (owner)
  says “Gaps are allowed.” Preserve the exact bytes and higher serial.

- ADR 335 decision 3 (owner) and ADR 224 decision 16: a write without the lock goes through the
  gate `state.write`, and "Its operation kind is `unlocked-write`." It agrees: the store meets
  that gate with that operation kind.
- ADR 302 decision 2 (owner): "The server merges each upload one resource instance at a time".
  It agrees: a kept file is a whole state, so the server refuses the store for a job
  with an apply claim for a part of the state.
- ADR 239 decision 4 requires “the effective forced-write switch” for a
  client-encrypted lock override. That override alone cannot release a
  hold. ADR 481 decision 4 requires a new lineage.

- ADR 240 decision 1 (product manager): "A state download by a person is a
  reveal". It agrees: the download writes an entry of the kind `reveal`.
  Decision 7: a download "does not fall under the window of fresh authentication
  (ADR 56, ADR 227) now". It agrees: the download asks for none.
- ADR 227 decision 6: "An access token never gives a fresh authentication." So a
  required fresh step would refuse each command of the CLI. This change asks for none.
  RFC 80 holds the question for a force-unlock and a download. Its answer applies to
  the two new routes too. ADR 385 decision 1 (owner) keeps the step off by default.
- ADR 302 decision 2 (owner): "The server refuses overlapping claims before
  anything runs." It agrees: only a complete claim that the server derives
  permits a disjoint apply.
- ADR 368 decision 4 (owner, with ADR 478 and 481) says “An apply claim
  that ends with no final upload keeps its address set held.” ADR 481
  replaces refresh and `unit:manage` for this hold.
- ADR 133 decision 11 (owner, with ADRs 204, 350, 386, 439, 450 and 481)
  says “The session lives as long as the claim.” ADR 481 permits the
  recovery upload in the late window without a lease extension.
- ADR 481 decisions 1 to 4 (owner) apply. “A late file serves only as evidence.”
  The hold remains until reconciliation and authorized release.

- ADR 250 (owner, defense in depth): see "Layers" in the design.

## Open questions

none

## Questions considered

The owner resolved the three conflicts on 31 December 2026 in ADR 481.
State retention governs the file even when the job log expires.

- Does missing state imply an unknown outcome? No. Keep the signed
  result when available. Without a result, apply ADR 439.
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
