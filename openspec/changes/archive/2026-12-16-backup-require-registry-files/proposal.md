## Why

Issue: #3553.

An operator checks a backup before restoring it. A missing or null `registryFiles` field passed the check and could leave restored releases without files. Every backup writer emits an object, even for an empty registry. No release tag shipped a different shape.

## What Changes

Refuse a missing or null object before staging. Keep the empty object valid. Remove the warning for the unshipped shape from the SDK and the restore guide. Test both refused manifests, the direct SDK call and the empty case.

## ADR check

No ADR changes. The registry file rule of RFC 10 section 6 requires the backup to copy published files. The repository rule against compatibility paths for unshipped shapes applies. The archived proposal for backups-do-not-copy-files already excludes this path.

## Open questions

none
