## Context

The settings of a unit can name a repository and no connection. The default connection of the namespace then applies.

## Decisions

1. **One function decides.** `NeedsOf` compares the repository with the stored one, and `NeedsKeyed` asks for the action for each repository in the body. The routes do not change: a single write, a write with a key and each item of a bulk call use these functions.
2. **Check the save, not the start.** A check at the start would ask each person who starts a plan for the action, and the principal of each automatic start.

3. **The rule does not look at the connections.** The first connection of a namespace becomes the default one. A person could set the repository before it exists. The store also leaves out a connection whose row is damaged, so the view then has no default connection. A rule that asks for the action only when a connection applies would allow both.

## Risks

- A person without the action cannot set a repository in a namespace that uses no connection. This has a cost for a runner pool with its own credential helper: the pool can fetch the repository with no Git host connection, and the person still needs the action.

- A person who loses the action keeps the repository that they set before. An administrator reads the audit log and changes the settings.
- An administrator who changes the default connection changes what the settings of other units read. That administrator holds `namespace:manage-git-host-connections`.
