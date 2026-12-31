## Context

The settings of a unit can name a repository and no connection. The default connection of the namespace then applies. The settings can also name a branch, which the write-back uses.

## Decisions

1. **One function decides.** `NeedsOf` compares the connection, the repository and the branch with the stored ones, and `NeedsKeyed` asks for the action for each of the three fields that the body names. The routes do not change: a single write, a write with a key and each item of a bulk call use these functions.
2. **Check the save, not the start.** A check at the start would ask each person who starts a plan for the action, and the principal of each automatic start.
3. **The rule does not look at the connections.** The first connection of a namespace becomes the default one. A person could set the repository before it exists. The store also leaves out a connection whose row is damaged, so the view then has no default connection. A rule that asks for the action only when a connection applies would allow both.
4. **The requirement carries the field names.** `Needs.Requirements` names the code location fields that triggered the action. The refusal names those fields from a fixed list, never a value from the request, so an unavailable connection name stays hidden.
5. **The branch is in the rule.** The write-back uses the branch of the settings as the place where the server writes. A change of only the branch can select another branch of the same repository, so it needs the same action as a change of the repository.
6. **A reset uses the same rule.** `NeedsReset` compares the record with an empty record through `NeedsOf`. A removal that clears a connection, a repository or a branch therefore needs the action, and a removal of a record that names none of them does not. The removal does not clear the requirement for the connection as the earlier rule did.

## Risks

- A person without the action cannot set a repository in a namespace that uses no connection. This has a cost for a runner pool with its own credential helper: the pool can fetch the repository with no Git host connection, and the person still needs the action.

- A person who loses the action keeps the repository that they set before. An administrator reads the audit log and changes the settings.
- An administrator who changes the default connection changes what the settings of other units read. That administrator holds `namespace:manage-git-host-connections`.
