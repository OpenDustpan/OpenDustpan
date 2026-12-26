# git-host-connections Specification

## Purpose
A namespace keeps its connections to a Git host. A stack, a workspace and a job name a connection by its ID.

## Requirements

### Requirement: A connection in use stays

The server SHALL refuse to delete a Git host connection while the settings of a unit of the namespace name it, or a job of the namespace that is not terminal names it. The refusal SHALL be a conflict that says what to change. The check SHALL be in the transaction of the delete. A refused delete SHALL change nothing. Settings that name no connection use the default connection, and they SHALL NOT stop the delete.

#### Scenario: The settings of a workspace name the connection
- **WHEN** a person deletes a connection that the settings of a workspace name
- **THEN** the server answers 409 with the code `git-host.connection-in-use`, and the connection stays

#### Scenario: The settings change
- **WHEN** no settings and no open job name the connection any more, and the person deletes it again
- **THEN** the server deletes it

#### Scenario: A job in each state
- **WHEN** a job names the connection in a state that is not terminal
- **THEN** the server refuses the delete, and it permits the delete after the job is terminal

#### Scenario: Another namespace
- **WHEN** only the settings of another namespace hold the ID of the connection
- **THEN** the server deletes the connection
