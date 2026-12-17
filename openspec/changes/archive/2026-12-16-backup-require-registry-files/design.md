## Decision

Check the object in the shared manifest parser, before the backup check or restore opens table data. A missing field and JSON null both decode to a nil map. The writer emits an empty object for a backup with no registry files. The SDK can also receive a nil section directly, so it refuses that input before any write. Keep the pinned manifest check after staging.

## Impact

A malformed backup now fails with ErrCorrupt. The operator must make another backup on the source. No tag shipped the old warning constant. The SDK method keeps its signature.

## ADR check

No ADR changes. RFC 10 section 6 covers the copied files. This change only enforces the manifest shape that the writer already emits.
