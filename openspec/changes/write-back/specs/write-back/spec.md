## ADDED Requirements

### Requirement: Commit config edit

When a principal edits a config value of a unit through the API, the server SHALL commit the edit to the forge with one trailer that holds the job ID, and SHALL change no other key of the file.

#### Scenario: API edit commits with job trailer
- **WHEN** a principal with the write grant edits a config value of a unit through the API
- **THEN** the server writes one commit on the forge with the trailer Dustpan-Job holding the job ID, and the plan after the merge or the direct push shows the edited value

#### Scenario: The rest of the file stays
- **WHEN** the edited file has comments, other keys and its own order
- **THEN** the commit changes only the bytes of the edited values

### Requirement: Review request by default

When the unit settings name no delivery, the server SHALL commit to the new branch `dustpan/<job ID>` and SHALL open a review request into the branch of the code location. When the unit settings name `direct-push`, the server SHALL commit to the branch of the code location. The start route SHALL refuse a body that names a delivery.

#### Scenario: Default delivery opens a review request
- **WHEN** a principal edits a config value of a unit whose settings name no delivery
- **THEN** the branch of the code location does not change, and one review request from `dustpan/<job ID>` is open

#### Scenario: Direct push is an option
- **WHEN** the unit settings name `direct-push`
- **THEN** the commit is on the branch of the code location, and the server opens no review request

#### Scenario: A request cannot skip the review
- **WHEN** a start request holds the field `delivery`
- **THEN** the server answers 400 and starts no job

#### Scenario: A request cannot move the push
- **WHEN** a start request holds `edits` and a `location` or a `pool`
- **THEN** the server answers 400 and starts no job, also for a principal with `unit:define-steps`

### Requirement: The review request ends the wait

When the forge reports the merge of the review request of a job, the server SHALL read the review request from the forge and record the merge time in the job. When the review request closed with no merge, when it merged into a branch other than the branch of the code location, or when the merge does not hold the values of the edits, the server SHALL end the job as `rejected`. The server SHALL NOT decide on the event alone.

#### Scenario: Merge
- **WHEN** the review request of a job merges and a final state version of the unit arrives after the merge
- **THEN** the job ends `succeeded`

#### Scenario: Close with no merge
- **WHEN** a person closes the review request with no merge
- **THEN** the job ends `rejected`

#### Scenario: Merge into a different branch
- **WHEN** a person changes the target of the review request to a different branch and merges it
- **THEN** the job ends `rejected`

#### Scenario: Squash merge
- **WHEN** the review request merges as a squash or a rebase and the files at the merge commit hold the values of the edits
- **THEN** the job records the merge

#### Scenario: Merge before the record of the delivery
- **WHEN** the review request merges after it opens and before the job records it
- **THEN** the job records the delivery and the merge, and the server makes no second commit

#### Scenario: Forged report
- **WHEN** an event reports a merge and the review request is open on the forge
- **THEN** the job does not change

#### Scenario: Lost event
- **WHEN** the event of the merge does not arrive and the server starts again
- **THEN** one read of the review request records the merge

#### Scenario: Merge before a cancel
- **WHEN** the review request merged, the event did not arrive, and a person cancels the job
- **THEN** the job records the merge and the server refuses the cancel

#### Scenario: Cancel after a merge into a different branch
- **WHEN** the review request merged into a different branch, the event did not arrive, and a person cancels the job
- **THEN** the job ends `rejected` and records no merge

#### Scenario: Cancel while the forge does not answer
- **WHEN** a person cancels the job and the read of the review request fails
- **THEN** the job ends `canceled`, and when the review request merged, the audit log has one entry that names the merge commit

#### Scenario: Merge before an expiry
- **WHEN** the review request merged, the event did not arrive, and the wait of the job expires
- **THEN** the job records the merge and does not end `expired`, also at the next reconcile

### Requirement: The verification names its rule

After a final state version closed a write-back job, the server SHALL ask the Git host whether the commit of the state version has the change of the job. It SHALL use these rules in order: the commit contains the delivered commit, the commit contains the commit of the merge that the Git host names, and the files at the commit have the values of the edits.

#### Scenario: Squash merge
- **WHEN** a person merges the review request as a squash, and the state version comes from a commit that contains the merge commit
- **THEN** the job is `verified` and the API names the rule `merge-commit`

#### Scenario: Same values in a different commit
- **WHEN** the commit of the state version contains neither commit, and its files have the values of the edits
- **THEN** the job is `verified` and the API names the rule `content`

#### Scenario: State version with no commit
- **WHEN** the tool reports no commit with the state version
- **THEN** the job is `unverified` with the reason that the state version names no commit

### Requirement: The verification record

The server SHALL record the rule that verified the job, or the reason of each other result. It SHALL never record `unverified` when the Git host gave no answer.

#### Scenario: Git host does not answer
- **WHEN** the Git host gives no answer until the last try
- **THEN** the job is `unknown` with the reason, and not `unverified`

### Requirement: Untrusted commit

When a commit has the trailer of the job and the connection did not make it, the server SHALL fail the job with no retry, SHALL record no delivery, and SHALL write one audit entry of the kind `security` with the job, the repository, the commit ID and the failed check, and with no text from the forge.

#### Scenario: Forged commit
- **WHEN** a person pushes a commit with the trailer of the job before a takeover of the deliver phase
- **THEN** the job is failed, the job read shows the reason, and the audit log has one entry for it

### Requirement: No secret in plain text

When an edit names a Pulumi config key whose value is `secure` in the file, or gives a value with the key `secure`, at any level, the server SHALL refuse the start before it stores the edit. When the deliver phase finds such a value, the server SHALL fail the job and make no commit. The server SHALL NOT write a value of an edit to a log, an audit entry or the reason of a job.

#### Scenario: Edit of a secret
- **WHEN** an edit names a config key whose value in the file is `secure`
- **THEN** the server answers with an error that names the key and no value, stores no edit and starts no job

#### Scenario: Secret in the deliver phase
- **WHEN** the deliver phase reads a file in which the edited key is `secure`
- **THEN** the job is failed with a reason that names the key and no value, and the forge has no new commit

#### Scenario: Secret under a different name of the key
- **WHEN** the file has a config key with no namespace, or a merge key at any level
- **THEN** the server refuses the start, because the Pulumi CLI can read that key as the edited key

#### Scenario: Warning about plain text
- **WHEN** the server starts a write-back job
- **THEN** the answer says that the value goes into git in plain text

### Requirement: Cleanup of a job that ends without success

When a job with a review request ends in a state other than `succeeded` after a claim of its deliver phase, the server SHALL look for the commit of the job on the branch. When the commit is there, the server SHALL close the review request with a comment that says why. When the job failed because of an untrusted commit, the server SHALL keep the branch and the review request.

#### Scenario: Review request refused
- **WHEN** the forge refuses the review request after the commit
- **THEN** the job is failed and the branch `dustpan/<job ID>` does not exist

#### Scenario: Failure with no live executor
- **WHEN** the server stops after the commit to `dustpan/<job ID>` and a reconcile fails the job
- **THEN** the branch `dustpan/<job ID>` does not exist

#### Scenario: Branch with an untrusted commit
- **WHEN** the job failed because of a commit that the connection did not make
- **THEN** the branch stays, so that a person can read the commit

### Requirement: Delete of a write-back branch

The server SHALL delete the branch of a job that ended without success only when the head of the branch is the commit of the job or the base commit, and SHALL write one audit entry for the delete. The job SHALL tell the result.

#### Scenario: A person pushed to the branch
- **WHEN** a person pushes a commit to the branch of a job, and then the job is canceled
- **THEN** the review request is closed, the branch stays, and the job says that it stays because it has a different commit

#### Scenario: A person opened a review request from the branch
- **WHEN** a different account than the one of the connection opened the open review request of the branch, or the open one has a different target
- **THEN** the review request and the branch stay, and the job says why

#### Scenario: A person pushes during the cleanup
- **WHEN** a person pushes a commit after the server read the head of the branch and before the delete
- **THEN** the Git host refuses the delete, and the branch stays with the commit of the person

#### Scenario: The commit never started
- **WHEN** the deliver phase fails before the server calls the Git host for the commit
- **THEN** the cleanup ends with no error and makes no call to the Git host

#### Scenario: The Git host refused the commit
- **WHEN** the Git host makes the branch at the base commit and refuses the commit
- **THEN** the branch `dustpan/<job ID>` does not exist after the cleanup

#### Scenario: The Git host stays down
- **WHEN** the Git host does not answer to the last try of the cleanup
- **THEN** the job says that the branch can still exist and names it

#### Scenario: The second look finds nothing
- **WHEN** the first look deletes the branch and the second look finds no branch
- **THEN** the job still says that the server deleted the branch

### Requirement: A canceled direct push is not hidden

When a person cancels a job with a direct push and its deliver phase began the commit and ends with no record of a delivery, the server SHALL end the job as `failed` with a reason that says that it is not known if the commit is on the branch and that names the trailer of the commit.

#### Scenario: Cancel after a crash of a direct push
- **WHEN** the server stops after the direct push and before the record of the delivery, and a person cancels the job
- **THEN** the job is `failed`, and the reason says that it is not known if the commit is on the branch and names the trailer

#### Scenario: Cancel while the result of the push is not known
- **WHEN** the push gets a timeout, the lookup of the commit fails, and a person cancels the job
- **THEN** the job is `failed` with the same reason

#### Scenario: Unknown result with no cancel
- **WHEN** the push gets a timeout and the lookup of the commit fails
- **THEN** the job is `failed`, and the reason says that the commit can be on the branch and names the trailer

### Requirement: End of a canceled review request and of a recorded delivery

When the open of a review request began and the job has no record of a delivery, the server SHALL end the canceled job as `failed` with a reason that says that the result is not known and that names the branch of the review request. When the executor records the delivery while the cancel is in progress, the job SHALL wait for the state version. A cancel after the executor gives back the claim follows the rules below.

#### Scenario: Cancel while the result of the open is not known
- **WHEN** the open of the review request gets a timeout, the lookup of the review request fails, and a person cancels the job
- **THEN** the job is `failed`, and the reason names the branch of the review request

#### Scenario: Cancel after the record of the delivery
- **WHEN** a person cancels the job, the deliver phase records its delivery, and the executor then stops
- **THEN** the job is `awaiting-state` and names the commit

### Requirement: Cancel of a job that waits for its next claim

When no claim runs the deliver phase and the job waits for the next claim, the server SHALL decide at the cancel, in the transaction of the cancel: a direct push that began without a recorded delivery, an open of a review request that began, or a recorded review request that has not merged ends the job as `failed`. The server SHALL refuse to cancel a recorded direct push.

#### Scenario: Cancel during the wait after a recorded direct push
- **WHEN** the executor records a direct push, gives back the claim, and a person cancels the job
- **THEN** the server refuses the cancel and leaves the job unchanged so the next claim can finish delivery

#### Scenario: Cancel during the wait
- **WHEN** a person cancels a direct push that waits after its commit step began
- **THEN** the job ends `failed` with a reason that says that it is not known if the commit is on the branch and names the trailer

#### Scenario: Cancel during the wait after a recorded review request
- **WHEN** the executor records the review request and gives back its claim before it ends the phase, and a person cancels the job
- **THEN** the job ends `failed`, and the server starts the cleanup of the review request

### Requirement: Commit trailer text

When the deliver phase writes the commit, the server SHALL write one trailer line of the form Dustpan-Job: <job ID> in the last paragraph of the commit message, and SHALL name the starting principal in a Co-authored-by line when the server knows an address of the principal.

#### Scenario: Trailer key exact
- **WHEN** the deliver phase writes the commit and the server knows an address of the starting principal
- **THEN** the last paragraph of the commit message has one line Dustpan-Job: <job ID> and one line Co-authored-by for the starting principal

### Requirement: Address of the person

When the message names the starting principal, the server SHALL use the no-reply address of the linked github.com account, when the connection is on github.com too, and no other address. With no such address, the message SHALL give the display name and no Co-authored-by line. The server SHALL leave a name out of the message when the forge can act on it or when it can add a line.

#### Scenario: Linked account hides the private address
- **WHEN** the starting principal has a linked github.com account and the connection is on github.com
- **THEN** the Co-authored-by line has the address `<ID>+<login>@users.noreply.github.com` and the message holds no other address

#### Scenario: Linked account of a different host
- **WHEN** the linked account of the starting principal or the connection is on a GitHub Enterprise Server
- **THEN** the message gives the display name and has no Co-authored-by line

#### Scenario: Hostile display name
- **WHEN** the display name of the starting principal has a line break, `<` or `>`
- **THEN** the commit message has no Co-authored-by line and does not hold the name

#### Scenario: Display name that the forge acts on
- **WHEN** the display name of the starting principal is `closes #12`, `fixes GH-12` or `@org/team`
- **THEN** the commit message and the review request do not hold the name

### Requirement: Fixed text of the commit

When the server writes a commit message or a review request, it SHALL write the unit, a path or a key only when the value has the allowed characters, and SHALL give a count for each other one. The text SHALL hold no value of an edit and no reason of the start.

#### Scenario: Key that the forge acts on
- **WHEN** an edit names the key `closes #12`, `@org/team`, or a key with a line break and a `Dustpan-Job:` line
- **THEN** the commit message and the review request do not hold the key, they say that there is one other key, and the message has one Dustpan-Job line

### Requirement: The approver sees the edit

When a principal reads the edits of one job, the server SHALL return each file and key with the old value at the base commit and the new value, only to a principal who may approve or start that job, and SHALL write an audit entry for the read with no value. The server SHALL give the values in no list, log or audit entry. The edits of a job SHALL NOT change after the start, so an approval covers the edits that the approver read.

#### Scenario: Approver reads the edits before a direct push
- **WHEN** a write-back job with `direct-push` waits for an approval and a principal who may approve it reads its edits
- **THEN** the answer has the old and the new value of each key, and the audit log has one entry for the read with no value

#### Scenario: Job answer tells the approver what to read
- **WHEN** a principal who may read a job with edits reads the job
- **THEN** the answer has the delivery and who chose it, the files, the keys and the route of the edits, and no value

#### Scenario: Reader of the job gets no value
- **WHEN** a principal who may read the job, and may not approve or start it, reads its edits
- **THEN** the server answers 403 with no value and writes a denied audit entry

#### Scenario: Edits do not change after the start
- **WHEN** a job with edits waits for an approval and each change of the job store is applied
- **THEN** the edits of the job stay the same, and the commit after the approval has the values that the approver read

#### Scenario: Secret in the old value
- **WHEN** a job that the start did not check has an edited key whose old value is `secure`
- **THEN** the answer does not hold the old value

### Requirement: Apply only

When a start of a write-back job names an operation other than apply, the server SHALL refuse the start with ErrUnsupported and start no job.

#### Scenario: Plan operation refused
- **WHEN** a start request with edits names the operation plan
- **THEN** the server refuses the start with ErrUnsupported and writes no commit

### Requirement: Refuse non-config edit

When an edit names a path that is not in the effective write-back files of the unit, or that is the settings file of a different stack, the server SHALL refuse the edit without a forge call.

#### Scenario: Edit outside config refused
- **WHEN** an edit names a path that is not in the effective write-back files of the unit
- **THEN** the server refuses the edit without a forge call

#### Scenario: File of a different stack refused
- **WHEN** a principal edits the stack `dev` and the edit names `Pulumi.prod.yaml`
- **THEN** the server refuses the edit without a forge call

### Requirement: Stale base fails

When a key of the edits changed on the forge after the base commit, the server SHALL fail the job and name the changed key.

#### Scenario: Changed key after base fails job
- **WHEN** a key of the edits changed on the forge after the base commit
- **THEN** the server fails the job and names the changed key

#### Scenario: Different key of the same file
- **WHEN** a teammate changed a different key of the same file after the base commit and the job makes a direct push
- **THEN** the server fails the job, names the file and makes no commit

### Requirement: Forge refused

If the forge refuses the commit with an error that a retry cannot pass, then the server SHALL fail the job without retry.

#### Scenario: Refused error fails
- **WHEN** the forge answers with a 4xx status that is not a rate limit
- **THEN** the server fails the job without retry

### Requirement: Forge retryable bounded

When the forge answers with a transport error, a timeout, a rate limit, or 5xx, the server SHALL retry the commit with backoff and fail the job after 5 attempts.

#### Scenario: Retryable error retries with bound
- **WHEN** the forge answers with a transport error, a timeout, a rate limit, or 5xx
- **THEN** the server retries the commit with backoff and fails the job after 5 attempts

### Requirement: Delivery waits for its share

When one Git host connection had 5 deliveries in the last minute on an instance, or the GitHub App used its limit of signed calls, the server SHALL let the delivery wait in the queue, SHALL count no attempt for the wait, and SHALL show the wait reason `git-host-budget` in the job.

#### Scenario: Delivery above the share
- **WHEN** a connection had 5 deliveries in the last minute and a sixth job can deliver
- **THEN** the sixth job stays `dispatched` with the wait reason `git-host-budget`, the server makes no call to the forge for it, and a delivery of another connection does not wait

#### Scenario: App limit during a delivery
- **WHEN** the GitHub App has no signed call left during a delivery
- **THEN** the job waits, a later claim looks for the commit when the commit step began, and the job has at most 1 commit

### Requirement: Single commit on retry

When the server retries the deliver phase after a crash, the server SHALL write at most 1 commit on the forge for the job.

#### Scenario: Crash between commit and record makes no duplicate
- **WHEN** the server crashes after the forge commit and before the job record names the commit
- **THEN** a retry of the deliver phase records the same commit and writes no second commit

### Requirement: Same key gives the same job

When a principal sends a start request with edits again with the same `Idempotency-Key` and the same body, the server SHALL answer with the first job.

#### Scenario: Branch moved between two tries
- **WHEN** the answer of a start is lost, the branch moves, and the principal sends the same request with the same key
- **THEN** the server answers with the first job and starts no second job

#### Scenario: Retry while the forge does not answer
- **WHEN** the first start made a job, the forge does not answer, and the principal sends the same request with the same key
- **THEN** the server answers with the first job

#### Scenario: Unit made again with the same name
- **WHEN** a person deletes the unit, makes it again with the same name, and sends the same request with the same key
- **THEN** the server does not answer with the job of the first unit

### Requirement: Refuse a config edit without a runner pool

When a principal edits a config value of a unit through the API in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL start no job and make no forge call.

#### Scenario: No runner pool refused
- **WHEN** a principal with the write grant edits a config value of a unit in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `write-back`, and starts no job and makes no forge call.

#### Scenario: Caller without the action gets the existing denial
- **WHEN** a principal without the write grant edits a config value of a unit in a namespace with no runner pool for jobs
- **THEN** the server answers 403 with the existing denial and not 409, because the pool check runs after the authorization check.

### Requirement: Deliver without a runner pool

When the deliver phase of a write-back job is about to push and the namespace has no runner pool with the purpose `jobs`, the server SHALL make no forge write, SHALL fail the job with a reason that names the missing runner pool and SHALL write an audit entry with the code. On a retry of the deliver phase, the server SHALL run the trailer scan first, and when it finds the commit of the job, the server SHALL record that commit, whatever the pool state.

#### Scenario: No runner pool when due makes no forge write
- **WHEN** the last runner pool for jobs of the namespace was deleted and the deliver phase of a write-back job starts
- **THEN** the server makes no forge write, writes no commit, fails the job, writes an audit entry with the code `runner.pool-required`, and the job read names the missing runner pool. A read of the branch head for the trailer scan is allowed.

#### Scenario: Retry after the commit records it without a runner pool
- **WHEN** the server crashes after the forge commit, the last runner pool for jobs of the namespace is deleted, and the deliver phase is retried
- **THEN** the trailer scan finds the commit of the job, the job records that one commit, and the server does not fail the job with `runner.pool-required`
