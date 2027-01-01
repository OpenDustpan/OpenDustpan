### The bootstrap administrator comes only from a static token

- This change is only for a program that embeds the server with its own
  authenticator. The `opendustpan` binary does not change.
- Before, each administrator with an empty `Kind`, `Credential` and `TokenID`
  counted as the bootstrap administrator. Now only a principal that
  `identity.NewStaticToken` or `identity.NewStaticTokens` authenticated does.
- An administrator of another authenticator with an empty `Kind` can no longer
  make the one-time code of the first administrator, or disable or delete a
  break-glass account. The first route answers 403. The break-glass routes
  answer 500 with the code `principal.break-glass-notice-refused`. Each
  refusal writes an audit entry.
- What to do: use a static token for these two tasks. Put it before your
  authenticator in an `identity.Chain`. As an alternative for a break-glass
  account, set the `Subject` and the `Kind` of an enabled principal record.
