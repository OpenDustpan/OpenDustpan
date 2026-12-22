# profile-grant-objects Specification

## Purpose
A grant can name one profile, keyed by its stable `prf-` ID, or one profile folder of a namespace. The server decides each action on one profile with the grants on the profile, on its folder, on its namespace and on the installation, so a rename keeps the grants and a deleted profile gives nothing. A list and a create of profiles stay on the namespace. This spec does not define the roles or the rest of the gate model.

## Requirements

### Requirement: Profile and profile folder objects

The server SHALL accept the grant objects `profile/<namespace>/<prf-ID>` and `profile-folder/<namespace>/<folder>`, and SHALL keep `<namespace>/<collection>` a collection.

#### Scenario: Round trip
- **WHEN** a client sends `profile/acme/prf-abc` or `profile-folder/acme/payments`
- **THEN** the server parses it as a profile or a profile folder and writes it back unchanged

#### Scenario: A name in place of the ID
- **WHEN** a client sends `profile/acme/aws-prod`
- **THEN** the server refuses the object as not valid

#### Scenario: One slash stays a collection
- **WHEN** a client sends `profile/payments`
- **THEN** the server parses it as the collection `payments` of the namespace `profile`

### Requirement: Profile chain

The server SHALL decide an action on one profile with the grants on the profile, on its folder when its name has one, on its namespace and on the installation.

#### Scenario: A grant on one profile
- **WHEN** a principal holds `viewer` on `profile/acme/prf-aws`
- **THEN** it reads that profile, and gets 403 on each other profile of acme

#### Scenario: A grant on a folder
- **WHEN** a principal holds `viewer` on `profile-folder/acme/payments`
- **THEN** it reads each profile whose name starts with `payments/`, and no other

#### Scenario: A grant on the namespace
- **WHEN** a principal holds `viewer` on the namespace acme
- **THEN** it reads each profile of acme

### Requirement: A rename keeps the grants

The server SHALL key a grant on a profile on its `prf-` ID, so that a rename keeps the grant.

#### Scenario: Rename
- **WHEN** a profile with a grant on it gets a new name
- **THEN** the grant still gives its actions on the profile

### Requirement: A deleted profile gives nothing

The server SHALL give no action through a grant on a profile that is not live.

#### Scenario: Delete
- **WHEN** a profile with a grant on it is deleted
- **THEN** the grant gives no action on it, and a grant on its namespace still applies

#### Scenario: Grant on a missing profile
- **WHEN** a client grants a role on a profile that does not exist
- **THEN** the server answers 404 and stores no grant

### Requirement: The gate key of a profile

The server SHALL key the gate scope of a profile as `profile/<namespace>/<prf-ID>`.

#### Scenario: A name
- **WHEN** a client names a profile scope by the profile name
- **THEN** the server refuses the scope as not valid
