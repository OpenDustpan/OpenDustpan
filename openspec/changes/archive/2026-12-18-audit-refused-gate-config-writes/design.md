## Contract

`auditGateRefusal` wraps each write and delete route of the gate configuration. `writeError` notes the error in the request context. After the handler returns, the wrapper writes one entry through the installation or namespace audit path, with the code of the answer as the reason.

## Layers

The handler and the service refuse a bad write on their own. The wrapper does not rely on them to write the entry. The hostile test sends a missing approver user, a missing approver group, and malformed user and group names, and it fails when the wrapper is removed.
