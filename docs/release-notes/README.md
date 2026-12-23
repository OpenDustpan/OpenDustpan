# Release notes

A pull request with a change that the release notes must hold, for example a
breaking change, adds one new file to `docs/release-notes/unreleased/`. Two
pull requests then do not add text at the same place.

- Name the file after the change, in lower-case letters, digits and `-`, for
  example `bad-query-answers-400.md`. The page lists the entries in the order
  of the file names.
- Start the file with a `###` heading. Below it, say what changed, and what the
  user must do.
- Do not start a line with `#` or `##`, and do not write a line of only `-` or
  `=`. These rules apply in a code block too.
- Do not write HTML or tabs. Close each code block, and use three backticks for
  it.
- Start each link with `https://`. To name a page of this repository, write its
  path as code.
- Give the `###` heading a text that no other entry has.

```markdown
### A query that the server cannot read

- Each API answers 400 to a request with a query that does not parse.
- What to do: send a semicolon as `%3B`.
```

`unreleased.md` holds the entries from before this rule. Do not add an entry
to it. If your change makes one of its entries wrong, correct that entry.

`make release-notes` prints the page and all entries as one document. The
entries follow the last entry of the section "Breaking changes".
`make docs-lint` checks the entries. The start of `scripts/release-notes.py`
lists all rules.
