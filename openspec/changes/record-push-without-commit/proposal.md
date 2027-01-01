# A canceled push that made no commit ends canceled

Issue: #6247.

## Why

A **developer** edits a config value with a job that pushes directly to a branch, and cancels the job. The Git host refuses the push because of a branch rule, or the cancel arrives before the server sends the commit. Nothing changed, but the job reads `failed`, and its reason tells the developer to search the branch for a commit that does not exist.

The server knew the answer when it stopped. No record kept it, so the end of the job had to say "not known".

The user path does not change. The developer sends the cancel and reads the job. The errors of these two requests do not change.

## What Changes

1. The write-back executor records that a direct push made no commit. The record is written in the transaction that ends the claim.
2. A canceling job with this record ends `canceled`. A job that nobody canceled still ends `failed` with the message of the Git host, and has the record too.
3. The job in the API has the field `push`. Its `result` is `not-made` or `not-known`, and its `reason` tells why.

### Not in this change

- **A push with no clear answer.** The commit can still arrive for up to 30 minutes after the push began. The job ends `failed`, "not known". The server does not look again after that time.
- **A crash during the push.** The next claim does not know what the call of the lost claim did. The job ends `failed`, "not known".
- **A stop of the server that comes before the cancel.** The server gives the job back, and a next claim runs it. That claim cannot speak for the first one. The same is true when the server stops after the cancel, but before the run saw the cancel: the job then ends failed, not known.
- **The open of a review request.** The issue keeps this part.
- The console. It shows `reason` today. The view of `push` is a change of its repository.

## Usability

One read of the job now tells if the edit is safe to send again. What still costs time: for `not-known`, the developer must search the branch. The guide `docs/guides/job-cancel.md` lists the cases.

## ADR check

**ADR 464: A job that a person cancels before a change ends canceled.** Decision 1 (owner): "A job that a person cancels before it changes anything ends `canceled`." This change applies that rule to a push that made no commit. Decision 3 (made by the lead session, not owner-tagged): the job ends `failed` when "A direct push began and the job has no record of its delivery". Its consequences named this case as open: "the server has no record that says so". This change adds the record, and updates decision 3 and that consequence.

Decision 2 (not owner-tagged): "It never uses what the executor says about a change." It speaks of a runner. The write-back executor is a part of the server, and only its interface has the method. The runner protocol cannot reach it.

**ADR 101: Two executors.** Decision 3: a takeover searches for the trailer before a second commit. No conflict: the search stays.

**ADR 250: Defense in depth for security code** (owner). See the table in `design.md`. No conflict.

The "Changed by" chains are in `docs/adr/INDEX.md`.

## Open questions

none

Questions considered:

- Is an empty search a proof by itself? No. A call with no answer can still arrive, and a person can have removed the commit from the branch. So the claim must also know the answer to each of its own calls.
- Can a later claim write the record? No. It does not know the calls of the earlier claim.
- Does a refusal need the search too? Yes. The search guards against a Git host that made the commit and then answered with an error.
- Does the record need an audit entry of its own? No. The cancel has its entry, and the job is the record: it has the cause, the claim and the time, and a person can read it in the API.
