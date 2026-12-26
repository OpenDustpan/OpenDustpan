## ADDED Requirements

### Requirement: A data role on the installation protects its group

When the reach of a group holds, on the installation, a data action that the roles `viewer` and `auditor` do not hold, the server SHALL treat the group as protected. The server SHALL NOT treat a group as protected for a data action on one namespace, or for the data actions of `viewer` and `auditor`. A data action with no decision SHALL protect.

#### Scenario: A writer of the installation
- **WHEN** a group holds `writer` on the installation and an administrator reads the group
- **THEN** the answer has `protected: true`, and `protectedBy` names the grant

#### Scenario: A custom role with one data action
- **WHEN** a group holds a custom role with `unit:read-secrets` on the installation
- **THEN** the group is protected

#### Scenario: A role that only reads
- **WHEN** a group holds `viewer` or `auditor` on the installation
- **THEN** the group is not protected, and the identity provider can add a member

#### Scenario: A role on one namespace
- **WHEN** a group holds `admin` on one namespace
- **THEN** the group is not protected

#### Scenario: The identity provider names the group
- **WHEN** a group claim at sign-in names a group with `writer` on the installation that does not trust the identity provider
- **THEN** the server adds no membership and writes `group-claim:refuse-member`

#### Scenario: A group that the identity provider already fills
- **WHEN** a group with members from the identity provider gets `writer` on the installation
- **THEN** each member stays, and the server refuses the next add by the identity provider

#### Scenario: A token for a member of the group
- **WHEN** a caller whose reach does not cover the group makes a token for a service principal in the group
- **THEN** the server answers 403 with `token.outside-reach` and stores no token

#### Scenario: A new data action
- **WHEN** a data action is added to the code with no decision about protected groups
- **THEN** the action protects a group, and a test fails until somebody decides
