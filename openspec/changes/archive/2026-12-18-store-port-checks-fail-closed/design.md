## Structure

The bug class is "a store lacks an optional port, and the server skips the check silently". The structure that removes it for the binary minimum is the port itself: `installation.InstanceStore` and `backup.RestoreLive` embed `installation.MinimumChecker`. A type that lacks `CheckBinaryMinimum` cannot be either port, so the compiler refuses it, and the restore worker calls the method with no type assertion.

The namespace store of `NewServer` is a `namespace.Store`, and the readiness probe, the restore start check, the store check and the blob purge gauge read optional ports of it with a type assertion. The type of the option cannot hold every port without a break of the SDK option shape, so these steps keep the assertion and refuse a store without the port with `ErrMissingOption`, as `newDeletedSweeper` does. Each step has a second layer that fails when its input is nil: the readiness check of a nil checker fails, and the admit steps of a store check refuse a nil maintenance service and nil restore rows. A mutation test proves each guard.

No new tool and no lint rule.
