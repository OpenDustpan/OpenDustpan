## Contract

The port refuses a completion with `durable.ErrClaimLost` when the stored lease is not after the clock of the store, whatever expiry the caller presents.

## Layers

The caller copy check, the stored lease check and `endClaim` each stop the completion on their own.
