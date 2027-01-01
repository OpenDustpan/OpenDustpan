### A restore does not bring back an ended key of the OIDC issuer

- A restore keeps the signing keys that each namespace had before the restore.
  Earlier builds took the keys from the backup, so a key that an emergency
  rotation deleted after the backup signed tokens again.
- A namespace that the installation did not hold before the restore gets new
  keys. Its clouds must read the new key set.
- A restore into an empty installation keeps the keys of the backup, and says
  so in a warning, in `issuerKeys` and in the audit log.
- What to do: if you restored a backup with an earlier build after an emergency
  rotation, make another emergency rotation in that namespace.
