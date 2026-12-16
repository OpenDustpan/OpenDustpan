## 1. Reject incomplete backups

- [x] 1.1 Reproduce both invalid manifests with TestCheckRestoreRequiresRegistryFiles and the direct call with TestRestoreRegistryFilesRequiresSection.
- [x] 1.2 Reject both cases before staging or writing. Keep the empty object and the pinned manifest check.
- [x] 1.3 Remove the warning and update the backup guide. Check the package tests and the generated clients.
