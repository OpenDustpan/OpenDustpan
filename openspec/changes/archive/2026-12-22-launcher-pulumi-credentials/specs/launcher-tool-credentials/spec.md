## ADDED Requirements

### Requirement: Pulumi gets a home directory with the job token

Before each step of the role `tool` of a Pulumi job, the launcher SHALL make the directory `pulumi-home` with mode 0700 in the directory of the step, and in it `credentials.json` with mode 0600, both owned by the step user. The file SHALL hold the URL of the server and the job token in the forms that the old and the new releases of the CLI read. The launcher SHALL set `PULUMI_HOME`, `PULUMI_BACKEND_URL`, `PULUMI_CREDENTIAL_STORE=plaintext` and `PULUMI_CREDENTIAL_HELPER=none`. The directory SHALL be gone after the step. The launcher SHALL mask the job token in the log of the step.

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

#### Scenario: Plugins
- **WHEN** a tool step installs a plugin
- **THEN** the plugin is in `.pulumi/plugins` in the home of the steps, and a later tool step finds it

### Requirement: A tool step with no job token does not start

The launcher SHALL fail a tool step before its program starts when the server gives no job token.

#### Scenario: An empty token
- **WHEN** the answer of the server to the credentials request has no token
- **THEN** the tool step does not start

### Requirement: The files of a step work with a separate step user

With a step user, the launcher SHALL make and check each file and directory of a step through a child with the credential of the step user, so that CAP_SETUID and CAP_SETGID are enough. A second child SHALL check the type, the mode, the owner and the group of each credential file. The child SHALL refuse a home or a step directory that is a link or belongs to another user.

#### Scenario: Only two capabilities
- **WHEN** a launcher with CAP_SETUID and CAP_SETGID only makes the profile files and the files of each tool
- **THEN** each file is made, and the removal of the directory of the step succeeds
