# Release notes

A pull request with a change that the release notes must hold, for example a
breaking change, adds one new file to `docs/release-notes/unreleased/`. Two
pull requests then do not add text at the same place.

- Name the file after the change, in lower-case letters, digits and `-`, for
  example `bad-query-answers-400.md`. The page lists the entries in the order
  of the file names.
- Start the file with a `###` heading. Below it, say what changed, and what the
  user must do.
- Give the `###` heading a text that no other entry has.
- Outside a code block, do not start a line with `#` or `##`, and do not write a
  line of only `-` or `=`.
- Do not write HTML. Put a placeholder such as `<name>` in inline code, and
  close the inline code on the same line. Do not use tabs.
- Start and end a code block with a line of three backticks with no indent. A
  code block cannot be in a list.
- Write a link as `[text](https://...)`. To name a page of this repository,
  write its path as inline code.
- Put a space between a URL and inline code.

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
