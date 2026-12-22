## Context

The settings of a unit can name a repository and no connection. The default connection of the namespace then applies.

## Decisions

1. **One function decides.** `NeedsOf` compares the repository with the stored one, and `NeedsKeyed` reads the default connection from the view. The routes do not change: a single write, a write with a key and each item of a bulk call use these functions.
2. **Check the save, not the start.** A check at the start would ask each person who starts a plan for the action, and the principal of each automatic start.

## Risks

- A person who loses the action keeps the repository that they set before. An administrator reads the audit log and changes the settings.
- An administrator who changes the default connection changes what the settings of other units read. That administrator holds `namespace:manage-git-host-connections`.
