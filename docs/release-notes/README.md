# Release notes

A pull request with a change that the release notes must hold, for example a
breaking change, adds one new file to `docs/release-notes/unreleased/`. Two
pull requests then never edit the same lines.

- Name the file after the change, in lower-case letters, digits and `-`, for
  example `bad-query-answers-400.md`. The page lists the entries in the order
  of the file names.
- Start the file with a `###` heading. Below it, say what changed, and what the
  user must do.
- Do not use a `#` or `##` heading.

```markdown
### A query that the server cannot read

- Each API answers 400 to a request with a query that does not parse.
- What to do: send a semicolon as `%3B`.
```

`unreleased.md` holds the entries from before this rule. Do not add an entry
to it. If your change makes one of its entries wrong, correct that entry.

`make release-notes` prints the page and all entries as one document. The
entries follow the last entry of the section "Breaking changes".
`make docs-lint` checks the entries.
