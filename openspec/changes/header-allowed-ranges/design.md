## Design

The setting mirrors `--cas-allowed-ranges`:

- `pkg/dustpan.WithHeaderAllowedRanges` stores the parsed ranges in the
  server settings. `newProviderAdmin` checks them again with
  `egress.CheckAllowedRange`. `newStoredProviders` builds separate header egress
  rules from the same parsed ranges; the key cache reads through
  `egresshttp.ClientWith` with those rules, and the dial guard checks each
  resolved address again. The provider admin validates a stored header key URL
  with the header ranges.
- `session.ProviderAdminConfig.HeaderAllowed` is separate from `CASAllowed`.
  `ProviderAdmin` builds `casEgress` from `CASAllowed` and the header egress
  from `HeaderAllowed`. Neither list includes the other.
- `serverapi.SignIn.HeaderAllowedRanges` carries the text of the effective
  ranges to the provider answer. `header.allowedRanges` shows them.
- `cmd/opendustpan` parses the flag, environment variable and configuration
  key through `egress.ParseAllowedRanges` before the server starts.

No new dependency, no schema change and no new route.

## Contract

- Setting: `--header-allowed-ranges`, environment variable
  `DUSTPAN_HEADER_ALLOWED_RANGES`, file key `header.allowedRanges`. The value is
  a comma-separated list of CIDR ranges parsed by `egress.ParseAllowedRanges`;
  empty means public addresses only.
- Exported option: `dustpan.WithHeaderAllowedRanges(ranges ...netip.Prefix)
  dustpan.Option`.
- Provider config: `session.ProviderAdminConfig.HeaderAllowed []netip.Prefix`,
  separate from `CASAllowed`.
- Provider answer: `header.allowedRanges` lists the effective ranges as text.
- Errors: an invalid or denied range refuses startup or the provider change
  with `invalid --header-allowed-ranges` / the provider validation error and
  never widens the egress rules.
