### Pulumi state names the features that a CLI must know

- `GET /api/capabilities` now advertises `deployment-schema-version` with
  version 4. When a program uses a feature that a Pulumi CLI must know to
  read the state, for example `replaceWith`, the CLI saves format version 4
  with the list of these features. `pulumi stack export` shows the list.
- An older CLI that does not know a feature in the list refuses the stack.
  Earlier builds stored version 3 with no list, so the older CLI did not see
  the feature.
- A stack that uses no such feature stays at version 3.
- A save or an import with more than 64 features, or with a feature name of
  more than 128 bytes, gets the answer 400.
- What to do: use Pulumi CLI v3.254.0 or later for each person and each job
  that works on the same stack.
