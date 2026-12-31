## Design

The setting mirrors `--cas-allowed-ranges`:

- `pkg/dustpan.WithHeaderAllowedRanges` stores the parsed ranges in the
  server settings. `newProviderAdmin` and `newStoredProviders` each check them
  again with `egress.CheckAllowedRange`. The provider admin validates a stored
  header key URL with the header ranges. The key cache reads through
  `egresshttp.ClientWith` with the same ranges. The dial guard checks each
  resolved address again.
- `session.ProviderAdminConfig.HeaderAllowed` is separate from `CASAllowed`.
  `ProviderAdmin` builds `casEgress` from `CASAllowed` and the header egress
  from `HeaderAllowed`. Neither list includes the other.
- `serverapi.SignIn.HeaderAllowedRanges` carries the text of the effective
  ranges to the provider answer. `header.allowedRanges` shows them.
- `cmd/opendustpan` parses the flag, environment variable and configuration
  key through `egress.ParseAllowedRanges` before the server starts.

No new dependency, no schema change and no new route.
