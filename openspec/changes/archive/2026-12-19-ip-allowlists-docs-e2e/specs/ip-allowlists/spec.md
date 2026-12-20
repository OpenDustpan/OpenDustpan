## ADDED Requirements

### Requirement: Documented path

The documentation SHALL describe the path of an administrator from the setting call to a denied sign-in, and each command on the page SHALL run as written.

#### Scenario: Follow the page
- **WHEN** an administrator follows docs/guides/ip-allowlists.md
- **THEN** the lists turn on, a namespace opts in, a denied address gets 403 and an allowed address passes

#### Scenario: Real CLIs
- **WHEN** the Pulumi CLI and OpenTofu call the units route with an access token from a denied address and from an allowed address
- **THEN** the denied call gets 403 and the allowed call passes
