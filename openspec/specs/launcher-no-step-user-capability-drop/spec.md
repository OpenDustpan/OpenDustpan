# launcher-no-step-user-capability-drop Specification

## Purpose

A launcher with no step user holds no capability, so no step gets one from it. This spec gives the drop at the start of the launcher and the check after it.

## Requirements

### Requirement: Capability drop of a launcher with no step user

In `run` mode with no step user, the launcher SHALL empty permitted, effective, inheritable and ambient on each thread, before the session exchange. Then it SHALL read the sets of every thread again. The threads SHALL have the same sets, and permitted, effective and ambient SHALL be empty and `NoNewPrivs` SHALL be 1. The bounding set SHALL not be checked. An error from the drop or a refused set SHALL end the launcher with `ExitSandbox` before the session exchange.

#### Scenario: full bounding set and no step user
- **WHEN** a non-root launcher with a full bounding set and no step user starts `run`
- **THEN** the check passes, and permitted, effective and ambient are empty

#### Scenario: root launcher with default capabilities
- **WHEN** a root launcher with its default capabilities and no step user starts `run`
- **THEN** after the drop, permitted, effective and ambient are empty, and the session exchange starts

#### Scenario: capset not supported
- **WHEN** `capset` on each thread returns `ENOTSUP`
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

#### Scenario: a bit left after the drop
- **WHEN** the effective set has `CAP_CHOWN` after the drop and the launcher has no step user
- **THEN** the launcher logs `the effective set has the capability CAP_CHOWN, and the launcher has no step user.` and ends with `ExitSandbox`

#### Scenario: a drop on one thread only
- **WHEN** one thread of the launcher has empty sets and another thread keeps its capabilities
- **THEN** the launcher ends with `ExitSandbox` before the session exchange
