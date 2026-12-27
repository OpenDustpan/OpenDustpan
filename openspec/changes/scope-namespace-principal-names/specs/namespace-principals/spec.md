## ADDED Requirements

### Requirement: The name of a service principal is unique in its namespace only

The server SHALL accept the same short name in two namespaces, and SHALL refuse it a second time in one namespace.

#### Scenario: Two namespaces use one name
- **WHEN** an administrator of `acme` and an administrator of `beta` each create `ci-deploy`, and the installation has a principal with the subject `ci-deploy`
- **THEN** both creates answer 201

#### Scenario: One namespace uses a name two times
- **WHEN** `ci-deploy` exists in `acme` and the administrator creates it again
- **THEN** the server answers 409 `principal.already-exists`

#### Scenario: A name with a separator
- **WHEN** the short name holds a `:` or a `/`, or has more than 128 characters
- **THEN** the server answers 400 and stores nothing

### Requirement: The server makes the subject from the stable ID

The subject of a service principal of a namespace SHALL be `namespace-principal:` and the ID of the principal. The server SHALL refuse the prefix, in any letter case, for each other principal.

#### Scenario: The answer names the principal
- **WHEN** the administrator creates `ci-deploy` in `acme`
- **THEN** the answer holds the ID, the subject with that ID, the name `ci-deploy` and the namespace `acme`

#### Scenario: Another principal asks for the prefix
- **WHEN** a create on the installation or a sign-in through an identity provider gives a subject that starts with `Namespace-Principal:`
- **THEN** the server refuses it and stores no principal

#### Scenario: A stored row breaks the rule
- **WHEN** a restore or a direct write stores such a principal with a subject that is not its ID
- **THEN** the database refuses the row

### Requirement: Principals with one name stay apart

A grant, a token, a job approval or a lock of one service principal SHALL never apply to another one with the same name.

#### Scenario: Two namespaces
- **WHEN** `ci-deploy` of `acme` holds a grant, a token, an approval and a lock
- **THEN** `ci-deploy` of `beta` has none of them

#### Scenario: Removed and made again
- **WHEN** an administrator deletes `ci-deploy` and creates it again in the same namespace
- **THEN** the new principal has no grant, token, approval or lock of the old one

#### Scenario: Two rows for one subject
- **WHEN** a store gives two principals for the subject of a caller
- **THEN** the authorizer returns an error and allows nothing

### Requirement: An audit entry names the service principal

An audit entry of a service principal of a namespace SHALL hold its subject, its name and its namespace at the time of the action, and the hash SHALL cover them.

#### Scenario: The principal is deleted later
- **WHEN** `ci-deploy` of `acme` makes a change and an administrator deletes it later
- **THEN** the entry still shows the name `ci-deploy` and the namespace `acme`

#### Scenario: A changed name breaks the chain
- **WHEN** a person changes the stored name of an entry in the database
- **THEN** the check of the audit chain reports the entry

### Requirement: An entry about a service principal names it

The entry of a successful change whose object names a service principal of a namespace by ID SHALL hold its name and its namespace at the time of the entry. This covers a change of the principal, of a token of it and of a grant that it holds. The store SHALL read the name in the transaction of the append and SHALL replace a name that its caller gives.

#### Scenario: The principal is deleted
- **WHEN** an administrator deletes `ci-deploy` of `acme`
- **THEN** the entry of the delete and each earlier entry about the principal and its tokens show the name `ci-deploy` and the namespace `acme`

#### Scenario: The delete of a collection
- **WHEN** an administrator deletes a collection on which `ci-deploy` of `acme` holds a role
- **THEN** the entry of the end of the grant names the holder, the role and the collection, and shows the name `ci-deploy`

### Requirement: An entry does not show the name of a principal to the wrong reader

The entry of a refused request SHALL hold no name of a service principal that its object names, because the caller can choose the ID in it. An entry in the log of a namespace SHALL hold no such name of a principal of another namespace.

#### Scenario: The log of another namespace
- **WHEN** an entry in the log of `beta` names a principal of `acme` by ID
- **THEN** the entry holds the ID and no name of the principal

#### Scenario: A refused request
- **WHEN** the server refuses a change of a principal of another namespace
- **THEN** the entry holds the ID and no name of the principal
