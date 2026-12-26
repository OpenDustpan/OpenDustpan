# launcher-tool-credentials Specification

## Purpose
A tool step gets the files with which its tool finds the server and the job token. The launcher makes the files as the step user, and refuses the step when the tool would not get its credentials or when another program would answer as its credentials helper. A hook step has the same user, home and checkout as a tool step, so it can change what a tool step runs: this capability does not stop that. This specification does not cover what the job token may do on the server.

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

The launcher SHALL refuse a tool step when a plugin directory of OpenTofu in the home of the steps holds an entry that OpenTofu could read as the helper `dustpan`, with or without a version, and that is not the link to the launcher. It SHALL refuse a plugin directory that is a link or not a directory. It SHALL refuse a tool step of an OpenTofu job that sets `XDG_DATA_HOME`, because OpenTofu looks for a helper there too. It SHALL remove nothing. The reason SHALL name the entry.

#### Scenario: A hook step leaves a helper with a version

- **WHEN** a hook step makes `.terraform.d/plugins/terraform-credentials-dustpan_v9.9.9` in the home
- **THEN** the next tool step does not start, and its log names the file

#### Scenario: A second tool step

- **WHEN** the link to the launcher exists from an earlier tool step
- **THEN** the next tool step starts

### Requirement: The step user cannot replace the helper program

The launcher SHALL refuse a tool step of an OpenTofu job when the step user can replace the launcher binary that the link names.

#### Scenario: A launcher that the step user can replace
- **WHEN** the step user owns or can write the launcher binary or a directory of its path
- **THEN** the tool step does not start

### Requirement: An OpenTofu step with no credentials does not start

The launcher SHALL fail a tool step of an OpenTofu job before its program starts when it cannot write the configuration, when the step user cannot run the launcher binary, or when it does not know the tool of the job.

#### Scenario: The step user cannot run the launcher binary

- **WHEN** the step user cannot reach the launcher binary at its path
- **THEN** the tool step does not start, and the reason says that the step user cannot run it

#### Scenario: An unknown tool

- **WHEN** the assignment names a tool that the launcher does not know
- **THEN** the tool step does not start

### Requirement: Pulumi gets a home directory with the job token

Before each step of the role `tool` of a Pulumi job, the launcher SHALL make the directory `pulumi-home` with mode 0700 in the directory of the step, and in it `credentials.json` with mode 0600, both owned by the step user. The file SHALL hold the URL of the server and the job token in the forms that the old and the new releases of the CLI read. The launcher SHALL set `PULUMI_HOME`, `PULUMI_BACKEND_URL`, `PULUMI_CREDENTIAL_STORE=plaintext` and `PULUMI_CREDENTIAL_HELPER=none`. The directory SHALL be gone after the step. The launcher SHALL fail the phase when the step root is not empty after the removal. A copy that a step makes in the home or the checkout is outside this rule. The launcher SHALL mask the job token in the log of the step.

#### Scenario: A tool step reads its credentials
- **WHEN** a tool step of a Pulumi job prints its credentials file
- **THEN** the log shows the mask in place of the token

#### Scenario: A hook step
- **WHEN** a hook step runs after a tool step of a Pulumi job
- **THEN** it has none of the variables, and the Pulumi home of the tool step is gone

#### Scenario: Another credentials file
- **WHEN** a tool step of a Pulumi job sets `PULUMI_CREDENTIALS_PATH`
- **THEN** the tool step does not start

#### Scenario: A step locks its directory
- **WHEN** a tool step takes the permissions of its Pulumi home away
- **THEN** the directory is gone after the step

#### Scenario: A step moves its directory
- **WHEN** a tool step moves or replaces the directory of the step, or moves or links a file of it into the step root
- **THEN** the phase fails, and no later step starts

#### Scenario: Plugins
- **WHEN** a tool step installs a plugin
- **THEN** the plugin is in `.pulumi/plugins` in the home of the steps, and a later tool step finds it

### Requirement: A tool step with no job token does not start

The launcher SHALL fail a tool step before its program starts when the server gives no job token.

#### Scenario: An empty token
- **WHEN** the answer of the server to the credentials request has no token
- **THEN** the tool step does not start

### Requirement: The files of a step work with a separate step user

With a step user, the launcher SHALL make and check each file and directory of a step through a child with the credential of the step user, so that CAP_SETUID and CAP_SETGID are enough. A second child SHALL check the type, the mode, the owner and the group of each credential file. The child that writes or checks a file, or links the plugins or the helper, SHALL refuse a home or a step directory that is a link or belongs to another user. The child that makes a directory or a socket SHALL refuse a parent that is a link.

#### Scenario: Only two capabilities
- **WHEN** a launcher with CAP_SETUID and CAP_SETGID only makes the profile files and the files of each tool
- **THEN** each file is made, and the removal of the directory of the step succeeds
