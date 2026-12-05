## ADDED Requirements

### Requirement: Exclude refused namespaces from the namespace list

When a namespace allowlist refuses the client address, the server SHALL leave that namespace out of the namespace list (GET /api/server/namespaces), on each page.

#### Scenario: Administrator outside the allowlist
- **WHEN** an administrator lists namespaces from a refused address
- **THEN** the refused namespace is absent from each page of the list

#### Scenario: Cursor from a refused address
- **WHEN** a caller follows the cursor of the namespace list from a refused address
- **THEN** no page shows the refused namespace

### Requirement: Exclusions apply only to the namespace list

The server SHALL leave out namespaces by the excluded names only in the namespace list. Each other list or read SHALL refuse the objects of a refused namespace through the gated check.

#### Scenario: Other lists keep the gated check
- **WHEN** a caller reads another list from a refused address
- **THEN** the gated check refuses each object of the refused namespace

### Requirement: Page the allowlist read

When the gate reads the namespaces that have an allowlist, the server SHALL read them in pages of at most 200 names and SHALL read every page.

#### Scenario: More than one page
- **WHEN** more than 1000 namespaces have an allowlist and an administrator lists namespaces
- **THEN** the list answers and leaves out each refusing namespace

#### Scenario: A page read fails
- **WHEN** the read of a page of namespaces with an allowlist fails
- **THEN** the namespace list answers an error and no page
