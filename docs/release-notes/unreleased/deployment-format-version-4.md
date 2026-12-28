### Pulumi state names the features that a CLI must know

- `GET /api/capabilities` now advertises `deployment-schema-version` with
  version 4. When a program uses a feature that a Pulumi CLI must know to
  read the state, for example `replaceWith`, the CLI saves format version 4
  with the list of these features. `pulumi stack export` shows the list.
- An older CLI that does not know a feature in the list refuses the stack.
  Before, it did not see the feature.
- A stack whose last update used journaling can already have a list. Its export
  shows the list directly after you update the server, so an older CLI can
  refuse this stack before its next update. Each other stack gets the full list
  with its next `pulumi up` without `--target`.
- A stack that uses no such feature stays at version 3.
- A save or an import with more than 64 features, or with a feature name that
  is empty or has more than 128 bytes, gets the answer 400.
- What to do: use Pulumi CLI v3.254.0 or later for each person and each job
  that works on the same stack.
