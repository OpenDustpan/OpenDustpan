## ADDED Requirements

### Requirement: The protected flag of a group names its cause

The server SHALL answer, with the protected flag of a group, one grant that makes the group protected: the grant ID, the sensitive action, the object of the action and the act-as path to the holder of the grant. The server SHALL answer `null` for a group that is not protected. Of several grants, the server SHALL name the grant with the shortest act-as path, then the lowest grant ID.
The server SHALL answer the cause only to a caller who may read the grant and each service principal of the act-as path, and SHALL answer `null` with the same protected flag to every other caller.

#### Scenario: A grant of the group makes it protected
- **WHEN** a group holds a grant of `server:manage-access` on the installation and an administrator reads the group
- **THEN** the answer has `protected: true` and `protectedBy` with the grant ID, `server:manage-access`, `@server` and an empty `actAs`

#### Scenario: A group that is not protected
- **WHEN** an administrator reads a group with no sensitive grant
- **THEN** the answer has `protected: false` and `protectedBy: null`

#### Scenario: A caller who may not read the grant
- **WHEN** a caller who holds `server:read-principals` but not `server:read-access` reads a protected group
- **THEN** the answer has `protected: true` and `protectedBy: null`

#### Scenario: The guide lists each sensitive action
- **WHEN** a sensitive action is added to the code
- **THEN** a test fails until the guide lists the action
