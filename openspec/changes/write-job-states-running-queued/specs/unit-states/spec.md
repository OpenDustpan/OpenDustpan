## ADDED Requirements

### Requirement: show-running-while-job-runs

When a job for a unit enters the live set, the server SHALL show running for that unit.

#### Scenario: job starts then ends
- **WHEN** A plan, apply or destroy job for the unit starts and then ends
- **THEN** Inventory shows running with the start time until the job ends, then running clears.

#### Scenario: plan-only job shows running
- **WHEN** A plan-only job for the unit runs
- **THEN** Inventory shows running while the plan-only job runs and never shows failed for it.

### Requirement: derive-running-from-live-claim

The server SHALL show running for a unit only while a job of the unit is running and the current operation of that job is a running durable operation with a claim owner, an unexpired claim by the database clock, and the start key of that job and its current phase.

#### Scenario: claim lapses then a runner takes over
- **WHEN** The claim of a running phase expires and a second runner takes the phase over
- **THEN** Inventory shows no running while no claim is live, and running with the start time of the phase after the takeover.

#### Scenario: restored rows without a live claim
- **WHEN** A restored row leaves a running job whose operation has no claim owner, or an operation that is not running, or a queued job that names a live operation
- **THEN** Inventory shows no running for the unit, and a filter by running does not match it.

#### Scenario: job names the operation of another job
- **WHEN** A running job whose claim lapsed names the live operation of another job
- **THEN** Inventory shows no running for the unit of that job.

### Requirement: show-queued-while-job-waits

While a job for a unit waits for dispatch, the server SHALL show queued for that unit.

#### Scenario: job queued then dispatched
- **WHEN** A job for the unit waits for a runner
- **THEN** Inventory shows queued until dispatch, then running replaces queued.

#### Scenario: queued job cancelled before dispatch
- **WHEN** A queued job for the unit is cancelled before dispatch
- **THEN** Inventory shows no queued for that job.

### Requirement: show-awaiting-approval

While an apply job for a unit waits for approvals, the server SHALL show awaiting-approval for that unit.

#### Scenario: apply waits then approved
- **WHEN** An apply job for the unit waits for approvals
- **THEN** Inventory shows awaiting-approval until approval releases the job.

#### Scenario: approval rejected or denied
- **WHEN** An apply job for the unit is rejected, denied, or times out in the approval wait
- **THEN** Inventory shows no awaiting-approval for that job.

### Requirement: read-job-waits-from-job-rows

The server SHALL read queued and awaiting-approval from the stored job rows of the namespace of the unit, and SHALL show for each wait the oldest stored transition time of an open job in that state.

#### Scenario: two jobs wait
- **WHEN** Two jobs of the unit are queued and the older one is canceled
- **THEN** ListUnits, GetUnit and QueryUnits show queued with the transition time of the job that still waits.

### Requirement: filter-units-by-job-wait

Where a caller filters the units of a namespace by state, the server SHALL match queued and awaiting-approval from the job rows before the page limit, and SHALL join several states with OR.

#### Scenario: filter before the page limit
- **WHEN** A caller filters by queued and locked with a page limit of one
- **THEN** Each page holds the next unit that is queued or locked, and no page skips a match.

### Requirement: refuse-job-of-another-namespace

If a stored job row of another namespace names the unit ID of a unit, then the server SHALL NOT show its wait on the unit, and SHALL fail the read with no entry when a job group of another namespace reaches the store adapter.

#### Scenario: restored job row of another namespace
- **WHEN** A queued and an awaiting-approval job row of the namespace beta name the unit ID of a unit of the namespace acme
- **THEN** ListUnits, GetUnit and QueryUnits of acme show no queued and no awaiting-approval on the unit, and a filter by either state matches no unit.

#### Scenario: job group of another namespace reaches the adapter
- **WHEN** The statement returns a job group whose namespace ID differs from the namespace ID of the unit
- **THEN** The read returns ErrForeignJob and no entry.

### Requirement: set-failed-on-failed-change

When the latest ended change of a unit failed, the server SHALL show failed for that unit.

#### Scenario: failed apply sets failed
- **WHEN** An apply or destroy job for the unit ends as failed
- **THEN** Inventory shows failed with the server end time of that change.

#### Scenario: failed Pulumi update sets failed
- **WHEN** A Pulumi update of kind update, destroy or import for the unit ends as failed
- **THEN** Inventory shows failed with the server end time of that update.

#### Scenario: preview does not set failed
- **WHEN** A preview, refresh, plan-only job or drift check for the unit ends as failed
- **THEN** Inventory shows no new failed for that run.

### Requirement: clear-failed-on-later-change

When a later change identity of a unit ends with success, the server SHALL clear failed for that unit.

#### Scenario: success after failure clears
- **WHEN** A later change identity of the unit ends with success
- **THEN** Inventory shows no failed for the unit.

#### Scenario: either writer can finish first
- **WHEN** The job and its linked update both succeed in either order
- **THEN** The first success clears an older different failure and the second keeps it clear.

#### Scenario: update alone
- **WHEN** A linked update fails without a job end or a standalone CLI import fails
- **THEN** The update alone counts using its server end time and its job ID or, for the CLI, its own update ID.

#### Scenario: single job end sets failed
- **WHEN** A failed apply job end arrives and no update end for that change ever arrives
- **THEN** Inventory shows failed with the server end time of the job end.

### Requirement: keep-failed-on-same-change-disagreement

If eligible ends of one change identity disagree, the server SHALL treat that identity as failed while choosing the winner.

#### Scenario: disagreement survives displacement
- **WHEN** Job A fails at 10, B succeeds at 20 and A's linked update succeeds at 30, in any delivery order
- **THEN** A wins with failed since 30, even if B cleared the badge before the update arrived.

#### Scenario: older linked failure arrives last
- **WHEN** A job succeeds at 30 and a linked failure at 10 arrives later, twice
- **THEN** Failed shows since 30 until a different winning success clears it.

#### Scenario: a different success still wins
- **WHEN** B succeeds at 30 before A's success at 20 and linked failure at 10 arrive
- **THEN** B keeps the badge clear in either arrival order for A.

#### Scenario: tied ends of one change
- **WHEN** One linked update fails and another succeeds at the same millisecond in either order
- **THEN** The shared job identity fails at that millisecond.

### Requirement: order-ends-by-server-time

The server SHALL group eligible ends by stable namespace, unit and change identity, take the latest server millisecond and any failure per group, then choose the greatest time and break ties by greater identity. A success SHALL retain its ordering key.

#### Scenario: wrong clock of one server
- **WHEN** A job fails, and a later update succeeds through a server whose clock is 5 seconds behind the database
- **THEN** Failed is clear, because both ends have the clock of the store.
- **WHEN** An update starts and succeeds through a server whose clock is 60 seconds ahead, and a job fails after it
- **THEN** Failed shows.

#### Scenario: late failure after a clear
- **WHEN** A succeeds at 30, B fails at 20 and C fails at 10 in that delivery order
- **THEN** Failed stays clear, including after restart or takeover.

#### Scenario: identical ID bytes from distinct sources
- **WHEN** A standalone update fails and an unrelated job with the same ID succeeds at the same time
- **THEN** The job wins in either order. Compare raw ID bytes first and rank job above standalone update only on equality.

#### Scenario: late older end does not overwrite
- **WHEN** A failed end of an older change identity arrives after a newer change identity ended
- **THEN** Inventory keeps the failed value of the newer server end time.

#### Scenario: equal end times break by identity
- **WHEN** Two change identities of one unit carry the same server end time
- **THEN** Inventory shows the value of the greater change identity.

### Requirement: ignore-nonchange-ends

The server SHALL leave both the failure bit and the winning key unchanged for all ends outside the eligible kinds and outcomes.

#### Scenario: ignored ends cannot advance the clock
- **WHEN** Between failure at 10 and delivery of a different success at 20, an excluded end at 30 arrives
- **THEN** Failure stays until the success clears it. Repeat for dry run, preview, refresh, restore, resource import, plan, drift, bare state upload, cancellation, timeout, claim loss alone, supersession, rejection and denial without a qualifying result.

#### Scenario: claim loss after a change began
- **WHEN** An apply or destroy loses its claim during a resource-changing step or after that step finishes but before the phase ends
- **THEN** Claim expiry alone leaves the winner unchanged. When the store commits the failed job transition, that failure counts at the job transition time, even if the job was canceling.

#### Scenario: state version closes a write-back job
- **WHEN** A write-back job waits for a state version and a failed CI update, a refresh or a bare state upload publishes one
- **THEN** The job gives no end. Failed shows when the CI update failed, and an older failure stays for the refresh and the upload.

#### Scenario: write-back job cannot deliver its commit
- **WHEN** The delivery of a write-back job fails, and its unit has no failed change
- **THEN** The job ends failed, the server sends `job.failed`, and the unit does not show failed.

#### Scenario: apply with a plan of an old state version
- **WHEN** An apply job of the runner ends failed because its plan read an old state version
- **THEN** The failure counts at the job transition time.

#### Scenario: cancellation races a real result
- **WHEN** An apply in canceling ends failed or succeeded instead of canceled
- **THEN** That terminal result counts. A canceled linked update cannot reverse it.

### Requirement: preserve-failed-scope

The server SHALL commit each eligible end and its result together under the same fence and stable namespace and unit IDs.

#### Scenario: invalid write
- **WHEN** Either writer has a stale fence, or a read of the evidence fails in the database
- **THEN** Neither the transition nor a new result commits.

#### Scenario: damaged or foreign job of a linked update
- **WHEN** A linked update ends with success and its job row does not decode, or names another namespace or unit
- **THEN** The update commits, the change counts as failed at the end time of the update, and the answer shows nothing of the job. When the job ID names no row, the update counts with its own result.

#### Scenario: damaged job row at the restore of a unit
- **WHEN** A deleted unit returns under the same ID and one of its job rows does not decode
- **THEN** The row counts as failed at its last transition time when its state column is `failed`, and gives no end with each other state. An end with no valid time is left out and logged, and the restore commits.

#### Scenario: deletion wins the race
- **WHEN** A late end arrives after deletion commits
- **THEN** No failed result is recreated for the deleted unit or written to its replacement.

#### Scenario: restore and replacement
- **WHEN** A deleted unit returns under the same ID or a portable backup restores its retained ends, also one of an older schema version
- **THEN** Inventory shows the same winner and since as a replay, with no transfer to a same-name replacement or another namespace.

#### Scenario: matching unit beyond the first page
- **WHEN** An authorized query filters for failed with limit one and the first unit has a winning success
- **THEN** The first matching failed unit fills the page. No change identity crosses the wire.

### Requirement: clear-live-on-terminal

When a job for a unit reaches a terminal state, the server SHALL clear its live states.

#### Scenario: cancelled clears live states
- **WHEN** A job for the unit ends canceled, times out or is superseded with a terminal result, or ends failed after losing its claim
- **THEN** Inventory shows no running, queued or awaiting-approval for that job.

### Requirement: reconcile-live-states

While the server starts or takes over a namespace, the server SHALL show live states only for live jobs. The server reads running, queued and awaiting-approval from the job rows and the live claims at each read, so no stored live state needs a reconcile.

#### Scenario: restart clears orphan live states
- **WHEN** The server restarts or the namespace fails over while job rows still say running
- **THEN** Inventory shows no running, queued or awaiting-approval for jobs that are terminal or unknown.

#### Scenario: live job keeps running
- **WHEN** A runner still executes a job whose record is still live after a restart
- **THEN** Inventory keeps running for that job.

### Requirement: fence-failure-rolls-back

If the fence check fails in the transaction of a job change, then the server SHALL roll back that transaction.

#### Scenario: fence check fails
- **WHEN** The fence check fails in the transaction of a job change after a failover
- **THEN** The store keeps neither the job change nor the state write.

### Requirement: set-apply-needed-for-stored-plan

When a ready stored plan with unapplied changes exists for a unit, the server SHALL show apply-needed for that unit.

#### Scenario: plan with changes sets flag
- **WHEN** A ready stored plan with changes for the unit exists and no later apply consumed it
- **THEN** Inventory shows apply-needed for the unit.

### Requirement: clear-apply-needed-on-consume

When no ready stored plan with changes remains for a unit, the server SHALL clear apply-needed for that unit.

#### Scenario: apply clears flag
- **WHEN** No ready stored plan with changes remains because the plan was applied, superseded, expired or invalid
- **THEN** Inventory shows no apply-needed for the unit.

#### Scenario: newer plan keeps flag
- **WHEN** A newer ready plan supersedes an older plan and the newer plan still has changes
- **THEN** Inventory keeps apply-needed for the newer plan.

### Requirement: clear-states-on-unit-delete

When a unit is deleted, the server SHALL delete its stored state rows in the same transaction.

#### Scenario: delete clears rows
- **WHEN** A unit is deleted and later recreated with a new stable ID
- **THEN** No state rows remain for that unit ID and the recreated unit shows no states.

#### Scenario: rename keeps rows
- **WHEN** A unit is renamed without changing its stable ID
- **THEN** Inventory keeps the states of the unit under its stable ID.

### Requirement: stable-wire-values

Where the server writes the five states, the server SHALL use the stable wire values running, queued, awaiting-approval, apply-needed and failed.

#### Scenario: wire values table
- **WHEN** The wire-value test runs for the five states
- **THEN** The table holds running, queued, awaiting-approval, apply-needed and failed in kebab case.

### Requirement: read-states-auth

Where the inventory shows states, the server SHALL require unit:read on each unit.

#### Scenario: caller without read sees no states
- **WHEN** A caller without unit:read on the unit reads the unit list or the unit
- **THEN** The server denies the read with no states.
