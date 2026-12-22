# launcher-tool-credentials Specification

## Purpose
A tool step gets the files with which its tool finds the server and the job token. The launcher makes the files as the step user, and refuses the step when the tool would not get its credentials or when another program could get them. This specification does not cover what the job token may do on the server.

## Requirements

### Requirement: OpenTofu gets the launcher as its credentials helper

Before each step of the role `tool` of an OpenTofu job, the launcher SHALL write `tofu.tfrc` in the directory of the step with mode 0600 and the owner of the step user. The file SHALL name the credentials helper `dustpan` and hold no credential. The launcher SHALL set `TF_CLI_CONFIG_FILE` to its path. The launcher SHALL link its own binary as `.terraform.d/plugins/terraform-credentials-dustpan` in the home of the steps. The file SHALL be gone after the step.

#### Scenario: A tool step asks for the token

- **WHEN** a tool step starts the linked helper with `get` and the host of the server
- **THEN** the helper answers the job token of the step

#### Scenario: A hook step

- **WHEN** a hook step runs after a tool step
- **THEN** it has no variable `TF_CLI_CONFIG_FILE`, and the file of the tool step is gone

### Requirement: No other program answers in place of the launcher

The launcher SHALL refuse a tool step when a plugin directory of OpenTofu in the home of the steps holds an entry that OpenTofu could read as the helper `dustpan`, with or without a version, and that is not the link to the launcher. It SHALL refuse a plugin directory that is a link or not a directory. It SHALL remove nothing. The reason SHALL name the entry.

#### Scenario: A hook step leaves a helper with a version

- **WHEN** a hook step makes `.terraform.d/plugins/terraform-credentials-dustpan_v9.9.9` in the home
- **THEN** the next tool step does not start, and its log names the file

#### Scenario: A second tool step

- **WHEN** the link to the launcher exists from an earlier tool step
- **THEN** the next tool step starts

### Requirement: A tool step with no credentials does not start

The launcher SHALL fail a tool step before its program starts when it cannot write the configuration, when the step user cannot run the launcher binary, or when it does not know the tool of the job.

#### Scenario: The step user cannot run the launcher binary

- **WHEN** the step user has no permission to run the launcher binary
- **THEN** the tool step does not start, and the reason says that the step user cannot run it

#### Scenario: An unknown tool

- **WHEN** the assignment names a tool that the launcher does not know
- **THEN** the tool step does not start
