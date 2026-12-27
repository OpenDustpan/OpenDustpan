## REMOVED Requirements

### Requirement: Refuse non-speculative run

**Reason**: The server now accepts a configuration version with `speculative` false, and its run has an apply phase.

**Migration**: The requirement "The apply runs on a runner" of `remote-apply` replaces it.

### Requirement: Refuse apply routes

**Reason**: The server now serves `actions/apply` and `actions/discard`.

**Migration**: The requirements "A request to apply is not an approval" and "Cancel and discard" of `remote-apply` replace it.
