# runner-loop-concurrency Specification

## Purpose
One runner runs several claims at a time, and the end of one claim or of the loop does not cut the others short.

## Requirements

### Requirement: The runner loop runs as many claims as its concurrency
The runner loop SHALL run at most the number of claims of its concurrency at the same time, from 1 to 64. The default SHALL be 1. It SHALL have one open poll at most, and SHALL send no poll while each slot has a claim. The heartbeats SHALL name each running claim and the number of free slots, also while all slots are full.

#### Scenario: Two slots and three phases
- **WHEN** a loop with the concurrency 2 polls a server with three phases
- **THEN** two phases run, and the third starts after one of them ends

### Requirement: The end of one claim leaves the others
The loss, the cancel, the refusal or the failure of one claim SHALL stop the work of that claim only, also when the answer to its renewal is not readable. When the server refuses a whole heartbeat as `claim-lost` or `not-found`, the loop SHALL stop each claim that the heartbeat named. The end of the lease with no renewal SHALL stop the work of that claim. The loop SHALL use the lease of the last renewal answer.

#### Scenario: An administrator makes the lease of the pool shorter
- **WHEN** a renewal answers a shorter lease, and no later renewal succeeds
- **THEN** the work of the claim stops after the shorter lease

#### Scenario: One claim is lost
- **WHEN** a heartbeat answer names one of two claims as lost
- **THEN** the work of that claim stops, and the other claim and the polls go on

### Requirement: One operation never runs twice at the same time
When the server gives an operation that the loop still runs, the loop SHALL stop the work of the claim before with the cause that the claim is lost, and SHALL start the work of the new claim only after the work before ended.

#### Scenario: A claim lapsed and came back
- **WHEN** a poll gives an operation whose handler still runs
- **THEN** the context of that handler ends, and the new handler starts after it returns

### Requirement: The loop stops in two steps
After a drain by the server or by the program, the loop SHALL take no more work, SHALL let the running claims end with their renewals and heartbeats, and SHALL then end with no error. A poll with no answer SHALL end 10 seconds after its longest wait. The end of its context SHALL stop the running claims. A refused answer to a poll SHALL end the loop in the same way with its error, except that `retired`, `bad-proof` and `key-expired` SHALL stop the running claims at once. The same SHALL apply to a refused answer to a heartbeat, except `claim-lost` and `not-found`. A heartbeat answer of 200 that is not readable SHALL stop no claim and SHALL not end the loop, unless it is above the size limit: the loop then ends in the same way as after a refused answer.

#### Scenario: A program drains its loop
- **WHEN** the program calls the drain while one claim runs
- **THEN** the loop ends after that claim ends

#### Scenario: A claim in the open poll
- **WHEN** the server gives a claim to the poll that was open at the drain
- **THEN** the loop runs that claim, and takes no other one

#### Scenario: A retired runner
- **WHEN** a poll gets the code `retired` while a claim runs
- **THEN** the work of the claim stops at once, and the loop ends

### Requirement: The loop polls only after the check of the program
When the program gives a check, the loop SHALL call it before it signs each poll. After an error of the check, the loop SHALL send no poll, SHALL write a log record, and SHALL wait with the backoff of a failed poll before it calls the check again. The heartbeats and the running claims SHALL go on. A drain and the end of the context of the loop SHALL end the context of the check, and the loop SHALL then send no poll, whatever the check returns.

#### Scenario: The host is not ready
- **WHEN** the check fails two times and then succeeds
- **THEN** the loop sends its first poll after the third check

#### Scenario: A drain during the check
- **WHEN** the program or the server drains the loop while the check runs
- **THEN** the context of the check ends, and the loop ends with no poll
