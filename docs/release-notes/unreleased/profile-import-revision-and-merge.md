### An import of a profile reads its revision and refuses `merge: false`

- An import with `@<tag>`, `@<number>` or `at` now opens that revision. Earlier
  builds always opened the newest revision.
- A save with `merge: false` in an import answers 400. An open of a revision
  that holds it answers 400 too. Earlier builds saved it and merged the import.
- A `null` in a later import now removes the value of an earlier import. Earlier
  builds kept the value.
- A `null` for a part of a map that an expression computed now answers 400 at the
  open. Earlier builds kept the value and gave no notice.
- What to do: remove the key `merge` to merge the import, or remove the import.
  Check each import that names a revision before you open the profile.
