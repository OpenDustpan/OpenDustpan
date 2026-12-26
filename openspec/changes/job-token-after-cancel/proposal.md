# What the job token of a canceled job can still do

Issue: #4843.

## Why

A **developer** cancels an apply that runs on the wrong branch. The guide `docs/guides/job-cancel.md` tells them what the job can still do. They expect that nothing new starts, and that the state has each resource that the tool already made.

On main, a job in the state `canceling` keeps its job token with all actions until the runner reports the end. It can get a new job token and open a new proxy session. A `pulumi` command writes with the lease of its update, and the server does not read the job at these requests. So a job that ended long ago can renew the lease and save state.

The user path does not change: the person sends the cancel, reads the job, and reads the audit log. A refusal answers 403 or 401 to the tool, and the guide gives the command that releases a lock that stays.

## What Changes

The project owner decided on 21 December 2026 (ADR 439 decisions 12 and 13): "On a user cancel, new steps and new credentials are refused at once. The job token can still write state under the lock that the job already holds, and unlock it, until the process ends or the grace passes. Everything else that the token could do is refused at once. A confirmed shutdown still revokes everything at once, and a transient failure to reach a controller never revokes."

The project owner decided on 22 December 2026 about the encryption for this last write. The question was: "Let a canceled apply finish encrypting for its own stack until the grace time ends?" The answer was "Yes".

1. A canceling job gets no new step, no new job token and no new proxy session.
2. Its job token writes state only under the lock that the job took itself, and releases this lock. Each other request gets a refusal and a denied audit entry.
3. The lease of a Pulumi update that a job started ends with the job and with the grace of its cancel.
4. The job token still encrypts values for the stack of the job, while a step of its apply phase runs and the grace did not pass.

### Not in this change

- The evidence that the pod ended, the outcome unknown, the late result and the grace of the runner pool. The change `operation-lifecycle` has them.
- The state that a canceled job ends in. The change `end-canceled-job-canceled` and ADR 464 have it.
- The read of the first state. A workspace with no state reads it before the first save, and the server refuses this read after the cancel. The guide names this limit.

## Usability

The person reads in one guide what the canceled job can still do and how long. What still costs time: when the tool does not save its state in the grace, the lock stays, and the person must check the resources and release it.

## ADR check

- **ADR 439 decision 12** (owner): "The server refuses new steps and new credentials at once. The job token can still write state under its own lock and release that lock, until the process ends or the grace of decision 9 ends". This change implements it. The encryption is a part of the write of the state of a stack, and the owner agreed to it on 22 December 2026.
- **ADR 439 decision 13** (owner): "The server revokes the job token and the credentials of the step at once when it confirms that the pod ended. An error of the contact with the cluster never causes a revocation." The token ends with the job. No code of this change reads an error of the cluster.
- **ADR 439 decision 9** (owner): the grace is a setting of the pool. This setting does not exist yet. Until `operation-lifecycle` adds it, the grace is `runner.SessionCancelBound`, the longest grace of a step and the time of the last report.
- **ADR 386 decision 4** (not owner-tagged): "It works only while the claim is live." It stays.
- **ADR 250** (owner), defense in depth: the token rule, the service, the store and the handler each refuse without the others.

The "Changed by" chains are in `docs/adr/INDEX.md`. ADR 439 changes ADR 101 and ADR 134 for the grace, and no later ADR changes its decisions 12 and 13.

## Open questions

none

Questions considered:

- Can a canceled plan write state? No. A phase without the apply decision writes no state, with or without a cancel. It can release its lock.
- Which lock is the lock of the job? The lock that names the job token of this job. A lock of a person or of another job is not one, also when the same person started both.
- What does the server do when it cannot read the job? It refuses the request with an error that is not a denial, and it changes nothing.
- What does the server do when the body of a write takes longer than the grace? It asks about the job again after the body, and stores nothing.
