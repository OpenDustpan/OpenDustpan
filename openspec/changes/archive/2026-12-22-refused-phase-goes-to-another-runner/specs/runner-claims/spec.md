## ADDED Requirements

### Requirement: Another runner gets a refused phase first

When a runner releases a phase with a refusal reason and another runner of the pool can take the phase, the server SHALL NOT give the phase to a runner that refused it for 2 minutes. Another runner can take the phase when it is online, is not draining, is not retired and holds each label that the job requires. When no other runner can take the phase, the server SHALL offer it to every runner of the pool at once.

#### Scenario: Another runner is online
- **WHEN** runner A releases a phase with `image-pull-failed` while runner B of the same pool is online, and both poll
- **THEN** runner B gets the phase, and runner A does not get it in the next 2 minutes

#### Scenario: Two runners refused
- **WHEN** runner A and then runner B refuse a phase while runner C of the same pool is online
- **THEN** neither A nor B gets the phase in the next 2 minutes, and C can take it

#### Scenario: No other runner
- **WHEN** runner A refuses a phase, and each other runner of the pool is offline, is draining or does not hold a required label
- **THEN** runner A can take the phase again at once

#### Scenario: The other runner gives the phase back
- **WHEN** runner A refuses a phase, and runner B takes it and gives it back with no refusal reason in the 2 minutes
- **THEN** runner A does not get the phase before the end of the 2 minutes

#### Scenario: The other runners stay busy
- **WHEN** runner A refuses a phase and no other runner takes it in 2 minutes
- **THEN** runner A can take the phase again

### Requirement: Record each refusal of a phase

The server SHALL store each refusal of a phase with the ID of the runner, the refusal reason and the time, in the transaction of the release. When the phase goes to another runner first, the refusal SHALL also have the end of that time. A later refusal SHALL end the time of the earlier refusals. The job API SHALL show the refusals of each phase, the oldest first. The number of refusals that fails a phase SHALL be the length of this list.

#### Scenario: A person looks for the faulty host
- **WHEN** a phase failed after three refusals, and a person reads the job
- **THEN** each refusal names its runner, its reason and its time

#### Scenario: A person without namespace:read-runners reads the job
- **WHEN** a person with `job:read` and without `namespace:read-runners` reads a job with a refusal
- **THEN** the refusal has the ID of the runner, a reason of the fixed list and the times, and no name, host, label or pool of the runner

#### Scenario: A give-back is no refusal
- **WHEN** a runner releases a phase with a reason that is not a refusal reason
- **THEN** the list of refusals does not change, and the runner that gave the phase back can take it again at once
