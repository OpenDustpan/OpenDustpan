## ADDED Requirements

### Requirement: Bundle audit entries name the versions
The audit entry of a bundle save or rotate SHALL name, in its changes, the version that the write made (`version`), the change of the active version when the write changes it (`active`), and each version that the write retired to keep at most 5 versions (`retired`). The audit entry of a version delete SHALL name the deleted version (`version`). The store SHALL add these changes in the transaction of the write.

#### Scenario: Six saves, a rotate and a delete
- **WHEN** an administrator saves 6 bundles, rotates, and deletes version 4
- **THEN** the sixth save names version 6 and the retired version 2, the rotate names version 7, the active change from 1 to 7 and the retired version 1, and the delete names version 4
