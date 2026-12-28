# launcher-no-step-user-capability-drop Specification

## Purpose

A launcher with no step user holds no capability, so no step gets one from it. This spec gives the drop at the start of the launcher and the check after it.

## Requirements

### Requirement: Capability drop of a launcher with no step user

In `run` mode with no step user, the launcher SHALL have permitted, effective, inheritable and ambient empty on each thread, before it reads the handoff and before the session exchange. A launcher that holds a capability SHALL set `NoNewPrivs`, empty the sets of one thread with `capset`, and start its own binary again from that thread with `execve`. The second start SHALL keep the process ID, the arguments and the handoff. A second start that holds a capability SHALL end with `ExitSandbox` and SHALL not start the binary again. Then the launcher SHALL read the sets of every thread again. The threads SHALL have the same sets, and permitted, effective and ambient SHALL be empty and `NoNewPrivs` SHALL be 1. The bounding set SHALL not be checked. A line of `/proc/<pid>/status` that is missing SHALL be an error that names the line and says that a gVisor version may be too old. An error from the drop, an error from the read or a refused set SHALL end the launcher with `ExitSandbox` before the session exchange.

#### Scenario: full bounding set and no step user
- **WHEN** a non-root launcher with a full bounding set and no step user starts `run`
- **THEN** the check passes, and permitted, effective and ambient are empty

#### Scenario: root launcher with default capabilities
- **WHEN** a root launcher with its default capabilities and no step user starts `run`
- **THEN** it starts its binary again one time, permitted, effective and ambient are empty on each thread, and the session exchange starts

#### Scenario: a system that gives capabilities back
- **WHEN** the second start of the launcher holds a capability
- **THEN** the launcher ends with `ExitSandbox` before the session exchange, and it does not start its binary again

#### Scenario: a directory of another user
- **WHEN** a root launcher with no step user starts `run`, and another user owns the work directory, the checkout or the memory volume directory, and user 0 cannot write there
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

#### Scenario: a missing capability line
- **WHEN** `/proc/<pid>/status` has no line `CapAmb`
- **THEN** the launcher logs that the line `CapAmb` is missing and that the gVisor version may be too old, and ends with `ExitSandbox`

#### Scenario: capset or execve fails
- **WHEN** `capset` or the `execve` of the second start returns an error
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

#### Scenario: a bit left after the drop
- **WHEN** the effective set has `CAP_CHOWN` after the drop and the launcher has no step user
- **THEN** the launcher logs `the effective set has the capability CAP_CHOWN, and the launcher has no step user.` and ends with `ExitSandbox`

#### Scenario: a drop on one thread only
- **WHEN** one thread of the launcher has empty sets and another thread keeps its capabilities
- **THEN** the launcher ends with `ExitSandbox` before the session exchange
