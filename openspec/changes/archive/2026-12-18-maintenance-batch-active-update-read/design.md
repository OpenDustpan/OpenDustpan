## Design

The port gets one method. Each SQL adapter reads the updates with a join on `stacks` filtered by namespace and `deleted_at_ms IS NULL`, with the same status, dry-run and kind filter as `ActiveUpdate`. Each returned update carries its `Ref`. The service passes the call through, and the scan builds its unit references from the `Ref` of each update. The conformance suite runs the case on each adapter.
