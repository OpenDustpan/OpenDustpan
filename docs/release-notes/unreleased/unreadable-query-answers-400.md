### A query that the server cannot read

- Each API answers 400 to a request with a query that does not parse, for
  example with a raw semicolon or a bad percent escape. Earlier builds left
  the bad part out on some routes, so a list came back without its filter.
- The tool-neutral APIs and the API of the Pulumi CLI answer
  `request.invalid-query`, and so does the TFE-compatible API. The runner
  protocol answers `invalid`, and the `http` backend answers plain text. A
  webhook answers the status alone.
- An `http` backend address of OpenTofu with a raw semicolon in its query now
  fails.
- What to do: send a semicolon as `%3B` and a percent sign as `%25`. The
  Pulumi CLI and OpenTofu do this for the queries that they make.
