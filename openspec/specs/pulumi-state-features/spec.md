# pulumi-state-features Specification

## Purpose
A resource of a Pulumi stack can use a feature that an old Pulumi CLI does not know, for example a taint. The server names format version 4 to the CLI, keeps the list of these features with the state and gives both back in an export. An old CLI then refuses the stack and names the feature, and it does not change the state. The server stores what the CLI sends. It does not decide which CLI version can read a stack.

## Requirements

### Requirement: The server advertises the format version

`GET /api/capabilities` SHALL name the capability `deployment-schema-version` with the configuration version 4.

#### Scenario: A program with a feature
- **WHEN** Pulumi CLI v3.262.0 runs `pulumi up` on a program with the option `replaceWith`
- **THEN** the export has version 4 and the features `replaceWith`, with journaling on and with journaling off

#### Scenario: A program with no such feature
- **WHEN** Pulumi CLI v3.262.0 runs `pulumi up` on a program that uses no such feature
- **THEN** the export has version 3 and no `features` member, and each CLI of the e2e matrix reads the stack

#### Scenario: A CLI that does not know the feature
- **WHEN** Pulumi CLI v3.200.0 runs `pulumi up` or `pulumi destroy` on a stack with the feature `replaceWith`
- **THEN** the CLI names the feature and stops, and the state does not change

### Requirement: The server keeps the features of a state

The server SHALL store the features that a client sends with a state, also a name that it does not know, and SHALL answer them in the export of the stack and of each version. An import, a restore of a version and a restore of a backup SHALL keep them.

#### Scenario: A delta save changes the list
- **WHEN** a sequenced save has the features `taint`, and the next delta save changes the text to `views`
- **THEN** the export has the features `views`

#### Scenario: A name that the server does not know
- **WHEN** an import has version 4 and the features `taint` and `x-unknown`
- **THEN** the export has both names in this order

#### Scenario: A journaled update that leaves a resource alone
- **WHEN** a state has the feature `byteString`, and a journaled update changes only another resource
- **THEN** the export still has the feature `byteString`

#### Scenario: A state from before this capability
- **WHEN** a state has version 3 and no list, but its program uses `replaceWith`, and `pulumi up` changes nothing
- **THEN** the export has version 4 and the features `replaceWith`

### Requirement: The server refuses a list that it cannot keep

The server SHALL answer 400 to a save or an import when `features` is not a list of strings, has more than 64 names, or has a name that is empty, has more than 128 bytes or holds a NUL character. The state SHALL stay as it was.

#### Scenario: A list that is too long
- **WHEN** a full save, a sequenced save or an import has 65 names
- **THEN** the answer is 400 and the export does not change
