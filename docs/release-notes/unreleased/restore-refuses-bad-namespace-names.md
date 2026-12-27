### A restore refuses a backup with a namespace name that is not valid

- A restore checks the name of each namespace in the backup with the rule of a
  new name: 1 to 100 letters, digits, `-`, `_` and `.`. A backup that breaks the
  rule stops at the stage, and the live data does not change.
- Before, a changed backup could bring in a name with a line break or a name of
  any length.
