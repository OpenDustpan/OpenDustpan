# profile-labels Specification

## Purpose
A profile has 0 to 32 labels for views, filters and search. A label grants nothing. A person with `profile:write` changes the labels with a JSON Merge Patch, and `GET /profile-labels` answers each key of a namespace with its values. Each change writes an audit entry and sends `profile.label-changed`.

## Requirements

### Requirement: A profile has labels

The server SHALL keep for each profile 0 to 32 labels, each a key and a value with the rules of a unit label. A label SHALL grant nothing, and a label change SHALL need profile:write only and make no revision.

#### Scenario: Set and delete labels with a merge patch
- **WHEN** a caller with profile:write and no profile:open patches the labels with `{"labels":{"team":"payments"}}` and then with `{"labels":{"team":null}}`
- **THEN** the first answer holds team=payments, the second holds no team label, and the newest revision of the profile stays the same

#### Scenario: Bad label
- **WHEN** a caller patches a key with a space or a value with a new line
- **THEN** the server answers 400 with profile.invalid and changes nothing

#### Scenario: Limit
- **WHEN** a patch gives a profile more than 32 labels
- **THEN** the server answers 422 with profile.limit and changes nothing

### Requirement: The label keys of a namespace

`GET /profile-labels` SHALL answer each label key of the live profiles of the namespace with its values, in order, and SHALL need profile:read on the namespace.

#### Scenario: Keys of live profiles
- **WHEN** profile a has env=prod, profile b has env=dev, and a deleted profile has zone=x
- **THEN** the answer holds env with dev and prod, and no zone

### Requirement: Each label change is recorded and notified

Each label change SHALL write an audit entry with each label before and after, and SHALL send the notification profile.label-changed with the changed keys. A patch that changes nothing SHALL write no entry.

#### Scenario: Audit entry
- **WHEN** a caller changes env from prod to staging and deletes team
- **THEN** the audit entry holds `label env` from prod to staging and `label team` from payments to nothing
